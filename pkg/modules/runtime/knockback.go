package modrt

import (
	"context"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/anypb"
)

func (m *Manager) readKnockback(ctx context.Context, caller string, req *modv1.InvokeModuleRequest) (*modv1.InvokeModuleResponse, error) {
	world := caller == "buddy-world"
	if !world && caller != actionsModule {
		return nil, status.Error(codes.PermissionDenied, "native knockback report is private to World and Actions")
	}
	p := &modv1.WorldPacket{}
	if req.GetRequest() == nil || len(req.Request.Value) > 512 || req.Request.UnmarshalTo(p) != nil {
		return nil, status.Error(codes.InvalidArgument, "actual scoped knockback order required")
	}
	var mover uint64
	switch p.Opcode {
	case opcode.SMSGMoveKnockBack:
		if k, err := movementinfo.DecodeKnockback(p.Payload); err == nil {
			mover = k.Mover
		}
	case opcode.MSGMoveTeleportAck:
		if p, ok := movementinfo.ReadStandingPlacement(p.Payload); ok {
			mover = p.Mover
		}
	case 0:
		// The body's own latest received frame (an opcode-free parsed pose).
		// Only World retains it, to settle a realm-reported stalled fall.
		if i, ok := movementinfo.OwnFrame(p.Payload, p.GetTransportScope().GetSelfGuid()); ok && world && i.Flags&0x1000 != 0 {
			mover = p.TransportScope.SelfGuid
		}
	default:
		return nil, status.Error(codes.InvalidArgument, "actual scoped forced movement order required")
	}
	m.mu.Lock()
	valid := mover != 0 && ctx.Err() == nil && m.ctx.Err() == nil && !m.closing && !m.preparing && !m.prepared && m.err == nil && mover == m.session.Identity.CharacterGUID && routeScopeBound(p.TransportScope) && p.TransportScope.SelfGuid == mover
	read := m.session.KnockbackReport
	m.mu.Unlock()
	if !valid || read == nil {
		return nil, status.Error(codes.FailedPrecondition, "current knockback source unavailable")
	}
	out := read(p, world)
	if out == nil {
		return nil, status.Error(codes.FailedPrecondition, "knockback report unavailable")
	}
	value, err := anypb.New(out)
	return &modv1.InvokeModuleResponse{Result: value}, err
}
