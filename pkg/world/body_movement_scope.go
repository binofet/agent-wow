package world

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/agent-wow/agent-wow/pkg/buddynav"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementflags"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

func bodyMovementScopeOpcode(op uint32) bool {
	switch op {
	case opcode.MSGMoveSetFacing, opcode.MSGMoveStartForward, opcode.MSGMoveHeartbeat, opcode.MSGMoveJump, opcode.MSGMoveFallLand, opcode.MSGMoveStartSwim:
		return true
	}
	return false
}

// Validate the existing normal body-input image without projecting a pose or
// deriving authority from it. Geometry and the input choice remain upstream.
func normalBodyMovementImage(op uint32, payload []byte, self uint64, measured bool) bool {
	if !bodyMovementScopeOpcode(op) || self == 0 {
		return false
	}
	i, ok := movementinfo.OwnFrame(payload, self)
	if !ok {
		return false
	}
	if op == opcode.MSGMoveStartSwim {
		return i.BodyWaterEntry(true) || measured && i.BodyWaterEntry(false)
	}
	if i.ExtraFlags != 0 || i.Flags & ^(uint32(1|0x1000)|movementflags.PassiveModifiers) != 0 {
		return false
	}
	falling := i.Flags&0x1000 != 0
	if op == opcode.MSGMoveJump && !falling || (op == opcode.MSGMoveFallLand || op == opcode.MSGMoveSetFacing || op == opcode.MSGMoveStartForward) && falling {
		return false
	}
	if !falling {
		return true
	}
	j := i.Jump
	jump := math.Abs(float64(j.Velocity)-7.955547) <= .0001 && j.XYSpeed >= .1 && j.XYSpeed <= 14
	settling := op == opcode.MSGMoveHeartbeat && (j.Velocity == 0 || measured && math.Abs(float64(j.Velocity)-buddynav.BodyJumpVelocity) <= .0001) && j.XYSpeed == 0 && i.Flags&1 == 0
	walkOff := op == opcode.MSGMoveHeartbeat && j.Velocity == 0 && j.XYSpeed >= .1 && j.XYSpeed <= 14 && i.Flags&1 != 0
	duration := time.Duration(i.FallTime) * time.Millisecond
	return (jump || settling || walkOff) && (op != opcode.MSGMoveJump || jump) &&
		(duration <= buddynav.BodyMotionHorizon || (!settling || measured) && buddynav.BodyFlightInRange(duration, float64(j.XYSpeed), float64(j.Velocity))) &&
		math.Abs(float64(j.SinAngle)*float64(j.SinAngle)+float64(j.CosAngle)*float64(j.CosAngle)-1) <= .001
}

const bodyScopeRefusal = "body input transport scope is absent or no longer current"

func (t *transportScopeState) reserveBodySource(requested *modv1.TransportScope) error {
	current := t.scope
	if current == nil || t.exhausted || current.ConnectionId == "" || current.SelfGuid == 0 || !current.VisitBound || current.SplineActive ||
		current.VisitRevision == 0 || current.MotionRevision == 0 || !proto.Equal(requested, current) {
		return modcb.PacketNotDispatchedError(bodyScopeRefusal)
	}
	return nil
}

func (t *transportScopeState) reserveBodyMovement(op uint32, payload []byte, requested *modv1.TransportScope, measured bool) error {
	if err := t.reserveBodySource(requested); err != nil {
		return err
	}
	if !normalBodyMovementImage(op, payload, requested.SelfGuid, measured) {
		return modcb.PacketNotDispatchedError("body input requires its complete finite normal MovementInfo")
	}
	return nil
}

// Called only for this known-unsent refusal at the final socket reservation.
// Report observations, not a cause inferred from a later snapshot. Connection
// identifiers and nested witness contents never enter the public error string.
func (e *engine) bodyScopeRefusalDiagnostic(ctx context.Context, requested *modv1.TransportScope) string {
	current := e.transport.scope
	reason := "scope_mismatch"
	switch {
	case current == nil:
		reason = "current_absent"
	case e.transport.exhausted:
		reason = "counter_exhausted"
	case current.ConnectionId == "":
		reason = "connection_absent"
	case current.SelfGuid == 0:
		reason = "self_absent"
	case !current.VisitBound:
		reason = "visit_unbound"
	case current.SplineActive:
		reason = "spline_active"
	case current.VisitRevision == 0:
		reason = "visit_revision_zero"
	case current.MotionRevision == 0:
		reason = "motion_revision_zero"
	case requested == nil:
		reason = "requested_absent"
	}
	left, right := requested.ProtoReflect(), current.ProtoReflect()
	fields := (&modv1.TransportScope{}).ProtoReflect().Descriptor().Fields()
	var differences []string
	for n := 0; n < fields.Len(); n++ {
		field := fields.Get(n)
		a, b := left.Get(field), right.Get(field)
		equal := false
		if field.Kind() == protoreflect.MessageKind {
			equal = proto.Equal(a.Message().Interface(), b.Message().Interface())
		} else {
			equal = a.Interface() == b.Interface()
		}
		if !equal {
			differences = append(differences, string(field.Name()))
		}
	}
	if !bytes.Equal(left.GetUnknown(), right.GetUnknown()) {
		differences = append(differences, "unknown_fields")
	}
	if len(differences) == 0 {
		differences = []string{"none"}
	}
	tuple := func(p *modv1.TransportScope) string {
		return fmt.Sprintf("present:%t,connection_present:%t,self:%d,map:%d,bound:%t,visit:%d,motion:%d,spline_active:%t,spline_revision:%d",
			p != nil, p.GetConnectionId() != "", p.GetSelfGuid(), p.GetMapId(), p.GetVisitBound(), p.GetVisitRevision(), p.GetMotionRevision(), p.GetSplineActive(), p.GetSplineRevision())
	}
	return fmt.Sprintf("reason=%s scope_equal=%t connection_same=%t body_input=%t route_body_input=%t diff=%s requested={%s} current={%s}",
		reason, proto.Equal(requested, current), requested.GetConnectionId() == current.GetConnectionId(), modsession.IsBodyInput(ctx), modsession.IsRouteBodyInput(ctx), strings.Join(differences, ","), tuple(requested), tuple(current))
}
