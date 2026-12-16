package world

import (
	"context"
	"math"
	"time"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// A realm-driven self spline (fear, confuse) sets SplineActive. Only a STOP
// header, a boundary or an own movement write clear it, but while it is set
// every own write, speed ACK and ROOT/UNROOT ACK is refused. When the effect
// ends mid-path without a STOP header the body is wedged until reconnect (live
// DMW 2026-12-15 23:41, warlock guid 95: speed orders pending
// "source=spline_active", ROOT and UNROOT never acknowledged).
//
// The realm can also end the spline itself with a STOP header. That header
// starts a new spline revision, so no own pose matches the scope afterwards,
// and the same orders stay refused ("source=own_source_scope_mismatch") until
// reconnect (live DMW 2026-12-16 02:13:54, tank guid 91, 30 s after a
// recovered fear). The STOP header carries the point the realm stopped the
// body at; once control is with the client, the same single terminal STOP is
// written there and the held orders are answered from it.
//
// A real client finishes a server spline once its advertised duration has
// elapsed, with the body at the endpoint the realm computed, and answers the
// orders it holds from there. This recovery does the same, once, and only
// after the realm took control away and gave it back during the spline. It
// writes a NEW terminal MSG_MOVE_STOP; it never replays an unknown write and
// never advances a server order counter.
const (
	// After the advertised duration; covers ordinary socket latency.
	selfSplineArrivalGrace = 750 * time.Millisecond
	// Without a parsed duration the spline's own end is unknown. Fear and
	// confuse legs are far shorter than this bound. Lua sees the stalled
	// body (waiting for position after control loss) for up to this long.
	selfSplineUnmeasuredRecovery = 6 * time.Second
	// ROOT/UNROOT orders held while the spline owns the body.
	selfSplineHeldRootLimit = 8
)

// Splines whose endpoint is not a resting ground point the realm computed:
// no-spline, parabolic, flying, cyclic, enter-cycle, animation, frozen,
// transport enter/exit and the high unknown bits.
const selfSplineUnsafeEndpointFlags uint32 = 0x400 | 0x800 | 0x2000 | 0x80000 | 0x100000 | 0x200000 | 0x400000 | 0x800000 | 0x1000000 | 0x02000000 | 0x04000000 | 0xf0000000

type selfSplineKey struct{}

type heldRootOrder struct {
	op    uint16
	body  []byte
	scope *modv1.TransportScope
}

type selfSplineRecovery struct {
	// Identity of the header in the transport scope it was observed in.
	visit, splineRevision, sourceRevision uint64
	splineID                              uint32
	at                                    time.Time
	due                                   time.Duration
	// The realm's endpoint when measured, otherwise the realm's own start
	// point from the same header: the last position it proved for this body.
	point       [3]float32
	measured    bool
	facing      float32
	facingKnown bool
	controlLost bool
	// The realm's own STOP header ended this spline at point. An own write
	// since then gives the body a source in the new scope and supersedes it.
	stopped         bool
	recoverAt       <-chan time.Time
	held            []heldRootOrder
	builtHeld       int
	written, failed bool
}

// parseSelfSplineHeader reads the public 3.3.5a SMSG_MONSTER_MOVE layout
// (MovementPacketBuilder::WriteMonsterMove). The transport scope already
// validated the GUID, start point and kind. Any tail the parser cannot fully
// validate leaves the duration or endpoint unmeasured; it never guesses one.
//
// ground reports a fully parsed flags field with none of the non-ground or
// unmodelled flags. Only such a spline may be recovered; its start point is
// a fallback only when its tail (duration or nodes) is unparsed.
func parseSelfSplineHeader(body []byte) (start, end [3]float32, facing float32, facingKnown bool, duration uint32, durationKnown, endKnown bool, flags uint32, ground bool) {
	c := teleportCursor{body: body}
	c.guid()
	c.take(1)
	f32 := func() (float32, bool) {
		v := math.Float32frombits(c.u32())
		return v, !c.bad && !math.IsNaN(float64(v)) && !math.IsInf(float64(v), 0) && math.Abs(float64(v)) < 1e6
	}
	point := func() ([3]float32, bool) {
		var p [3]float32
		ok := true
		for n := range p {
			var valid bool
			p[n], valid = f32()
			ok = ok && valid
		}
		return p, ok
	}
	var ok bool
	if start, ok = point(); !ok {
		return
	}
	c.u32() // spline id
	kind := c.take(1)
	if c.bad || len(kind) != 1 || kind[0] == 1 || kind[0] > 4 {
		return
	}
	switch kind[0] {
	case 2:
		if _, ok := point(); !ok {
			return
		}
	case 3:
		c.take(8)
	case 4:
		if facing, facingKnown = f32(); !facingKnown {
			return
		}
	}
	flags = c.u32()
	if c.bad || flags&0x381ff != 0 {
		facingKnown = false
		return
	}
	ground = flags&selfSplineUnsafeEndpointFlags == 0
	if flags&0x200000 != 0 {
		c.take(1)
		c.u32()
	}
	duration = c.u32()
	if c.bad || duration == 0 {
		facingKnown = false
		return
	}
	durationKnown = true
	if flags&0x800 != 0 {
		f32()
		c.u32()
	}
	nodes := c.u32()
	if c.bad || nodes == 0 || nodes > 1024 {
		return
	}
	// prior is the node before the endpoint; it gives the final heading.
	prior := start
	if flags&0x42000 != 0 {
		end = start
		for n := uint32(0); n < nodes; n++ {
			p, valid := point()
			if !valid {
				return
			}
			prior, end = end, p
		}
	} else {
		if end, ok = point(); !ok {
			return
		}
		middle := [3]float32{(start[0] + end[0]) / 2, (start[1] + end[1]) / 2, (start[2] + end[2]) / 2}
		for n := uint32(1); n < nodes; n++ {
			packed := c.u32()
			// ByteBuffer::appendPackXYZ quarter-yard offsets from the midpoint.
			prior = [3]float32{
				middle[0] - float32(int32(packed<<21)>>21)*0.25,
				middle[1] - float32(int32(packed<<10)>>21)*0.25,
				middle[2] - float32(int32(packed)>>22)*0.25,
			}
		}
	}
	if !c.complete() {
		return
	}
	endKnown = ground
	if !facingKnown && endKnown {
		if dx, dy := end[0]-prior[0], end[1]-prior[1]; dx != 0 || dy != 0 {
			facing, facingKnown = float32(math.Atan2(float64(dy), float64(dx))), true
		}
	}
	return
}

// parseSelfSplineStop reads the start point of a self STOP header (kind 1):
// the position the realm stopped the body at.
func parseSelfSplineStop(body []byte) (point [3]float32, ok bool) {
	c := teleportCursor{body: body}
	c.guid()
	c.take(1)
	for n := range point {
		v := math.Float32frombits(c.u32())
		if c.bad || math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) || math.Abs(float64(v)) >= 1e6 {
			return point, false
		}
		point[n] = v
	}
	c.u32() // spline id
	kind := c.take(1)
	return point, !c.bad && len(kind) == 1 && kind[0] == 1 && c.complete()
}

// Called by the owner after the transport scope observed this packet.
func (e *engine) observeSelfSpline(op uint16, body []byte, received time.Time) {
	scope := e.transport.scope
	old := e.selfSpline
	if old != nil && !e.selfSplineCurrent(old) {
		e.selfSpline = nil
	}
	if received.IsZero() {
		received = time.Now()
	}
	if op == opcode.SMSGMonsterMove && scope != nil && scope.VisitBound && !scope.SplineActive &&
		scope.SplineSourceOpcode == uint32(opcode.SMSGMonsterMove) && scope.SplineSourceRevision == scope.MotionRevision && scope.SplineIdKnown {
		if point, ok := parseSelfSplineStop(body); ok {
			r := &selfSplineRecovery{visit: scope.VisitRevision, splineRevision: scope.SplineRevision, sourceRevision: scope.SplineSourceRevision,
				splineID: scope.SplineId, at: received, point: point, measured: true, stopped: true,
				controlLost: e.selfControlDisabled || old != nil && old.visit == scope.VisitRevision && old.controlLost}
			if old != nil && old.visit == scope.VisitRevision {
				// Orders held under the spline this header ended.
				r.held = old.held
			}
			e.selfSpline = r
			e.armSelfSplineRecovery()
			return
		}
	}
	if op != opcode.SMSGMonsterMove || scope == nil || !scope.SplineActive ||
		scope.SplineSourceOpcode != uint32(opcode.SMSGMonsterMove) || scope.SplineSourceRevision != scope.MotionRevision {
		return
	}
	start, end, facing, facingKnown, duration, durationKnown, endKnown, flags, ground := parseSelfSplineHeader(body)
	if !ground {
		// Flying, parabolic, cyclic, animated, frozen, transport enter/exit
		// or unparsed flags: a ground STOP at any point of it could leave the
		// body mid-air or off a transport. Keep today's behaviour.
		e.selfSpline = nil
		e.s.logger.Info("self spline recovery not armed for a non-ground or unparsed spline", "spline_flags", flags, "spline_id", scope.SplineId)
		return
	}
	r := &selfSplineRecovery{visit: scope.VisitRevision, splineRevision: scope.SplineRevision, sourceRevision: scope.SplineSourceRevision,
		splineID: scope.SplineId, at: received, due: selfSplineUnmeasuredRecovery, point: start, facing: facing, facingKnown: facingKnown,
		controlLost: e.selfControlDisabled || old != nil && old.controlLost && old.visit == scope.VisitRevision}
	if durationKnown {
		r.due = time.Duration(duration)*time.Millisecond + selfSplineArrivalGrace
	}
	if endKnown {
		r.point, r.measured = end, true
	}
	e.selfSpline = r
	e.armSelfSplineRecovery()
}

// Called from the same place as the stalled-flight control facts.
func (e *engine) observeSelfSplineControl(disabled bool) {
	if r := e.selfSpline; r != nil {
		r.controlLost = r.controlLost || disabled
		e.armSelfSplineRecovery()
	}
}

func (e *engine) selfSplineCurrent(r *selfSplineRecovery) bool {
	s := e.transport.scope
	if r != nil && r.stopped {
		written := e.lastWrittenPose.packet.GetTransportScope()
		ownSince := written != nil && written.VisitRevision == r.visit && written.SplineRevision == r.splineRevision &&
			written.SplineSourceRevision == r.sourceRevision
		return !r.written && !r.failed && s != nil && !e.transport.exhausted && s.VisitBound && !s.SplineActive && !ownSince &&
			s.VisitRevision == r.visit && s.SplineRevision == r.splineRevision &&
			s.SplineSourceRevision == r.sourceRevision && s.SplineSourceOpcode == uint32(opcode.SMSGMonsterMove) &&
			s.SplineIdKnown && s.SplineId == r.splineID && e.logout == nil
	}
	return r != nil && !r.written && !r.failed && s != nil && !e.transport.exhausted && s.VisitBound && s.SplineActive &&
		s.VisitRevision == r.visit && s.SplineRevision == r.splineRevision && s.SplineSourceRevision == r.sourceRevision &&
		s.SplineSourceOpcode == uint32(opcode.SMSGMonsterMove) && s.SplineIdKnown && s.SplineId == r.splineID && e.logout == nil
}

func (e *engine) armSelfSplineRecovery() {
	r := e.selfSpline
	if r == nil || !e.selfSplineRecoveryWanted(r) || e.selfControlDisabled {
		if r != nil {
			r.recoverAt = nil
		}
		return
	}
	r.recoverAt = time.After(max(0, time.Until(r.at.Add(r.due))))
}

// A realm STOP header with control never lost needs no write of its own (a
// real client with control and nothing pending writes nothing). Only orders
// waiting for an own source in the new scope make it a recovery.
func (e *engine) selfSplineRecoveryWanted(r *selfSplineRecovery) bool {
	return r.controlLost || r.stopped &&
		(len(r.held) != 0 || len(e.rates.pending) != 0 || len(e.canFly.pending) != 0 || len(e.waterWalk.pending) != 0)
}

func (e *engine) selfSplineRecoveryRefusal(r *selfSplineRecovery) string {
	switch {
	case !e.selfSplineCurrent(r):
		return "spline_superseded"
	case !e.scopedWriteAvailable(context.Background()):
		return "scoped_write_unavailable"
	case !e.selfSplineRecoveryWanted(r):
		return "control_never_lost"
	case e.selfControlDisabled:
		return "client_control_disabled"
	case e.taxiBody.active():
		return "taxi_owns_body"
	case e.impulse != nil && !e.impulse.finished:
		return "impulse_unfinished"
	case e.rates.entered || e.canFly.entered || e.waterWalk.entered:
		return "ack_entered"
	}
	return ""
}

// recoverStalledSelfSpline writes one terminal own STOP at the spline's final
// point after the advertised duration (plus grace) and answers the orders
// the spline held, each with the realm's exact counter.
func (e *engine) recoverStalledSelfSpline() error {
	r := e.selfSpline
	if r == nil {
		return nil
	}
	r.recoverAt = nil
	reason := e.selfSplineRecoveryRefusal(r)
	switch reason {
	case "":
	case "spline_superseded":
		e.selfSpline = nil
		return nil
	case "scoped_write_unavailable", "impulse_unfinished", "ack_entered", "taxi_owns_body":
		e.s.logger.Debug("stalled self spline recovery deferred", "reason", reason)
		r.recoverAt = time.After(selfSplineArrivalGrace)
		return nil
	default:
		// Control is still with the realm or was never taken: wait for the
		// control update that re-arms this recovery.
		return nil
	}
	if age := time.Since(r.at); age < r.due {
		// Never cut a spline short of its advertised duration.
		e.armSelfSplineRecovery()
		return nil
	}
	i := movementinfo.Info{X: r.point[0], Y: r.point[1], Z: r.point[2]}
	if r.facingKnown {
		i.Orientation = float32(math.Mod(float64(r.facing), 2*math.Pi))
		if i.Orientation < 0 {
			i.Orientation += 2 * math.Pi
		}
	}
	if n := len(r.held); n != 0 && r.held[n-1].op == opcode.SMSGForceMoveRoot {
		// The realm already applied this ROOT; VerifyMovementInfo drops a
		// frame from a rooted mover without MOVEMENTFLAG_ROOT. Speed orders
		// then wait, as they do for any root, for the UNROOT ACK (modePose).
		// If ROOT and UNROOT are both held the realm may still drop this
		// unrooted STOP, but each held ACK carries the same endpoint and
		// HandleMoveRootAck applies it through ProcessMovementInfo.
		i.Flags |= 0x800
	}
	r.builtHeld = len(r.held)
	i.Time = e.timestamp()
	wire, err := movementinfo.MoverFrame(e.transport.scope.SelfGuid, i)
	if err != nil {
		return err
	}
	scope := e.transport.snapshot()
	ctx := context.WithValue(context.Background(), selfSplineKey{}, r)
	_, _, err = e.writeContext(ctx, opcode.MSGMoveStop, wire, scope)
	if err != nil {
		if modcb.PacketWasNotDispatched(err) {
			if e.selfSpline == r && e.selfSplineCurrent(r) {
				r.recoverAt = time.After(0)
				if len(r.held) == r.builtHeld {
					r.recoverAt = time.After(selfSplineArrivalGrace)
				}
			}
			e.s.logger.Debug("stalled self spline recovery deferred", "reason", err.Error())
			return nil
		}
		return err
	}
	if r.stopped {
		e.s.logger.Info("realm-stopped self spline finished at its stop point",
			"age_ms", time.Since(r.at).Milliseconds(), "held_root_orders", len(r.held))
	} else {
		e.s.logger.Info("stalled self spline finished at its advertised endpoint", "measured_endpoint", r.measured,
			"age_ms", time.Since(r.at).Milliseconds(), "held_root_orders", len(r.held))
	}
	e.selfSpline = nil
	// Older speed orders first (when the body is unrooted), then the held
	// ROOT/UNROOT orders, each from the frame just written and with its
	// original counter. The realm checks neither ACK family's relative order.
	if err := e.flushMovementRates(); err != nil {
		return err
	}
	for n, h := range r.held {
		if !sameTransferVisit(h.scope, e.transport.scope) {
			for _, dropped := range r.held[n:] {
				e.s.logger.Warn("held realm root order dropped unanswered across a visit change",
					"order", opcode.WorldName(uint32(dropped.op)), "counter", rootOrderCounter(dropped.body))
			}
			break
		}
		if err := e.answerRootOrder(h.op, h.body, h.scope); err != nil {
			return err
		}
	}
	return nil
}

func (e *engine) reserveSelfSplineRecovery(r *selfSplineRecovery, requested *modv1.TransportScope) error {
	source := sameTransferSource(requested, e.transport.scope)
	if r.stopped {
		// The STOP header ended the spline: the request must name the same
		// header with no own motion since.
		cur := e.transport.scope
		source = sameTransferVisit(requested, cur) && !requested.SplineActive && requested.SplineIdKnown &&
			requested.SplineId == r.splineID && requested.SplineRevision == r.splineRevision &&
			requested.SplineSourceRevision == r.sourceRevision && requested.MotionRevision <= cur.MotionRevision
	}
	if e.selfSpline != r || e.selfSplineRecoveryRefusal(r) != "" || len(r.held) != r.builtHeld || !source {
		return modcb.PacketNotDispatchedError("stalled self spline recovery source changed")
	}
	// Entered from here on: even an uncertain transport result is never retried.
	r.written = true
	return nil
}

// A ROOT/UNROOT order that arrived while the self spline owned the body has
// no plain MovementInfo to answer from. Keep the exact order for the recovery.
func (e *engine) holdSelfSplineRoot(op uint16, body []byte, incoming *modv1.TransportScope) bool {
	r := e.selfSpline
	if r == nil || incoming == nil || !e.selfSplineCurrent(r) || len(r.held) >= selfSplineHeldRootLimit {
		// Dropped unanswered, as before this recovery existed; leave evidence.
		e.s.logger.Warn("realm root order dropped unanswered while a server spline owns the body",
			"order", opcode.WorldName(uint32(op)), "counter", rootOrderCounter(body), "held", r != nil && len(r.held) >= selfSplineHeldRootLimit)
		return false
	}
	r.held = append(r.held, heldRootOrder{op: op, body: append([]byte(nil), body...), scope: cloneTransportScope(incoming)})
	if r.stopped && r.recoverAt == nil {
		// The order now waits for an own source after the realm's STOP.
		e.armSelfSplineRecovery()
	}
	return true
}

// answerRootOrder acknowledges one realm ROOT/UNROOT order with its exact
// counter from the current plain MovementInfo, as the receipt path does.
func (e *engine) answerRootOrder(op uint16, body []byte, incomingControl *modv1.TransportScope) error {
	replyOp, reply, info, valid := e.movement.acknowledgement(op, body, e.s.state.Character.GUID, e.timestamp())
	if !valid {
		return nil
	}
	if err := e.write(replyOp, reply); err != nil {
		return err
	}
	e.movement.info = info
	if op == opcode.SMSGForceMoveUnroot && incomingControl != nil {
		// The realm applies this ACK's frame as the current body
		// (HandleMoveRootAck -> ProcessMovementInfo). Retain the exact
		// written UNROOT ACK as the source for speed orders held while
		// rooted; otherwise they wait for a fresh pose that no movement
		// write can produce until they are acknowledged.
		e.rates.modePose = &modv1.WorldPacket{Opcode: replyOp, Payload: append([]byte(nil), reply...), TransportScope: e.transport.snapshot()}
	}
	e.rootControlWritten(op, incomingControl, info)
	e.canFlyRootWritten(incomingControl, info)
	return nil
}

// rootOrderCounter is the realm's u32 order counter after the packed mover,
// for diagnostics only; 0 when the order is malformed.
func rootOrderCounter(body []byte) uint32 {
	_, n := movementinfo.CanonicalMover(body)
	if n == 0 || len(body) < n+4 {
		return 0
	}
	return uint32(body[n]) | uint32(body[n+1])<<8 | uint32(body[n+2])<<16 | uint32(body[n+3])<<24
}

// selfSplineReport marks the recovery's terminal STOP. It stays the engine's
// own source for the held ACKs, but it is a computed point the realm has not
// echoed: modules never receive it as an own movement report, and movement
// health names it apart from ordinary written frames.
type selfSplineReport struct {
	packet   *modv1.WorldPacket
	measured bool
	stopped  bool
}

// publishedOwnMovementReport is the own movement report modules may read.
func (e *engine) publishedOwnMovementReport() *modv1.WorldPacket {
	if r := e.selfSplineReport; r != nil && r.packet != nil && r.packet == e.ownMovementReport {
		return nil
	}
	return e.ownMovementReport
}

// writtenFrameSource names a written own frame for movement health.
func (e *engine) writtenFrameSource(p *modv1.WorldPacket) string {
	if r := e.selfSplineReport; r != nil && p != nil && r.packet == p {
		if r.stopped {
			return "self_spline_recovery_stop_point"
		}
		if r.measured {
			return "self_spline_recovery_endpoint"
		}
		return "self_spline_recovery_start"
	}
	return "written"
}
