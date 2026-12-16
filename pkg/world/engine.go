package world

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/status"
)

type timings struct{ ping, pong, logout, write time.Duration }

var defaultTimings = timings{30 * time.Second, 90 * time.Second, 30 * time.Second, 10 * time.Second}

// engine is private to the owner loop; none of its fields require locks.
type engine struct {
	// Self client control as last ordered by the realm (stalled-flight recovery).
	selfControlDisabled   bool
	s                     *Session
	timing                timings
	ready                 chan struct{}
	phase                 Status
	verified, synced      bool
	logout                *logoutOperation
	logoutTimer           *time.Timer
	logoutDeadline        <-chan time.Time
	preparation           <-chan error
	finalPackets          <-chan error
	pongTimer             *time.Timer
	pingSequence, latency uint32
	pings                 map[uint32]time.Time
	movement              movementControl
	rates                 movementRateOrders
	canFly                canFlyClears
	waterWalk             waterWalkOrders
	latches               ackLatches
	transport             transportScopeState
	taxiBody              taxiBodyGuard
	writeSerial           uint64
	beforeScopedWrite     func() error
	ownMovementReport     *modv1.WorldPacket
	// Last supported physical write survives a later known-not-dispatched
	// selection. It supplies a new realm order only through source continuity.
	lastWrittenPose    writtenPose
	bodyWrittenAt      time.Time
	ownMovementAttempt string
	impulse            *knockbackMotion
	fall               stalledFall
	pendingPlacement   *knockbackMotion
	// A realm-driven self spline that may need finishing after control returns.
	selfSpline *selfSplineRecovery
	// The recovery's terminal STOP: a computed point, never published as an own report.
	selfSplineReport   *selfSplineReport
	spectatorCreatures spectatorCreatureQueries
	health             movementHealthState
}

func (e *engine) write(op uint32, body []byte) error {
	_, _, err := e.writeContext(context.Background(), op, body)
	return err
}

func (e *engine) writeContext(ctx context.Context, op uint32, body []byte, scopes ...*modv1.TransportScope) (GameplayWriteOutcome, bool, error) {
	deadline := time.Now().Add(e.timing.write)
	if callerDeadline, ok := ctx.Deadline(); ok && callerDeadline.Before(deadline) {
		deadline = callerDeadline
	}
	if err := e.s.conn.SetWriteDeadline(deadline); err != nil {
		return GameplayDeadlineFailed, false, err
	}
	var requested *modv1.TransportScope
	if len(scopes) != 0 {
		requested = scopes[0]
	}
	if modsession.IsRouteBodyInput(ctx) && requested != nil {
		if _, bound := modsession.RouteHull(ctx); !bound {
			if i, ok := movementinfo.OwnFrame(body, requested.SelfGuid); ok && i.TransportPresent {
				// In-process route callers also bind an attached frame before
				// draining the socket. Authenticated module callers supply the
				// earlier witness from their own final World read.
				h, ok := e.s.currentRouteHull(i.Transport.GUID, requested)
				if !ok {
					return "", false, modcb.PacketNotDispatchedError("passenger route lacks its observed hull")
				}
				ctx = modsession.WithRouteHull(ctx, h)
			}
		}
	}
	if e.needsPhysicalDrain(op, requested) {
		proofDeadline := time.Now().Add(bodyUpdateWait)
		for {
			if !e.scopedWriteAvailable(ctx) {
				return "", false, modcb.PacketNotDispatchedError("scoped gameplay write requires the uncanceled current live world session")
			}
			serial := e.writeSerial
			if e.beforeScopedWrite != nil {
				if err := e.beforeScopedWrite(); err != nil {
					return "", false, err
				}
			}
			if serial == e.writeSerial {
				if modsession.IsBodyInput(ctx) && requested != nil && e.s.waitBodyProof(ctx, requested, e.transport.scope, proofDeadline) {
					// The parser runs outside the physical owner. Process any
					// network facts that arrived while waiting before reserving.
					continue
				}
				break
			}
			// A protocol ACK issued while processing a ready inbound packet
			// changed the socket deadline. Restore the caller's deadline and
			// drain again before the final reservation; no callback follows it.
			if err := e.s.conn.SetWriteDeadline(deadline); err != nil {
				return GameplayDeadlineFailed, false, err
			}
		}
		if !e.scopedWriteAvailable(ctx) {
			return "", false, modcb.PacketNotDispatchedError("scoped gameplay write requires the uncanceled current live world session")
		}
	}
	groundStride := e.groundStrideForWrite(ctx, op, body)
	// No callback, deadline setter or owner-state transition follows the final
	// scope comparison and attempt reservation before entering WritePacket.
	if err := e.reserveGameplayPacket(ctx, op, body, requested, e.ownMovementReport); err != nil {
		if modcb.PacketWasNotDispatched(err) && status.Convert(err).Message() == bodyScopeRefusal {
			err = modcb.PacketNotDispatchedError(bodyScopeRefusal + "; " + e.bodyScopeRefusalDiagnostic(ctx, requested))
		}
		return "", false, err
	}
	if ownMovementReportOpcode(op) {
		// A prewrite refusal leaves the last physical report at its original
		// scope. Once a new movement actually enters transport, its outcome
		// may be unknown and the previous frame must cease to be available.
		e.ownMovementReport, e.ownMovementAttempt = nil, ""
		e.movement.canFlyInfo = nil
		e.rates.modePose = nil
		e.movement.canFlyWrote = true
		e.publishTransportScope()
	}
	if op == opcode.CMSGAttackswing || op == opcode.CMSGAttackstop {
		// Once any replacement enters, even an ambiguous write invalidates the
		// old START as the source of a targetless withdrawal.
		e.transport.meleeStart = modsession.MeleeStart{}
	}
	if op == opcode.CMSGCreatureQuery {
		e.transport.enteringCreatureQuery(body)
	}
	e.writeSerial++
	e.taxiBody.entering(op, e.transport.scope)
	if op == opcode.CMSGTaxiqueryavailablenodes {
		e.transport.taxiMenu = naturalTaxiMenu{}
	}
	anyBytes, err := e.s.conn.WritePacket(op, body)
	if err == nil && op == opcode.CMSGTaxiqueryavailablenodes && requested.GetTaxiArrivalQueryRevision() != 0 {
		e.transport.taxiMenu = naturalTaxiMenu{requested: cloneTransportScope(requested), npc: binary.LittleEndian.Uint64(body), writtenAt: time.Now()}
	}
	if err == nil && (ownMovementReportOpcode(op) || op == opcode.CMSGMoveKnockBackAck) {
		e.bodyWrittenAt = time.Now()
	}
	if err != nil {
		if e.taxiBody.active() && voluntaryTaxiBodyFrame(op) {
			e.taxiBody.uncertainOrigin = e.transport.scope.GetMotionRevision()
		}
		if outboundTransportMotion(op) && e.transport.scope.GetSplineActive() {
			e.transport.taxiMenu = naturalTaxiMenu{}
			e.transport.uncertainTaxiMotion = e.transport.snapshot()
		}
		if ownMovementReportOpcode(op) || op == opcode.CMSGMoveKnockBackAck {
			e.lastWrittenPose = writtenPose{}
			e.pendingPlacement = nil
			e.s.mu.Lock()
			e.s.parsedOwnPose = nil
			e.s.knockbackReports = knockbackReports{}
			// This uncertain movement cannot undo the earlier, separate teleport ACK.
			r := &e.s.placementReports
			*r = knockbackReports{order: r.order, ack: r.ack}
			e.s.mu.Unlock()
		}
		return GameplayWriteFailed, anyBytes, err
	}
	if op == opcode.CMSGSetSelection && len(body) == 8 {
		e.transport.selectionKnown = true
		e.transport.selectedGUID = binary.LittleEndian.Uint64(body)
	}
	if op == opcode.CMSGAttackswing && len(body) == 8 && e.transport.scope.GetVisitBound() {
		start := modsession.MeleeStartFromContext(ctx)
		if start.Revision != 0 && start.TargetGUID != 0 && start.TargetGUID == binary.LittleEndian.Uint64(body) {
			e.transport.meleeStart = start
		}
	}
	e.movement.sent(op, body, e.s.state.Character.GUID)
	e.s.capture.ClientMovement(op, body)
	e.transport.sent(op)
	if voluntaryTaxiBodyFrame(op) && e.taxiBody.active() {
		e.taxiBody = taxiBodyGuard{}
	}
	e.retainOwnMovementReport(ctx, op, body)
	if ownMovementReportOpcode(op) {
		origin := modsession.WriteOriginFromContext(ctx)
		e.ownMovementAttempt = origin.MovementAttempt
		e.lastWrittenPose = writtenPose{packet: e.ownMovementReport, at: e.bodyWrittenAt, groundStride: groundStride,
			actionsHeartbeat: op == opcode.MSGMoveHeartbeat && origin.Module == "buddy-actions" && origin.SessionID != "" &&
				(origin.Writer == "module" || origin.Writer == "lua")}
	}
	e.publishTransportScope()
	logPacket(e.s.logger, "write", op, len(body))
	return GameplayWritten, anyBytes, nil
}

func (e *engine) scopedWriteAvailable(ctx context.Context) bool {
	if ctx.Err() != nil || e.phase != InWorld || e.logout != nil || e.finalPackets != nil || e.s == nil ||
		e.transport.scope == nil || e.s.state.Character.GUID != e.transport.scope.SelfGuid || e.s.ctx != nil && e.s.ctx.Err() != nil {
		return false
	}
	select {
	case <-e.s.abort:
		return false
	default:
		return true
	}
}

func (e *engine) timestamp() uint32 { return e.s.Clock() }

func (e *engine) publish() {
	e.s.mu.Lock()
	defer e.s.mu.Unlock()
	e.s.state.Status = e.phase
	if e.logout != nil {
		e.s.state.Status = LoggingOut
		e.s.visualParty.stopCapture()
	}

}

func (e *engine) checkReady() {
	if !e.verified || !e.synced {
		return
	}
	e.phase = InWorld
	e.publish()
	if e.ready != nil {
		close(e.ready)
		e.ready = nil
	}
}

func (e *engine) loop(packets <-chan packet) error {
	login := (<-chan struct{})(e.s.startLogin)
	ping := time.NewTimer(e.timing.ping)
	defer ping.Stop()
	e.pongTimer = time.NewTimer(e.timing.pong)
	var creatureTimer *time.Timer
	var fallTimer *time.Timer
	defer func() {
		if fallTimer != nil {
			fallTimer.Stop()
		}
	}()
	defer func() {
		if creatureTimer != nil {
			creatureTimer.Stop()
		}
	}()
	drain := func() error {
		for packets != nil {
			select {
			case p := <-packets:
				complete, err := e.processIncoming(p)
				if err != nil {
					return err
				}
				if complete {
					packets = nil
				}
			default:
				return nil
			}
		}
		return nil
	}
	var latchTimer *time.Timer
	defer func() {
		if latchTimer != nil {
			latchTimer.Stop()
		}
	}()
	for {
		var rateReady <-chan struct{}
		var latchDue <-chan time.Time
		if len(e.rates.pending) != 0 || len(e.canFly.pending) != 0 || len(e.waterWalk.pending) != 0 || e.impulse != nil && e.impulse.root != nil {
			e.s.mu.Lock()
			if e.s.bodyUpdates.changed == nil {
				e.s.bodyUpdates.changed = make(chan struct{})
			}
			rateReady = e.s.bodyUpdates.changed
			e.s.mu.Unlock()
			e.beforeScopedWrite = drain
			err := e.flushCanFlyClears()
			if err == nil {
				err = e.flushMovementRates()
			}
			if err == nil && e.impulse != nil && e.impulse.root != nil {
				err = e.writeKnockbackRoot(e.impulse)
			}
			e.beforeScopedWrite = nil
			if err != nil {
				return err
			}
		}
		// A held order must change state by the clock alone: the inbound
		// packet that would otherwise wake this loop may never come.
		if delay, waiting := e.observeAckLatches(); waiting {
			if latchTimer == nil {
				latchTimer = time.NewTimer(delay)
			} else {
				latchTimer.Reset(delay)
			}
			latchDue = latchTimer.C
		} else if latchTimer != nil {
			latchTimer.Stop()
		}
		var knockbackDue, knockbackRecovery <-chan time.Time
		if e.impulse != nil {
			knockbackDue = e.impulse.next
			knockbackRecovery = e.impulse.recoverAt
		}
		var selfSplineRecovery <-chan time.Time
		if e.selfSpline != nil {
			selfSplineRecovery = e.selfSpline.recoverAt
		}
		var creatureDue <-chan time.Time
		if delay, pending := e.spectatorCreatureDelay(time.Now()); pending {
			if creatureTimer == nil {
				creatureTimer = time.NewTimer(delay)
			} else {
				creatureTimer.Reset(delay)
			}
			creatureDue = creatureTimer.C
		} else if creatureTimer != nil {
			creatureTimer.Stop()
		}
		var fallDue <-chan time.Time
		if delay, stalled := e.stalledFallDelay(time.Now()); stalled {
			if fallTimer == nil {
				fallTimer = time.NewTimer(delay)
			} else {
				fallTimer.Reset(delay)
			}
			fallDue = fallTimer.C
		} else if fallTimer != nil {
			fallTimer.Stop()
		}
		select {
		case <-rateReady:
		case <-latchDue:
		case <-fallDue:
			e.beforeScopedWrite = drain
			err := e.landStalledFall()
			e.beforeScopedWrite = nil
			if err != nil {
				return err
			}
		case <-creatureDue:
			if err := drain(); err != nil {
				return err
			}
			if err := e.querySpectatorCreature(time.Now()); err != nil {
				return err
			}
		case <-e.s.knockbackReady:
			e.startKnockbackPlan()
		case <-knockbackDue:
			e.beforeScopedWrite = drain
			err := e.advanceKnockback()
			e.beforeScopedWrite = nil
			if err != nil {
				return err
			}
		case <-knockbackRecovery:
			e.beforeScopedWrite = drain
			err := e.recoverStalledKnockback()
			e.beforeScopedWrite = nil
			if err != nil {
				return err
			}
		case <-selfSplineRecovery:
			e.beforeScopedWrite = drain
			err := e.recoverStalledSelfSpline()
			e.beforeScopedWrite = nil
			if err != nil {
				return err
			}
		case <-e.s.abort:
			return ErrClosed
		case <-e.s.modules.Done():
			return e.s.modules.Err()
		case <-login:
			if e.s.liveCapture != nil {
				e.s.capture = e.s.liveCapture
			}
			if err := e.write(opcode.CMSGPlayerLogin, binary.LittleEndian.AppendUint64(nil, e.s.state.Character.GUID)); err != nil {
				return err
			}
			e.s.loginStarted.Store(true)
			login = nil
		case r := <-e.s.writes:
			if err := r.ctx.Err(); err != nil {
				r.reply <- status.FromContextError(err).Err()
				continue
			}
			guarded := e.needsPhysicalDrain(r.op, r.transportScope)
			if guarded && (e.phase != InWorld || e.logout != nil || e.finalPackets != nil) {
				r.reply <- modcb.PacketNotDispatchedError("scoped gameplay write requires the current live world session")
				continue
			}
			if guarded {
				e.beforeScopedWrite = drain
			}
			outcome, anyBytes, err := e.writeContext(r.ctx, r.op, r.body, r.transportScope)
			e.beforeScopedWrite = nil
			if modcb.PacketWasNotDispatched(err) {
				r.reply <- err
				continue
			}
			if trace := e.s.gameplayTrace; trace != nil && outcome != "" {
				trace.record(r.ctx, e.s.state.Character.GUID, r.op, r.body, outcome, anyBytes)
			}
			r.reply <- err
			if err != nil {
				return err
			}
		case err := <-e.preparation:
			e.preparation = nil
			if err != nil {
				return fmt.Errorf("prepare logout: %w", err)
			}
			if err := e.write(opcode.CMSGLogoutRequest, nil); err != nil {
				return err
			}
		case err := <-e.finalPackets:
			return err
		case reply := <-e.s.logout:
			if e.logout != nil {
				reply <- e.logout
				continue
			}
			op := &logoutOperation{done: make(chan struct{})}
			reply <- op
			if e.phase != InWorld {
				op.err = fmt.Errorf("cannot log out while session is %s", e.phase)
				close(op.done)
				continue
			}
			e.logout = op
			// If logout is refused, require new visibility observations before querying.
			e.spectatorCreatures.pending = e.spectatorCreatures.pending[:0]
			e.publish()
			e.logoutTimer = time.NewTimer(e.timing.logout)
			e.logoutDeadline = e.logoutTimer.C
			e.s.modules.BeginLogout()
			prepared := make(chan error, 1)
			e.preparation = prepared
			ctx, cancel := context.WithTimeout(e.s.ctx, e.timing.logout)
			e.s.workers.Add(1)
			go func() { defer e.s.workers.Done(); defer cancel(); prepared <- e.s.modules.PrepareLogout(ctx) }()

		case <-e.logoutDeadline:
			return errors.New("logout timed out without server confirmation")
		case <-e.pongTimer.C:
			if e.finalPackets != nil {
				continue
			}
			return errors.New("worldserver pong timeout")
		case <-ping.C:
			if e.finalPackets != nil {
				continue
			}
			now := time.Now()
			// Expire unanswered requests even if delayed replies keep arriving.
			// This bounds memory and prevents an ancient pong renewing liveness.
			for id, sent := range e.pings {
				if now.Sub(sent) >= e.timing.pong {
					delete(e.pings, id)
				}
			}
			e.pingSequence++
			body := binary.LittleEndian.AppendUint32(nil, e.pingSequence)
			body = binary.LittleEndian.AppendUint32(body, e.latency)
			e.pings[e.pingSequence] = now
			if err := e.write(opcode.CMSGPing, body); err != nil {
				return err
			}
			// Space actual sends apart, including after a temporarily blocked
			// write; AzerothCore rejects clients which send pings too quickly.
			ping.Reset(e.timing.ping)
		case p := <-packets:
			complete, err := e.processIncoming(p)
			if err != nil {
				return err
			}
			if complete {
				packets = nil
			}
		}
	}
}

func (e *engine) processIncoming(p packet) (bool, error) {
	if p.err != nil {
		select {
		case <-e.s.abort:
			return false, ErrClosed
		default:
		}
		return false, fmt.Errorf("worldserver disconnected: %w", p.err)
	}
	e.s.capture.Server(p.opcode, p.body)
	complete, err := e.handlePacket(p)
	if err != nil {
		return false, fmt.Errorf("world packet 0x%03x: %w", p.opcode, err)
	}
	if complete {
		e.s.mu.Lock()
		e.s.visualParty.reset()
		e.s.partyRoster = nil
		e.s.mu.Unlock()
	} else {
		e.s.observeVisualPartyRoster(p.opcode, p.body)
		if e.phase == InWorld && e.logout == nil {
			e.s.observeVisualEvent(p, e.s.state.Character.GUID)
		}
	}
	if err := e.publishObserved(p.opcode, p.body, p.receivedAt); err != nil {
		return false, err
	}
	e.observeSpectatorCreatures(p.opcode, p.body)
	if complete {
		// Keep callback writes serviced while subscribed logout-complete
		// packets drain. The caller then disables further inbound processing.
		flushed := make(chan error, 1)
		e.finalPackets = flushed
		e.s.workers.Add(1)
		go func() {
			defer e.s.workers.Done()
			ctx, cancel := context.WithTimeout(e.s.ctx, 5*time.Second)
			defer cancel()
			flushed <- e.s.modules.FlushPackets(ctx)
		}()
	}
	return complete, nil
}
