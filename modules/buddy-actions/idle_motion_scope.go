package buddyactions

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/buddynav"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementflags"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

type idleMotionScopeKey struct{}

// Latest mechanical source for an already-owned idle lease, not a movement
// controller or operation ledger. Only actual known-written reports advance it.
type idleMotionScope struct {
	destination                                      *destinationOwner
	inputPace                                        *bodyInputPace
	binding                                          idleInteractionBinding
	initial, current                                 *modv1.TransportScope
	rawPose, pose                                    position
	rawRevision, clientRevision, rawMovementRevision uint64
	mapID                                            uint32
	cleanupOnly, broken, landing, selfOnly           bool
	groundTravel, initialGroundRoute, newTripStop    bool
	terminalGroundRoute                              bool
	initialFlightmasterPackets                       uint64
	writes                                           uint64
	lastAttempt                                      string
	lastOpcode                                       uint32
	groundWriteRevision                              uint64
	lastPayload                                      []byte
}

func idleMotionOpcode(op uint32) bool {
	return op == opcode.MSGMoveSetFacing || op == opcode.MSGMoveStartForward || op == opcode.MSGMoveHeartbeat || op == opcode.MSGMoveJump || op == opcode.MSGMoveFallLand || op == opcode.MSGMoveStop
}

func idleMotionPacketPose(payload []byte, self uint64) (position, bool) {
	id, n, err := readGUID(payload)
	if err != nil || id != self {
		return position{}, false
	}
	i, used, err := movementinfo.DecodePrefix(payload[n:])
	if err != nil || n+used != len(payload) || !i.AllFinite() {
		return position{}, false
	}
	return position{i.X, i.Y, i.Z, i.Orientation}, true
}

// A transient failed read is known not to have dispatched this packet. It
// cannot authorize progress; a later STOP must still pass every fresh guard.
var errIdleMotionReadUnavailable = modcb.PacketNotDispatchedError("idle motion observation read unavailable before write")
var errIdleMotionStopOnly = modcb.PacketNotDispatchedError("idle motion scope permits owed STOP only")

func (s *Service) idleMotionLocalFailureLocked(b *idleMotionScope, now time.Time, leaseMargin time.Duration) string {
	if b == nil {
		return "scope_missing"
	}
	if b.broken {
		return "scope_broken"
	}
	if s.closed || s.sessionID != b.binding.sessionID || s.selfGUID != b.binding.selfGUID {
		return "body_changed"
	}
	if b.destination != nil {
		if !b.destination.localCurrent(s, now) {
			return "destination_writer_changed"
		}
	} else if b.landing && b.binding.token == "" {
		if s.state.InteractionOwner != "" || s.movementOwner.owner != "" || s.state.CastPending || s.state.Traveling {
			return "body_writer_changed"
		}
	} else if s.idleInteraction != b.binding || s.state.InteractionOwner != "exploration" || s.interactionToken != b.binding.token || s.state.InteractionHarvest {
		return "lease_changed"
	}
	if !s.encounterVisit.bound || s.encounterVisit.revision != b.binding.visit {
		return "visit_changed"
	}
	if b.binding.token != "" && (!b.cleanupOnly || b.newTripStop) {
		remaining := s.interactionUntil.Sub(now)
		if remaining <= 0 || remaining < leaseMargin {
			return "lease_expiring"
		}
	}
	if s.clientControlLost || s.clientControlRestoring {
		return "control_changed"
	}
	if s.state.MotionUnconfirmed {
		return "motion_unconfirmed"
	}
	if !s.posKnown || !finite(s.pos) || s.pos != b.pose || s.posRevision != b.clientRevision || s.positionRevision != b.rawRevision || s.posMap != b.mapID {
		return "client_pose_changed"
	}
	return ""
}

func (s *Service) idleMotionCurrentFailureLocked(b *idleMotionScope, w *worldv1.SnapshotResponse, now time.Time, leaseMargin time.Duration) string {
	if reason := s.idleMotionLocalFailureLocked(b, now, leaseMargin); reason != "" {
		return reason
	}
	if !s.matchesCurrentEncounterVisitLocked(w) || w.GetVisitRevision() != b.binding.visit {
		return "observed_body_or_visit_changed"
	}
	if w.GetSelf().GetPositionRevision() != b.rawRevision || playerPosition(w.GetSelf()) != b.rawPose {
		return "observed_pose_changed"
	}
	compatible := movementflags.GroundCompatible
	if b.destination != nil {
		if !waterMovementAllowed(w) {
			return "water_movement_unavailable"
		}
		compatible = func(f, x uint32) bool { return destinationSelfMode(w, f, x) || b.destination.gravity.current(w) }
	}
	if b.landing && b.writes > 0 {
		compatible = func(flags, extra uint32) bool {
			return movementflags.GroundCompatible(flags, extra) || extra == 0 && (flags == 0x1000 || flags == 0x1001 || flags == swimMovementFlag || flags == swimMovementFlag|1)
		}
	}
	flags := w.GetSelf().GetUnitFlags()
	if b.inputPace != nil {
		if s.bodyInputPaceLocked(w.Self) != *b.inputPace {
			return "observed_body_pace_changed"
		}
		flags = b.inputPace.unitFlags(w.Self)
	} else if !b.landing && (s.state.Traveling || b.groundTravel && b.cleanupOnly) && s.state.InteractionOwner == "exploration" && !s.state.InteractionHarvest {
		flags = s.groundTravelUnitFlags(w.Self)
	}
	if why := safeSelfMovementFlags(w, s.selfGUID, compatible, flags); why != "" {
		return "observed_body_unsafe: " + why
	}
	observed := portalObservedWorldScope(w, s.selfGUID)
	if !samePortalCoreVisit(b.initial, observed) || !samePortalCoreVisit(b.initial, b.current) || observed.MotionRevision < b.initial.MotionRevision || (!b.landing && !b.groundTravel && observed.MotionRevision > b.current.MotionRevision) {
		return "transport_source_changed"
	}
	return ""
}

func (s *Service) idleMotionCurrentLocked(b *idleMotionScope, w *worldv1.SnapshotResponse, now time.Time) bool {
	return s.idleMotionCurrentFailureLocked(b, w, now, time.Second) == ""
}

func (s *Service) newIdleMotionScopeLocked(ctx context.Context, token string, w *worldv1.SnapshotResponse, cleanupOnly bool) (*idleMotionScope, error) {
	return s.newBodyMotionScopeLocked(ctx, token, w, cleanupOnly, "", nil)
}

// Finite landings pin every successful frame to the attempt that wrote it.
// Core can return its original bytes across a contiguous run of parsed VALUES.
func (s *Service) readBodyMotionReport(ctx context.Context, b *idleMotionScope) (*modv1.WorldPacket, error) {
	if b.groundTravel && b.writes > 0 {
		return modcb.ReadBodyInputReport(ctx, s.session, s.sessionID, s.selfGUID, b.lastAttempt, true)
	}
	if b.landing {
		return modcb.ReadBodyInputReport(ctx, s.session, s.sessionID, s.selfGUID, b.lastAttempt, b.selfOnly)
	}
	return modcb.ReadOwnMovementReport(ctx, s.session, s.sessionID, s.selfGUID)
}

func (s *Service) newBodyMotionScopeLocked(ctx context.Context, token string, w *worldv1.SnapshotResponse, cleanupOnly bool, mode string, pace *bodyInputPace) (*idleMotionScope, error) {
	groundTravel := mode == "ground_travel"
	landing := mode != "" && !groundTravel
	b := &idleMotionScope{binding: s.idleInteraction, inputPace: pace, initial: clonePortalScope(portalObservedWorldScope(w, s.selfGUID)),
		rawPose: playerPosition(w.GetSelf()), pose: s.pos, rawRevision: s.positionRevision, clientRevision: s.posRevision,
		rawMovementRevision: w.GetSelfMovementFacts().GetRevision(), mapID: s.posMap, cleanupOnly: cleanupOnly, landing: landing, groundTravel: groundTravel, selfOnly: mode == "ground_or_water"}
	if landing && token == "" {
		b.binding = idleInteractionBinding{sessionID: s.sessionID, selfGUID: s.selfGUID, visit: w.GetVisitRevision()}
	}
	if owner, ok := ctx.Value(destinationOwnerKey{}).(destinationOwner); ok && landing {
		b.destination = &owner
		// This is a new selection. The caller checked its current destination
		// against World; the prior exact report supplies only this body's pose.
		b.selfOnly = true
		b.binding = idleInteractionBinding{sessionID: s.sessionID, selfGUID: s.selfGUID, visit: w.GetVisitRevision(), token: token}
	}
	b.current = clonePortalScope(b.initial)
	if token == "" && !landing || token != b.binding.token || b.clientRevision == 0 || b.initial == nil {
		return nil, modcb.PacketNotDispatchedError("idle motion source mapping unavailable")
	}
	prior, err := s.readBodyMotionReport(ctx, b)
	needPose := s.posEstimated || w.GetSelf().GetPositionInferred()
	settled := false
	var stopPrior *modv1.WorldPacket
	newGroundTrip := !b.cleanupOnly && !s.state.Moving && !s.state.MotionUnconfirmed && token != "" && s.state.InteractionOwner == "exploration"
	if err != nil && status.Code(err) == codes.FailedPrecondition && (landing || newGroundTrip) && needPose {
		// For a genuinely new selection, a stationary STOP still supplies its
		// exact pose across a destination or ordinary posture change. Start any
		// new control decision at the newly parsed World source instead.
		prior, err = modcb.ReadSettledBodySource(ctx, s.session, s.sessionID, s.selfGUID)
		settled = err == nil
		if err != nil && groundTravel && newGroundTrip {
			// A definitely unwritten frame can leave the last physical image
			// moving while the local trip is idle. Do not call it settled: the
			// new request must first write its own STOP from a certified source.
			candidate, readErr := modcb.ReadBodyInputReport(ctx, s.session, s.sessionID, s.selfGUID, "", true)
			i, complete := movementinfo.OwnFrame(candidate.GetPayload(), s.selfGUID)
			p, valid := idleMotionPacketPose(candidate.GetPayload(), s.selfGUID)
			if readErr == nil && complete && valid && p == b.pose && (candidate.Opcode == opcode.MSGMoveHeartbeat || candidate.Opcode == opcode.MSGMoveStartForward || candidate.Opcode == opcode.MSGMoveSetFacing || candidate.Opcode == opcode.MSGMoveStop) &&
				movementflags.GroundCompatible(i.Flags, uint32(i.ExtraFlags)) &&
				samePortalCoreVisit(b.initial, candidate.TransportScope) && candidate.TransportScope.MotionRevision <= b.initial.MotionRevision {
				prior, err, stopPrior = candidate, nil, candidate
				b.cleanupOnly, b.newTripStop = true, true
				settled = true // Rebase only the new STOP, never the previous attempt.
			}
		}
		if settled && stopPrior == nil && !landing && !settledPortalPose(prior, b.initial, b.pose) {
			return nil, modcb.PacketNotDispatchedError("new ground trip requires the exact settled body")
		}
	}
	if err == nil {
		p, valid := idleMotionPacketPose(prior.Payload, s.selfGUID)
		if !valid || !idleMotionOpcode(prior.Opcode) || !samePortalCoreVisit(b.initial, prior.TransportScope) || !landing && !settled && prior.TransportScope.MotionRevision < b.initial.MotionRevision || needPose && p != b.pose {
			return nil, modcb.PacketNotDispatchedError("idle motion prior report no longer matches the captured body")
		}
		freshFollow := b.destination != nil && b.destination.token == "" && !b.destination.lastSeen
		if !settled && !freshFollow || prior.TransportScope.MotionRevision > b.initial.MotionRevision {
			b.current = clonePortalScope(prior.TransportScope)
		}
	} else if status.Code(err) != codes.FailedPrecondition || needPose {
		return nil, modcb.PacketNotDispatchedError("idle motion current prior report unavailable: " + status.Convert(err).Message())
	}
	fresh, err := s.readMovementWorldSnapshotLocked(ctx)
	now := s.now()
	if err != nil || ctx.Err() != nil {
		return nil, modcb.PacketNotDispatchedError("idle motion custody or parsed body changed")
	}
	if reason := s.idleMotionCurrentFailureLocked(b, fresh, now, time.Second); reason != "" {
		return nil, modcb.PacketNotDispatchedError("idle motion custody or parsed body changed: " + reason)
	}
	if stopPrior != nil {
		// Read the exact physical image last. A concurrent writer must not be
		// hidden by the fresh World read or by identical coordinates.
		last, readErr := modcb.ReadBodyInputReport(ctx, s.session, s.sessionID, s.selfGUID, "", true)
		if readErr != nil || !proto.Equal(last, stopPrior) {
			return nil, modcb.PacketNotDispatchedError("new ground trip prior frame changed before STOP")
		}
	}
	if b.binding.token != "" {
		s.idleMotion = b
	}
	return b, nil
}

func (s *Service) idleMotionBeforeWriteLocked(ctx context.Context, b *idleMotionScope, op uint32, payload []byte) (*modv1.TransportScope, error) {
	if !idleMotionOpcode(op) && !(b.landing && (op == opcode.MSGMoveStartSwim || b.destination != nil && op == opcode.MSGMoveStopSwim)) {
		return nil, modcb.PacketNotDispatchedError("packet outside idle motion scope")
	}
	if b.cleanupOnly && op != opcode.MSGMoveStop {
		return nil, errIdleMotionStopOnly
	}
	if _, valid := idleMotionPacketPose(payload, b.binding.selfGUID); !valid {
		return nil, modcb.PacketNotDispatchedError("idle motion packet is not a full own movement image")
	}
	target, _ := ctx.Value(flightmasterApproachKey{}).(*actionsv1.FlightmasterTarget)
	w, err := s.readMovementWorldSnapshotLocked(ctx, target.GetGuid())
	now := s.now()
	if reason := s.idleMotionLocalFailureLocked(b, now, time.Second); reason != "" {
		return nil, modcb.PacketNotDispatchedError("idle motion before write: " + reason)
	}
	if ctx.Err() != nil {
		return nil, modcb.PacketNotDispatchedError("idle motion call canceled before write")
	}
	if err != nil {
		if status.Code(err) == codes.Unavailable || status.Code(err) == codes.DeadlineExceeded {
			return nil, errIdleMotionReadUnavailable
		}
		return nil, modcb.PacketNotDispatchedError("idle motion unclassified observation read failure before write")
	}
	if b.clientRevision == ^uint64(0) {
		return nil, modcb.PacketNotDispatchedError("idle motion client revision exhausted before write")
	}
	if reason := s.idleMotionCurrentFailureLocked(b, w, now, time.Second); reason != "" {
		return nil, modcb.PacketNotDispatchedError("idle motion before write: " + reason)
	}
	if target != nil && op != opcode.MSGMoveStop && !s.currentFlightmasterLocked(w, target) {
		// Only the destination changed. The preceding successful START
		// still owes this exact stationary cleanup on the validated body.
		b.cleanupOnly = true
		return nil, errIdleMotionStopOnly
	}
	// This is the final read before a scoped packet. Only this speed-only
	// refusal, after full custody validation, leaves the current STOP scope intact.
	if op == opcode.MSGMoveHeartbeat {
		p, _ := idleMotionPacketPose(payload, b.binding.selfGUID)
		if !navigationSpeedAllowed(ctx, w, p) {
			return nil, errNavigationSpeedChanged
		}
	}
	source := b.current
	b.initialGroundRoute = b.groundTravel && b.writes == 0 && !b.cleanupOnly && buddynav.RouteBodyFrame(op, payload, b.binding.selfGUID)
	b.terminalGroundRoute = b.terminalGroundRoute && op == opcode.MSGMoveStop && buddynav.RouteBodyFrame(op, payload, b.binding.selfGUID)
	if b.initialGroundRoute && target != nil {
		// Self-only movement continuity cannot speak for the selected NPC or
		// its group. Pin their final World read at the socket as for a query.
		b.initialFlightmasterPackets = flightpathWorldPacketCount(w)
		b.initialGroundRoute = b.initialFlightmasterPackets != 0
	}
	if b.groundTravel && b.writes == 0 && !b.initialGroundRoute {
		// Ground frames carrying a passive modifier use the strict socket path.
		// Rebase only from this body's physically proved stationary source.
		if observed := portalObservedWorldScope(w, s.selfGUID); observed.MotionRevision > source.MotionRevision {
			stop, err := modcb.ReadSettledBodySource(ctx, s.session, s.sessionID, s.selfGUID)
			if err != nil || !settledPortalPose(stop, source, b.pose) {
				return nil, modcb.PacketNotDispatchedError("ground travel initial body source changed")
			}
			source = observed
		}
	}
	if b.groundTravel && b.writes > 0 {
		// The physical read returns the original written frame only across positively
		// classified changes to this body. A competing identical packet still has
		// a different physical revision. Keep the exact scope of the World read
		// which checked the body and any requested NPC or owner above.
		prior, err := s.readBodyMotionReport(ctx, b)
		if err != nil || prior.GetOpcode() != b.lastOpcode || !bytes.Equal(prior.GetPayload(), b.lastPayload) || !proto.Equal(prior.GetTransportScope(), b.current) {
			return nil, modcb.PacketNotDispatchedError("leased ground travel no longer has its exact prior body frame")
		}
		if observed := portalObservedWorldScope(w, s.selfGUID); observed.MotionRevision > source.MotionRevision {
			source = observed
		}
	}
	return clonePortalScope(source), nil
}

// A terminal route STOP can cross positively classified updates at the
// socket. Only the read keyed by this exact attempt can supply its actual
// revision. Strict ground writes must still advance their source by one.
func (b *idleMotionScope) matchesGroundWrite(revision uint64) bool {
	return !b.groundTravel || b.groundWriteRevision != 0 &&
		(revision == b.groundWriteRevision || b.terminalGroundRoute && revision > b.groundWriteRevision)
}

func (s *Service) idleMotionAfterWriteLocked(ctx context.Context, b *idleMotionScope, op uint32, payload []byte, sent *modv1.TransportScope) error {
	b.writes++
	if b.groundTravel {
		// Exact for strict steps, a lower bound for the terminal route STOP.
		b.groundWriteRevision = sent.GetMotionRevision() + 1
	}
	if b.destination != nil {
		// The completed write is a fact about our body. Any next voluntary
		// route frame separately checks its owner at the socket reservation.
		b.selfOnly = true
	} else if b.landing && (op == opcode.MSGMoveHeartbeat || op == opcode.MSGMoveJump) {
		if _, n, e := readGUID(payload); e == nil && len(payload) >= n+4 && binary.LittleEndian.Uint32(payload[n:])&0x1000 != 0 {
			b.selfOnly = true
		}
	}
	b.lastOpcode, b.lastPayload = op, append([]byte(nil), payload...)
	w, worldErr := s.readMovementWorldSnapshotLocked(ctx)
	// A competing same-wire write may arrive during the World read. Read our
	// exact receipt last, before publishing a successful terminal STOP.
	r, err := s.readBodyMotionReport(ctx, b)
	now := s.now()
	post := *b
	post.current = r.GetTransportScope()
	leaseMargin := time.Second
	if b.groundTravel {
		// Reading our written frame only requires its lease to remain current.
		// Each subsequent write checks the full dispatch margin again.
		leaseMargin = 0
	}
	if err != nil || worldErr != nil || ctx.Err() != nil || r.GetOpcode() != op || !bytes.Equal(r.GetPayload(), payload) ||
		!samePortalCoreVisit(b.initial, r.GetTransportScope()) || r.GetTransportScope().GetMotionRevision() <= b.current.MotionRevision ||
		!b.initialGroundRoute && !b.matchesGroundWrite(r.GetTransportScope().GetMotionRevision()) ||
		s.idleMotionCurrentFailureLocked(&post, w, now, leaseMargin) != "" {
		b.broken = true
		if err != nil {
			return fmt.Errorf("idle motion known write lacks its exact current post-write report: %w", err)
		}
		return errors.New("idle motion known write lacks its exact current post-write source report")
	}
	observed := portalObservedWorldScope(w, s.selfGUID)
	if !b.landing && !b.groundTravel && observed.MotionRevision > r.TransportScope.MotionRevision {
		b.broken = true
		return errors.New("idle motion parsed source superseded the written report")
	}
	p, valid := idleMotionPacketPose(payload, b.binding.selfGUID)
	if !valid {
		b.broken = true
		return errors.New("idle motion written packet could not be retained")
	}
	if b.groundTravel {
		b.groundWriteRevision = r.TransportScope.MotionRevision
		b.terminalGroundRoute = false
	}
	b.current, b.pose, b.clientRevision = clonePortalScope(r.TransportScope), p, b.clientRevision+1
	return nil
}

// A later actual stationary image may retire motion uncertainty, but never the
// Lua/native operation's UNKNOWN receipt. No packet or freshened pose is made.
func (s *Service) observeIdleMotionStoppedLocked(ctx context.Context) bool {
	b := s.idleMotion
	if b == nil || s.idleInteraction != b.binding || s.sessionID != b.binding.sessionID || s.selfGUID != b.binding.selfGUID || s.interactionToken != b.binding.token || s.state.InteractionOwner != "exploration" {
		return false
	}
	w, err := s.readMovementWorldSnapshotLocked(ctx)
	if err != nil || !s.matchesCurrentEncounterVisitLocked(w) {
		return false
	}
	raw := w.GetSelfMovementFacts()
	actual := raw.GetInfo()
	if raw.GetKnown() && raw.GetSelfGuid() == s.selfGUID && raw.GetVisitRevision() == w.VisitRevision && raw.GetRevision() > b.rawMovementRevision &&
		!w.GetSelf().GetPositionInferred() && w.GetSelf().GetPositionKnown() && actual != nil && movementflags.GroundCompatible(actual.Flags, actual.ExtraFlags) && actual.Flags&0x1ff == 0 &&
		raw.GetMapKnown() && raw.MapId == w.Self.MapId && samePortalCoreVisit(raw.TransportScope, portalObservedWorldScope(w, s.selfGUID)) && raw.TransportScope.ConnectionId == b.initial.ConnectionId && raw.TransportScope.MotionRevision > b.initial.MotionRevision &&
		(!b.groundTravel || raw.TransportScope.MotionRevision > b.current.GetMotionRevision()) &&
		(position{actual.X, actual.Y, actual.Z, actual.Orientation}) == playerPosition(w.Self) {
		s.refreshPositionLocked(w)
		s.lastWorld = w
		s.state.Moving, s.state.MotionUnconfirmed = false, false
		return true
	}
	if b.lastOpcode == opcode.MSGMoveStop && len(b.lastPayload) > 0 {
		fresh, freshErr := s.readMovementWorldSnapshotLocked(ctx)
		r, err := s.readBodyMotionReport(ctx, b)
		if err == nil && freshErr == nil && ctx.Err() == nil && s.idleInteraction == b.binding && s.interactionToken == b.binding.token &&
			r.Opcode == opcode.MSGMoveStop && bytes.Equal(r.Payload, b.lastPayload) && samePortalCoreVisit(b.initial, r.TransportScope) &&
			b.matchesGroundWrite(r.TransportScope.MotionRevision) &&
			samePortalCoreVisit(b.initial, portalObservedWorldScope(fresh, s.selfGUID)) {
			p, valid := idleMotionPacketPose(r.Payload, s.selfGUID)
			if valid && p == s.pos && s.positionRevision == fresh.Self.PositionRevision && fresh.VisitRevision == b.binding.visit {
				s.lastWorld = fresh
				s.state.Moving, s.state.MotionUnconfirmed = false, false
				return true
			}
		}
	}
	return false
}
