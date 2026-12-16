package modrt

import (
	"context"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// readMovementHealth relays the session's own-movement diagnostic snapshot
// to Actions, which places it in the encounter observation for Lua.
func (m *Manager) readMovementHealth(ctx context.Context, caller string, req *modv1.InvokeModuleRequest) (*modv1.InvokeModuleResponse, error) {
	if caller != actionsModule {
		return nil, status.Error(codes.PermissionDenied, "own movement health is private to Actions")
	}
	if req.GetRequest() != nil {
		return nil, status.Error(codes.InvalidArgument, "own movement health takes no request")
	}
	m.mu.Lock()
	valid := ctx.Err() == nil && m.ctx.Err() == nil && !m.closing && !m.preparing && !m.prepared && m.err == nil
	read := m.session.MovementHealth
	m.mu.Unlock()
	if !valid || read == nil {
		return nil, status.Error(codes.FailedPrecondition, "own movement health unavailable")
	}
	value, err := modcb.EncodeMovementHealth(read())
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return &modv1.InvokeModuleResponse{Result: value}, nil
}
