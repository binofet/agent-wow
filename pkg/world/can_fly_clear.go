package world

import (
	"bytes"
	"context"
	"errors"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementflags"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

type canFlyClear struct {
	order movementinfo.CanFlyOrder
	scope *modv1.TransportScope
}
type canFlyClears struct {
	visit                  uint64
	pending                []canFlyClear
	last                   movementinfo.CanFlyOrder
	written, entered       bool
	modeBlocked, modeKnown bool
	mode                   movementinfo.CanFlyOrder
	// Only unentered rows can become known superseded by a later mode order.
	// This is neither an ACK nor an uncertain-write settlement.
	superseded      movementinfo.CanFlyOrder
	supersededKnown bool
}

func (c *canFlyClears) enterVisit(scope *modv1.TransportScope) {
	if !scope.GetVisitBound() || c.visit != scope.GetVisitRevision() {
		c.pending, c.entered, c.modeBlocked, c.modeKnown = nil, false, false, false
		c.visit = scope.GetVisitRevision()
	}
}
func (c *canFlyClears) accepted(o movementinfo.CanFlyOrder) bool {
	if c.written && c.last == o {
		return true
	}
	for _, p := range c.pending {
		if p.order == o {
			return true
		}
	}
	return false
}

func (e *engine) receiveCanFlyClear(op uint16, body []byte) error {
	o, ok := movementinfo.ReadCanFlyOrder(uint32(op), body)
	scope := e.transport.snapshot()

	if !ok || o.GUID != scope.GetSelfGuid() || !scope.GetVisitBound() {
		return nil
	}
	e.canFly.enterVisit(scope)
	c := &e.canFly
	if c.entered {
		return nil
	}
	if c.modeKnown && int32(o.Counter-c.mode.Counter) <= 0 {
		return nil
	}
	if c.written && int32(o.Counter-c.last.Counter) <= 0 || e.rates.last.GUID == o.GUID && int32(o.Counter-e.rates.last.Counter) <= 0 {
		return nil
	}
	e.s.mu.RLock()
	rootKnown, rootCounter := e.s.bodyUpdates.rootOrderKnown, e.s.bodyUpdates.rootOrderCounter
	e.s.mu.RUnlock()
	if rootKnown && int32(o.Counter-rootCounter) <= 0 {
		return nil
	}
	c.mode, c.modeKnown, c.modeBlocked = o, true, o.Enable
	if o.Enable {
		return nil
	}
	// The server processes ACK MovementInfo even for a superseded counter.
	// Never send an older unentered clear after a genuinely newer mode order.
	for len(c.pending) > 0 && int32(o.Counter-c.pending[0].order.Counter) > 0 {
		c.superseded, c.supersededKnown = c.pending[0].order, true
		c.pending = c.pending[1:]
	}
	if len(e.canFly.pending) >= 256 {
		return errors.New("too many unacknowledged can-fly clear orders")
	}
	e.canFly.pending = append(e.canFly.pending, canFlyClear{o, scope})
	return nil
}

func (m *movementControl) setCanFlyImage(raw []byte) {
	m.canFlyInfo = nil
	i, n, err := movementinfo.DecodePrefix(raw)
	if err != nil || n != len(raw) || !i.AllFinite() || !movementflags.GroundCompatible(i.Flags&^0x800, uint32(i.ExtraFlags)) || i.TransportPresent || i.JumpPresent {
		return
	}
	m.canFlyInfo = append([]byte(nil), raw...)
}

func (e *engine) flushCanFlyClears() error {
	for len(e.canFly.pending) != 0 {
		c := e.canFly.pending[0]
		current := e.transport.snapshot()
		if e.canFly.entered || e.canFly.modeBlocked || !sameCapabilityBody(c.scope, current) || current.GetSplineActive() || e.taxiBody.active() || e.impulse != nil && !e.impulse.finished || e.movement.canFlyRootPending || e.movement.canFlyControlBlocked {
			return nil
		}
		i, n, err := movementinfo.DecodePrefix(e.movement.canFlyInfo)
		if err != nil || n != len(e.movement.canFlyInfo) || !i.AllFinite() || i.Flags&movementinfo.CanFlyFlag != 0 {
			return nil
		}
		ack, err := c.order.Acknowledgement(i, e.timestamp())
		if err != nil {
			return err
		}
		ctx := context.WithValue(context.Background(), canFlyAckKey{}, canFlyAckSource{append([]byte(nil), e.movement.canFlyInfo...), c.order})
		_, _, err = e.writeContext(ctx, opcode.CMSGMoveSetCanFlyAck, ack, current)
		if modcb.PacketWasNotDispatched(err) {
			return nil
		}
		if err != nil {
			return err
		}
		e.rates.modePose = &modv1.WorldPacket{Opcode: opcode.CMSGMoveSetCanFlyAck, Payload: bytes.Clone(ack), TransportScope: e.transport.snapshot()}
		e.s.recordBodyUpdate(e.transport.scope, modcb.BodyUpdateHarmless, false)
		e.canFly.last, e.canFly.written = c.order, true
		e.canFly.pending = e.canFly.pending[1:]
		e.canFly.entered = false
		e.publishTransportScope()
	}
	return nil
}

// Preserve only positively non-displacing protocol events. A returned input
// grant cannot restore an image withdrawn by control loss or forced motion.
func (e *engine) observeCanFlyImage(op uint16, body []byte, before uint64) {
	self := e.transport.scope.GetSelfGuid()
	if transportClearlyForeign(op, body, self) {
		return
	}
	switch op {
	case opcode.SMSGLoginVerifyWorld, opcode.SMSGNewWorld, opcode.SMSGTransferPending:
		e.movement.canFlyInfo = nil
		e.movement.canFlyRootPending = false
		e.movement.canFlyPrimed = false
		e.movement.canFlyWrote = false
		e.movement.canFlyControlBlocked = false
	case opcode.MSGMoveTeleportAck:
		if _, _, valid := teleportAcknowledgement(op, body, self, e.timestamp()); valid {
			guid, n := movementinfo.CanonicalMover(body)
			if guid == self && n+4 <= len(body) {
				e.movement.setCanFlyImage(body[n+4:])
			} else {
				e.movement.canFlyInfo = nil
				e.movement.canFlyPrimed = true
			}
		} else {
			e.movement.canFlyInfo = nil
		}
	case opcode.SMSGForceMoveRoot, opcode.SMSGForceMoveUnroot:
		e.movement.canFlyRootPending = true
	case opcode.SMSGClientControlUpdate:
		guid, n := movementinfo.CanonicalMover(body)
		if guid != self || n == 0 || len(body) != n+1 || body[n] != 1 {
			e.movement.canFlyInfo = nil
			e.movement.canFlyPrimed = true
			e.movement.canFlyControlBlocked = true
		} else {
			e.movement.canFlyControlBlocked = false
		}
	case opcode.SMSGGroupList, opcode.SMSGGroupDestroyed, opcode.SMSGGroupUninvite:
		// Membership changes revoke follow/input scope, but contain no own
		// MovementInfo. Retain the measured protocol-ACK image; its body,
		// visit, root/control and final-write checks still apply unchanged.
		return
	case opcode.SMSGStandstateUpdate:
		i, _, err := movementinfo.DecodePrefix(e.movement.canFlyInfo)
		if len(body) != 1 || body[0] > 6 || err != nil || body[0] != 0 && i.Flags&0x1ff != 0 {
			e.movement.canFlyInfo = nil
		}
	case opcode.SMSGMoveWaterWalk, opcode.SMSGMoveLandWalk:
		if o, ok := movementinfo.ReadWaterWalkOrder(uint32(op), body); !ok || o.GUID != self {
			e.movement.canFlyInfo = nil
		}
	case opcode.SMSGMoveUnsetCanFly:
		if o, ok := movementinfo.ReadCanFlyOrder(uint32(op), body); !ok || !e.canFly.accepted(o) {
			e.movement.canFlyInfo = nil
		}
	case opcode.SMSGMoveSetCanFly:
		e.movement.canFlyInfo = nil // mode-changing SET and active flight remain unsupported
	default:
		if op == opcode.SMSGUpdateObject || op == opcode.SMSGCompressedUpdateObject || movementinfo.OrdinaryFollowMovement(uint32(op)) || op == opcode.MSGMoveJump || op == opcode.MSGMoveFallLand || op == opcode.MSGMoveTeleport {
			return
		}
		if order, ok := readMovementOrder(op, body); ok && order.GUID == self {
			return
		}
		if e.transport.scope.GetMotionRevision() != before {
			e.movement.canFlyInfo = nil
		}
	}
}

func (e *engine) canFlyRootWritten(incoming *modv1.TransportScope, info []byte) {
	if incoming == nil || len(e.movement.canFlyInfo) == 0 {
		return
	}
	before, _, e1 := movementinfo.DecodePrefix(e.movement.canFlyInfo)
	after, n, e2 := movementinfo.DecodePrefix(info)
	if e1 != nil || e2 != nil || n != len(info) {
		e.movement.canFlyInfo = nil
		return
	}
	before.Flags &^= 0x9ff
	after.Flags &^= 0x9ff
	before.Time, after.Time = 0, 0
	if before != after {
		e.movement.canFlyInfo = nil
		return
	}
	e.movement.setCanFlyImage(info)
	e.movement.canFlyRootPending = false
}

func sameCapabilityBody(a, b *modv1.TransportScope) bool {
	return a.GetConnectionId() != "" && a.GetConnectionId() == b.GetConnectionId() && a.GetSelfGuid() != 0 && a.GetSelfGuid() == b.GetSelfGuid() && a.GetVisitBound() && b.GetVisitBound() && a.GetVisitRevision() == b.GetVisitRevision() && a.GetMapId() == b.GetMapId()
}

// The owner rechecks the same actual image after draining ready realm packets.
// A partial physical write stays entered and is never replayed.
type canFlyAckKey struct{}
type canFlyAckSource struct {
	image []byte
	order movementinfo.CanFlyOrder
}

func (e *engine) reserveCanFlyAck(ctx context.Context, body []byte, scope *modv1.TransportScope) error {
	proof, ok := ctx.Value(canFlyAckKey{}).(canFlyAckSource)
	image := proof.image
	c := &e.canFly
	if !ok || len(c.pending) == 0 || c.pending[0].order != proof.order || c.entered || c.modeBlocked || !proto.Equal(scope, e.transport.scope) || !sameCapabilityBody(c.pending[0].scope, scope) || scope.GetSplineActive() || e.taxiBody.active() || e.impulse != nil && !e.impulse.finished || e.movement.canFlyRootPending || e.movement.canFlyControlBlocked || !bytes.Equal(image, e.movement.canFlyInfo) {
		return modcb.PacketNotDispatchedError("can-fly clear lost its current measured body")
	}
	// Fresh clock only; all other fields remain the independently retained image.
	i, n, err := movementinfo.DecodePrefix(image)
	if err != nil || n != len(image) || !i.AllFinite() || i.Flags&movementinfo.CanFlyFlag != 0 {
		return modcb.PacketNotDispatchedError("can-fly clear lacks a ground image")
	}
	expected, err := c.pending[0].order.Acknowledgement(i, e.timestamp())
	if err != nil || len(expected) != len(body) {
		return modcb.PacketNotDispatchedError("can-fly clear ACK shape changed")
	}
	copy(body, expected)
	c.entered = true
	return nil
}
