package world

import (
	"encoding/binary"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementflags"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// A control ACK does not measure a new position. Only an existing stationary
// physical STOP at the same point can retain position across this order.
func (e *engine) noteRootControl(op uint16, body []byte) *modv1.TransportScope {
	scope := e.transport.snapshot()
	if transportClearlyForeign(op, body, scope.GetSelfGuid()) {
		return nil
	}
	e.s.mu.Lock()
	defer e.s.mu.Unlock()
	u := &e.s.bodyUpdates
	sameConnection := u.rootScope.GetConnectionId() == scope.GetConnectionId() && u.rootScope.GetSelfGuid() == scope.GetSelfGuid()
	u.rootScope, u.rootKnown = cloneTransportScope(scope), false
	guid, n := movementinfo.CanonicalMover(body)
	if guid != scope.GetSelfGuid() || guid == 0 || n+4 != len(body) {
		return nil
	}
	counter := binary.LittleEndian.Uint32(body[n:])
	// The session counter is shared by movement orders. A stale or duplicate
	// ROOT return must not create new gameplay authority even if legacy ACKs it.
	if sameConnection && u.rootOrderKnown && int32(counter-u.rootOrderCounter) <= 0 ||
		e.rates.last.GUID == guid && int32(counter-e.rates.last.Counter) <= 0 ||
		e.canFly.written && e.canFly.last.GUID == guid && int32(counter-e.canFly.last.Counter) <= 0 {
		return nil
	}
	u.rootOrderKnown, u.rootOrderCounter = true, counter

	return scope
}

func (e *engine) rootControlWritten(op uint16, incoming *modv1.TransportScope, info []byte) {
	if incoming == nil {
		return
	}
	current := e.transport.snapshot()
	e.s.mu.Lock()
	defer e.s.mu.Unlock()
	u := &e.s.bodyUpdates
	if !sameBodyScope(incoming, current) || current.MotionRevision != incoming.MotionRevision+1 {
		return
	}
	u.rootScope, u.rootKnown, u.rootActive = cloneTransportScope(current), true, op == opcode.SMSGForceMoveRoot
	source := e.ownMovementReport
	if source.GetOpcode() != opcode.MSGMoveStop || !sameBodyScope(source.GetTransportScope(), current) || source.TransportScope.MotionRevision >= incoming.MotionRevision ||
		e.impulse != nil && !e.impulse.finished || e.taxiBody.active() || u.rootPositionRevision >= incoming.MotionRevision {
		return
	}
	prior, ok := movementinfo.OwnFrame(source.Payload, current.SelfGuid)
	ack, n, err := movementinfo.DecodePrefix(info)
	if !ok || err != nil || n != len(info) || !movementflags.GroundCompatible(prior.Flags, uint32(prior.ExtraFlags)) || prior.Flags&0x1ff != 0 {
		return
	}
	// ROOT only changes this protocol mode bit and its clock. An elapsed
	// fall counter remains part of the original grounded frame, not a fall flag. No endpoint,
	// moving source, transport or reconstructed login point is substituted.
	ack.Flags &^= 0x800
	ack.Time = prior.Time
	if ack != prior {
		return
	}
	u.rootPosition += 2 // exact received order and the successfully written ACK
	u.rootPositionRevision = incoming.MotionRevision
	// The same exact non-displacing receipt keeps this STOP a stationary
	// rate-ACK source, but only while it is still the newest measured pose.
	if p := e.s.parsedOwnPose; e.lastWrittenPose.packet == source &&
		(!sameBodyScope(p.GetTransportScope(), current) || p.TransportScope.MotionRevision < source.TransportScope.MotionRevision) {
		u.livingRateCoverage.prove(current, incoming.MotionRevision, current.MotionRevision)
	}
	u.signal()
}
