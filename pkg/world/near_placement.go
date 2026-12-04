package world

import (
	"context"
	"time"

	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

// The geometry reader and World may finish in either order. A received
// placement by itself has no falling frames and never owns voluntary motion.
func (e *engine) acknowledgedPlacement(body, ack []byte) {
	p, ok := movementinfo.ReadStandingPlacement(body)
	if !ok || p.Mover != e.s.state.Character.GUID || !p.AcknowledgedBy(ack) ||
		!e.scopedWriteAvailable(context.Background()) || e.transport.reserveBodySource(e.transport.scope) != nil {
		return
	}
	if old := e.impulse; old != nil {
		old.finished, old.next = true, nil
	}
	scope := e.transport.snapshot()
	order := &modv1.WorldPacket{Opcode: opcode.MSGMoveTeleportAck, Payload: append([]byte(nil), body...), TransportScope: scope}
	e.pendingPlacement = &knockbackMotion{source: order, launch: p.Falling(0), ackAt: time.Now(), lastScope: scope, firstFallFrame: true}
	e.s.mu.Lock()
	e.s.placementReports = knockbackReports{order: order, ack: &modv1.WorldPacket{Opcode: opcode.MSGMoveTeleportAck, Payload: append([]byte(nil), ack...), TransportScope: scope}}
	e.s.mu.Unlock()
}

// Each source keeps its real ACK and optional terminal report. A placement
// can supersede a knockback without rewriting the original impulse's receipt.
func (s *Session) motionReports(order *modv1.WorldPacket) *knockbackReports {
	if order.GetOpcode() == opcode.MSGMoveTeleportAck {
		return &s.placementReports
	}
	return &s.knockbackReports
}

func (s *Session) confirmPlacement(order *modv1.WorldPacket) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := &s.placementReports
	if order.GetOpcode() != opcode.MSGMoveTeleportAck || r.order == nil || !proto.Equal(r.order, order) || r.observedPlacement {
		return
	}
	r.observedPlacement = true
	select {
	case s.knockbackReady <- struct{}{}:
	default:
	}
}

func (e *engine) placementBodyAvailable(k *knockbackMotion) bool {
	if !e.scopedWriteAvailable(context.Background()) || e.taxiBody.active() || e.transport.scope.GetSplineActive() ||
		e.movement.canFlyControlBlocked || e.movement.canFlyRootPending || e.canFly.modeBlocked ||
		e.canFly.entered || len(e.canFly.pending) != 0 || len(e.waterWalk.pending) != 0 || e.waterWalk.known && e.waterWalk.last.Enable || e.rates.entered || e.rates.overflow {
		return false
	}
	if k.firstFallFrame && e.lastWrittenPose.at.After(k.ackAt) {
		return false
	}
	e.s.mu.RLock()
	defer e.s.mu.RUnlock()
	return len(e.s.routeHulls.visible) == 0 && e.s.bodyUpdates.stationaryControlClear(e.transport.scope)
}
