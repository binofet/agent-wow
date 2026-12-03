package world

import (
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
	e.s.bodyUpdates.rootScope = cloneTransportScope(scope)
	e.s.bodyUpdates.rootKnown = false
	e.s.mu.Unlock()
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
	if !ok || err != nil || n != len(info) || !movementflags.GroundCompatible(prior.Flags, uint32(prior.ExtraFlags)) || prior.Flags&0x1ff != 0 || prior.FallTime != 0 {
		return
	}
	// ROOT only changes this protocol mode bit and its clock. No endpoint,
	// moving source, transport or reconstructed login point is substituted.
	ack.Flags &^= 0x800
	ack.Time = prior.Time
	if ack != prior {
		return
	}
	u.rootPosition += 2 // exact received order and the successfully written ACK
	u.rootPositionRevision = incoming.MotionRevision
	u.signal()
}
