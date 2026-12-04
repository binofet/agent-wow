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

// This received no-op credits only a new settled source. The old input
// remains revoked, and pending protocol ACKs still fence all gameplay.
const waterWalkUnchanged = "own_water_walk_unchanged"

type waterWalkPending struct {
	order     movementinfo.WaterWalkOrder
	scope     *modv1.TransportScope
	unchanged bool
}
type waterWalkOrders struct {
	visit          uint64
	pending        []waterWalkPending
	last           movementinfo.WaterWalkOrder
	known, entered bool
	receiving      bool
	// An actual protocol ACK is a pose source for later protocol ACKs only.
	// It never replaces the ordinary movement attempt or settles its outcome.
	pose *modv1.WorldPacket
}

func (c *waterWalkOrders) enterVisit(s *modv1.TransportScope) {
	if !s.GetVisitBound() || c.visit != s.GetVisitRevision() {
		c.visit = s.GetVisitRevision()
		c.pending = nil
		c.entered = false
		c.pose = nil
	}
}
func (e *engine) receiveWaterWalk(op uint16, b []byte) error {
	e.waterWalk.receiving = false
	o, ok := movementinfo.ReadWaterWalkOrder(uint32(op), b)
	scope := e.transport.snapshot()
	if !ok || o.GUID != scope.GetSelfGuid() || !scope.GetVisitBound() {
		return nil
	}
	c := &e.waterWalk
	c.enterVisit(scope)
	if c.entered || c.known && int32(o.Counter-c.last.Counter) <= 0 {
		return nil
	}
	if e.rates.last.GUID == o.GUID && int32(o.Counter-e.rates.last.Counter) <= 0 {
		return nil
	}
	if e.canFly.modeKnown && int32(o.Counter-e.canFly.mode.Counter) <= 0 {
		return nil
	}
	e.s.mu.RLock()
	rootKnown, rootCounter := e.s.bodyUpdates.rootOrderKnown, e.s.bodyUpdates.rootOrderCounter
	e.s.mu.RUnlock()
	if rootKnown && int32(o.Counter-rootCounter) <= 0 {
		return nil
	}
	if len(c.pending) >= 256 {
		return errors.New("too many unacknowledged water-walking orders")
	}
	c.last, c.known, c.receiving = o, true, true
	// Classify only a genuinely unchanged stationary dry mode. ROOT and
	// control still have their independent barriers and ACK admission gates.
	raw := e.movement.canFlyInfo
	i, n, decodeErr := movementinfo.DecodePrefix(raw)
	unchanged := decodeErr == nil && n == len(raw) && i.AllFinite() && !i.TransportPresent && !i.JumpPresent &&
		movementflags.GroundCompatible(i.Flags&^0x800, uint32(i.ExtraFlags)) &&
		!o.Enable && i.Flags&movementinfo.WaterWalkingFlag == 0 && i.Flags&0x1ff == 0
	c.pending = append(c.pending, waterWalkPending{o, scope, unchanged})
	return nil
}
func (e *engine) waterWalkImage() ([]byte, bool) {
	s := e.transport.snapshot()
	if !e.scopedWriteAvailable(context.Background()) || !s.GetVisitBound() || s.GetSplineActive() || e.taxiBody.active() || e.impulse != nil && !e.impulse.finished || e.movement.canFlyRootPending || e.movement.canFlyControlBlocked {
		return nil, false
	}
	raw := e.movement.canFlyInfo
	i, n, err := movementinfo.DecodePrefix(raw)
	if err != nil || n != len(raw) || !i.AllFinite() || !movementflags.GroundCompatible(i.Flags, uint32(i.ExtraFlags)) || i.TransportPresent || i.JumpPresent {
		return nil, false
	}
	e.s.mu.RLock()
	clear := e.s.bodyUpdates.stationaryControlClear(s)
	e.s.mu.RUnlock()
	return raw, clear
}

func (c *waterWalkOrders) accepted(o movementinfo.WaterWalkOrder) bool {
	if c.known && c.last == o {
		return true
	}
	for _, p := range c.pending {
		if p.order == o {
			return true
		}
	}
	return false
}

type waterWalkAckKey struct{}
type waterWalkAckSource struct {
	order movementinfo.WaterWalkOrder
	image []byte
}

func (e *engine) reserveWaterWalkAck(ctx context.Context, b []byte, scope *modv1.TransportScope) error {
	p, ok := ctx.Value(waterWalkAckKey{}).(waterWalkAckSource)
	c := &e.waterWalk
	raw, known := e.waterWalkImage()
	if !ok || !known || len(c.pending) == 0 || c.pending[0].order != p.order || c.entered || !proto.Equal(scope, e.transport.scope) || !sameCapabilityBody(c.pending[0].scope, scope) || !bytes.Equal(raw, p.image) {
		return modcb.PacketNotDispatchedError("water-walking order lost its current measured body")
	}
	i, _, _ := movementinfo.DecodePrefix(raw)
	expected, err := p.order.Acknowledgement(i, e.timestamp())
	if err != nil || len(expected) != len(b) {
		return modcb.PacketNotDispatchedError("water-walking ACK shape changed")
	}
	copy(b, expected)
	c.entered = true
	return nil
}
func (e *engine) flushWaterWalk() error {
	c := &e.waterWalk
	for len(c.pending) > 0 && !c.entered {
		pending := c.pending[0]
		current := e.transport.snapshot()
		raw, known := e.waterWalkImage()
		if !known || !sameCapabilityBody(pending.scope, current) {
			return nil
		}
		i, _, _ := movementinfo.DecodePrefix(raw)
		b, err := pending.order.Acknowledgement(i, e.timestamp())
		if err != nil {
			return err
		}
		ctx := context.WithValue(context.Background(), waterWalkAckKey{}, waterWalkAckSource{pending.order, append([]byte(nil), raw...)})
		_, _, err = e.writeContext(ctx, opcode.CMSGMoveWaterWalkAck, b, current)
		if modcb.PacketWasNotDispatched(err) {
			return nil
		}
		if err != nil {
			return err
		}
		actual, ok := movementinfo.ReadWaterWalkAcknowledgement(b, current.SelfGuid)
		if !ok {
			return errors.New("written water-walking ACK lost its full movement image")
		}
		// Retain only what actually entered and completed transport, after its final
		// drain. No packet relabeling or invented ordinary STOP is involved.
		c.pose = &modv1.WorldPacket{Opcode: opcode.CMSGMoveWaterWalkAck, Payload: append([]byte(nil), b...), TransportScope: e.transport.snapshot()}
		info, err := movementinfo.Encode(actual)
		if err != nil {
			return err
		}
		e.movement.setCanFlyImage(info)
		if plainMovementInfo(info) {
			e.movement.info = append([]byte(nil), info...)
		}
		e.s.recordBodyUpdate(e.transport.scope, modcb.BodyUpdateHarmless, false)
		c.pending = c.pending[1:]
		c.entered = false
		e.publishTransportScope()
	}
	return nil
}
