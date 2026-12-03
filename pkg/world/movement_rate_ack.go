package world

import (
	"context"
	"encoding/binary"
	"errors"
	"math"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementflags"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

// A speed order changes movement capabilities, but supplies no coordinates.
// The connection owner keeps each distinct server order until it can answer
// from a real current body. Module callers cannot write these ACKs.
type movementRateOrders struct {
	visit             uint64
	last              movementinfo.RatePacket
	pending           []movementinfo.RatePacket
	entered, overflow bool
	current           map[uint16]rateChange
}

type rateChange struct {
	revision uint64
	order    movementinfo.RatePacket
	rate     float32
}

func (r *movementRateOrders) enterVisit(scope *modv1.TransportScope) {
	if !scope.GetVisitBound() || r.visit != scope.GetVisitRevision() {
		r.pending, r.entered, r.overflow, r.current = nil, false, false, nil
		r.visit = scope.GetVisitRevision()
	}
}

func (r *movementRateOrders) receive(order movementinfo.RatePacket, revision uint64) bool {
	if r.last.GUID != 0 && int32(order.Counter-r.last.Counter) <= 0 {
		if r.current[order.Family.Order].order == order {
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
	if r.current == nil {
		r.current = make(map[uint16]rateChange)
	}
	r.current[order.Family.Order] = rateChange{revision: revision, order: order, rate: math.Float32frombits(order.ValueBits)}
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
	current := e.transport.scope
	if !e.scopedWriteAvailable(context.Background()) || !current.VisitBound || current.SplineActive ||
		e.impulse != nil && !e.impulse.finished {
		return nil, movementinfo.Info{}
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
	if source == nil {
		return nil, movementinfo.Info{}
	}
	// FallTime is elapsed movement history even on a received grounded landing.
	// Actual airborne modes remain excluded by JumpPresent and the flags below.
	i, ok := movementinfo.OwnFrame(source.Payload, current.SelfGuid)
	if !ok || !i.AllFinite() || i.TransportPresent || i.JumpPresent ||
		!(movementflags.GroundCompatible(i.Flags, uint32(i.ExtraFlags)) || i.BodyWaterEntry(false) || i.BodyWaterEntry(true)) {
		return nil, movementinfo.Info{}
	}
	proof := modsession.WithSelfBodyInput(context.Background())
	if source.Opcode == opcode.MSGMoveStop && i.Flags&0xff == 0 {
		proof = modsession.WithSettledBodySource(proof)
	}
	if e.taxiBody.active() && (source != s.parsedOwnPose || source.TransportScope.MotionRevision <= e.taxiBody.booking.GetMotionRevision() || !e.taxiBodyFrameCurrentLocked(source.Payload)) {
		return nil, movementinfo.Info{}
	}
	if reason, _ := s.poseProofLocked(proof, source.TransportScope, current); reason != "" {
		return nil, movementinfo.Info{}
	}
	return source, i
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

// Only the physical owner loop calls this, before selecting its next gameplay
// write. A later committed parser observation wakes the same owner.
func (e *engine) flushMovementRates() error {
	r := &e.rates
	if r.overflow {
		return errors.New("too many unacknowledged realm movement rate orders")
	}
	for len(r.pending) != 0 && !r.entered {
		pose, info := e.rateBodySource()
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
		e.publishTransportScope()
	}
	return nil
}
