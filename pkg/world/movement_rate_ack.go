package world

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"strings"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementflags"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

// Speed and collision-height orders share the realm's movement counter and ACK
// layout. Neither supplies coordinates. Only speeds change locomotion rates.
// The connection owner keeps each distinct server order until it can answer
// from a real current body. Module callers cannot write these ACKs.
type movementRateOrders struct {
	visit             uint64
	last              movementinfo.RatePacket
	lastHeight        movementinfo.RatePacket
	pending           []movementinfo.RatePacket
	entered, overflow bool
	current           map[uint16]rateChange
	// An actual measured can-fly or water-walk ACK is a source for the next
	// protocol acknowledgement only. It never becomes a gameplay STOP.
	modePose *modv1.WorldPacket
	// Set only inside flushMovementRates once the head order has been
	// unanswerable for ackResyncAfter. See ack_latch.go.
	resync, resynced bool
}

type rateChange struct {
	revision uint64
	order    movementinfo.RatePacket
	rate     float32
}

func (r *movementRateOrders) enterVisit(scope *modv1.TransportScope) {
	if !scope.GetVisitBound() || r.visit != scope.GetVisitRevision() {
		r.pending, r.entered, r.overflow, r.current = nil, false, false, nil
		r.lastHeight, r.modePose = movementinfo.RatePacket{}, nil
		r.visit = scope.GetVisitRevision()
	}
}

func (r *movementRateOrders) receive(order movementinfo.RatePacket, revision uint64) bool {
	if r.last.GUID != 0 && int32(order.Counter-r.last.Counter) <= 0 {
		if r.current[order.Family.Order].order == order || r.lastHeight == order {
			return true
		}
		for _, held := range r.pending {
			if held == order {
				return true
			}
		}
		return false
	}
	// A broken peer cannot grow the unresolved queue for the connection's
	// lifetime. The connection reports the overflow without guessing a pose.
	if len(r.pending) >= 256 {
		r.overflow = true
		return false
	}
	r.last = order
	if order.Family.Order == opcode.SMSGMoveSetCollisionHgt {
		r.lastHeight = order
	} else {
		if r.current == nil {
			r.current = make(map[uint16]rateChange)
		}
		r.current[order.Family.Order] = rateChange{revision: revision, order: order, rate: math.Float32frombits(order.ValueBits)}
	}
	r.pending = append(r.pending, order)
	return true
}

// A complete later living update supplies all rates again, including
// restoration after a previously explicit zero. Its values do not generate ACKs.
func (r *movementRateOrders) observeLiving(rates [9]float32, revision uint64) {
	for op, current := range r.current {
		if value := rates[current.order.Family.Type]; value != current.rate {
			current.rate, current.revision = value, revision
			r.current[op] = current
		}
	}
}

// A new swim rate leaves a dry route's measured pace intact. A running
// input selected against an earlier run rate must read the new observation.
// Releasing a direction remains possible at its original measured point.
func (r *movementRateOrders) permitsInput(i movementinfo.Info, scope *modv1.TransportScope) bool {
	current := func(order uint16) bool {
		change, known := r.current[order]
		return !known || change.rate != 0 && (scope == nil || scope.MotionRevision >= change.revision)
	}
	if i.Flags&0x30 != 0 && !current(opcode.SMSGForceTurnRateChange) ||
		i.Flags&0xc0 != 0 && !current(opcode.SMSGForcePitchRateChange) {
		return false
	}
	if i.Flags&0x0f == 0 {
		return true
	}
	back := i.Flags&2 != 0
	switch {
	case i.Flags&0x02000000 != 0:
		if back {
			return current(opcode.SMSGForceFlightBackSpeedChange)
		}
		return current(opcode.SMSGForceFlightSpeedChange)
	case i.Flags&movementinfo.SwimmingFlag != 0:
		if back {
			return current(opcode.SMSGForceSwimBackSpeedChange)
		}
		return current(opcode.SMSGForceSwimSpeedChange)
	case i.Flags&0x100 != 0:
		return current(opcode.SMSGForceWalkSpeedChange)
	case back:
		return current(opcode.SMSGForceRunBackSpeedChange)
	default:
		return current(opcode.SMSGForceRunSpeedChange)
	}
}

func (e *engine) rateBodySource() (*modv1.WorldPacket, movementinfo.Info) {
	source, info, _ := e.rateBodySourceReason()
	return source, info
}

// Only fixed public classifications appear in the fatal diagnostic. Never
// include callback detail, scope values, identity tokens or packet contents.
func ratePoseReasonLabel(reason string) string {
	label, _, _ := strings.Cut(reason, " ")
	switch label {
	case "body_or_visit_changed", "own_motion_or_control", "own_restricted_stand_state", unobservedBodyUpdate,
		modcb.BodyUpdateHarmless, modcb.BodyUpdateMissing, modcb.BodyUpdatePosture, modcb.BodyUpdateMalformed,
		modcb.BodyUpdateUnbound, modcb.BodyUpdateMovement, modcb.BodyUpdateLifecycle, modcb.BodyUpdateSelfField,
		modcb.BodyUpdateOwnerField, modcb.BodyUpdateOwnerMovement, modcb.BodyUpdateOwnerTravel,
		modcb.BodyUpdateOwnerLifecycle, modcb.BodyUpdateUnknownSubject:
		return label
	default:
		return "unclassified"
	}
}

func (e *engine) rateBodySourceReason() (*modv1.WorldPacket, movementinfo.Info, string) {
	current := e.transport.scope
	if !e.scopedWriteAvailable(context.Background()) {
		return nil, movementinfo.Info{}, "scoped_write_unavailable"
	}
	if !current.VisitBound {
		return nil, movementinfo.Info{}, "visit_unbound"
	}
	if current.SplineActive {
		return nil, movementinfo.Info{}, "spline_active"
	}
	if e.impulse != nil && !e.impulse.finished {
		return nil, movementinfo.Info{}, "impulse_unfinished"
	}
	s := e.s
	s.mu.RLock()
	defer s.mu.RUnlock()
	source := e.lastWrittenPose.packet
	if !sameBodyScope(source.GetTransportScope(), current) {
		source = nil
	}
	if p := s.parsedOwnPose; sameBodyScope(p.GetTransportScope(), current) &&
		(source == nil || p.TransportScope.MotionRevision > source.TransportScope.MotionRevision) {
		source = p
	}
	if p := e.rates.modePose; sameBodyScope(p.GetTransportScope(), current) && (source == nil || p.TransportScope.MotionRevision > source.TransportScope.MotionRevision) {
		source = p
	}
	if source == nil {
		if e.lastWrittenPose.packet == nil && s.parsedOwnPose == nil {
			return nil, movementinfo.Info{}, "own_source_absent"
		}
		return nil, movementinfo.Info{}, "own_source_scope_mismatch"
	}
	// FallTime is elapsed movement history even on a received grounded landing.
	// Actual airborne modes remain excluded by JumpPresent and the flags below.
	i, ok := movementinfo.OwnFrame(source.Payload, current.SelfGuid)
	if source == e.rates.modePose {
		i, ok = modePoseFrame(source, current.SelfGuid)
	}
	if !ok {
		return nil, movementinfo.Info{}, "own_frame_parse_failed"
	}
	if !i.AllFinite() {
		return nil, movementinfo.Info{}, "own_frame_nonfinite"
	}
	if i.TransportPresent {
		return nil, movementinfo.Info{}, "transport_present"
	}
	if i.JumpPresent {
		return nil, movementinfo.Info{}, "jump_present"
	}
	if !(movementflags.GroundCompatible(i.Flags, uint32(i.ExtraFlags)) || i.BodyWaterEntry(false) || i.BodyWaterEntry(true)) {
		return nil, movementinfo.Info{}, "unsupported_movement_flags"
	}
	proof := modsession.WithSelfBodyInput(context.Background())
	// Posture does not displace a stationary measured body. A parsed own
	// frame supplies that point just as a written STOP does; this protocol
	// proof does not grant an old gameplay input or settle its outcome.
	if i.Flags&0xff == 0 {
		proof = modsession.WithSettledBodySource(proof)
	}
	if e.taxiBody.active() && (source != s.parsedOwnPose || source.TransportScope.MotionRevision <= e.taxiBody.booking.GetMotionRevision() || !e.taxiBodyFrameCurrentLocked(source.Payload)) {
		return nil, movementinfo.Info{}, "taxi_body_not_current"
	}
	if reason, _ := s.poseProofLocked(proof, source.TransportScope, current); reason != "" {
		// World may classify an earlier object after the socket has already
		// classified a later owner heartbeat. Only the exact written frame
		// can use its own complete, non-displacing receipt history here.
		completeWritten := reason == unobservedBodyUpdate && source == e.lastWrittenPose.packet &&
			s.writtenSelfReceiptsLocked(source, current) && s.bodyUpdates.receivedCoverage.covers(source.TransportScope, current)
		mountPosition := (reason == modcb.BodyUpdateSelfField || reason == unobservedBodyUpdate) &&
			s.bodyUpdates.mountPositionCovered(source.TransportScope, current, modsession.IsSettledBodySource(proof))
		livingPosition := (reason == modcb.BodyUpdateSelfField || reason == unobservedBodyUpdate) && i.Flags&0xff == 0 &&
			s.bodyUpdates.livingRatePositionCovered(source.TransportScope, current)
		if !completeWritten && !mountPosition && !livingPosition {
			if e.rates.resync {
				// Bounded wait elapsed. This is the latest frame the realm
				// and this client exchanged for the body; a real client
				// answers from exactly that. Only the protocol ACK uses it.
				e.rates.resynced = true
				return source, i, "resynced_" + ratePoseReasonLabel(reason)
			}
			return nil, movementinfo.Info{}, "pose_proof_" + ratePoseReasonLabel(reason) + s.bodyProofProducerDiagnosticLocked(proof, source.TransportScope, current, reason)
		}
	}
	return source, i, "ready"
}

type rateAckKey struct{}
type rateAckSource struct {
	order movementinfo.RatePacket
	pose  *modv1.WorldPacket
}

func (e *engine) reserveRateAck(ctx context.Context, op uint32, body []byte, scope *modv1.TransportScope) error {
	proof, ok := ctx.Value(rateAckKey{}).(rateAckSource)
	r := &e.rates
	if !ok || len(r.pending) == 0 || r.pending[0] != proof.order || r.entered || r.overflow ||
		uint32(proof.order.Family.Ack) != op || !proto.Equal(scope, e.transport.scope) {
		return modcb.PacketNotDispatchedError("realm speed order or visit changed")
	}
	pose, _ := e.rateBodySource()
	if pose == nil || pose != proof.pose {
		return modcb.PacketNotDispatchedError("realm speed order lost its current body")
	}
	// The payload is private to this ACK. Stamp the actual client clock after
	// the final physical drain, retaining the measured flags and coordinates.
	at := proof.order.GUIDSize + 4 + 6
	binary.LittleEndian.PutUint32(body[at:], e.timestamp())
	r.entered = true
	return nil
}

// Read-only diagnostics for the current physical owner state. This never
// changes which orders or body sources are eligible for acknowledgement.
func (e *engine) rateAckDiagnostic() string {
	_, _, reason := e.rateBodySourceReason()
	return fmt.Sprintf("pending=%d ack_entered=%t source=%s%s", len(e.rates.pending), e.rates.entered, reason, e.latches.diagnostic())
}

// Only the physical owner loop calls this, before selecting its next gameplay
// write. A later committed parser observation wakes the same owner.
func (e *engine) flushMovementRates() error {
	if err := e.flushWaterWalk(); err != nil {
		return err
	}
	if len(e.waterWalk.pending) != 0 || e.waterWalk.entered {
		return nil
	}
	r := &e.rates
	e.observeAckLatches()
	r.resync = e.latches.rate.resyncDue(e.latches.now())
	defer func() { r.resync = false }()
	if r.overflow {
		return fmt.Errorf("too many unacknowledged realm movement rate orders: %s", e.rateAckDiagnostic())
	}
	for len(r.pending) != 0 && !r.entered {
		r.resynced = false
		pose, info := e.rateBodySource()
		resynced := r.resynced
		if pose == nil {
			return nil
		}
		order := r.pending[0]
		body, err := order.Acknowledgement(info, e.timestamp())
		if err != nil {
			return err
		}
		ctx := context.WithValue(context.Background(), rateAckKey{}, rateAckSource{order, pose})
		before := e.transport.snapshot()
		_, _, err = e.writeContext(ctx, uint32(order.Family.Ack), body, before)
		if modcb.PacketWasNotDispatched(err) {
			return nil
		}
		if err != nil {
			return err
		}
		// A known write at the measured point qualifies the order without
		// replacing the preceding actual STOP or its exact movement attempt.
		e.s.recordBodyUpdate(e.transport.scope, modcb.BodyUpdateHarmless, false)
		r.entered = false
		r.pending = r.pending[1:]
		if resynced {
			e.latches.resyncs++
			if e.s.logger != nil {
				e.s.logger.Warn("realm movement rate order answered from the last observed own frame after a bounded wait",
					"counter", order.Counter, "remaining", len(r.pending))
			}
		}
		e.observeAckLatches()
		e.publishTransportScope()
	}
	return nil
}

// modePoseFrame reads the movement frame of a written mode ACK retained as
// rates.modePose.
func modePoseFrame(source *modv1.WorldPacket, self uint64) (movementinfo.Info, bool) {
	if source.Opcode == opcode.CMSGForceMoveUnrootAck {
		// HandleMoveRootAck reads mover/counter and the movement frame.
		return movementinfo.ReadRootAcknowledgement(source.Payload, self)
	}
	// Both HandleMoveFlagChangeOpcode ACKs carry the complete movement
	// frame after the mover/counter, followed by a zero uint32.
	return movementinfo.ReadWaterWalkAcknowledgement(source.Payload, self)
}
