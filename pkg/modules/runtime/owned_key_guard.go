package modrt

import (
	"context"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
)

// This is an internal dependency callback, not a reflected script action or a
// second item executor. Only the existing QuestItems executor can delegate its
// already validated frame under the native Actions interaction mutex.
func (m *Manager) invokeOwnedKeyGuard(ctx context.Context, caller string, r *modv1.InvokeModuleRequest) (*modv1.InvokeModuleResponse, error) {
	q := &actionsv1.GameObjectItemGuardRequest{}
	if caller != "buddy-quest-items" || r.GetRequest() == nil || r.Request.UnmarshalTo(q) != nil || proto.Size(q) > 2048 || q.Ground == nil || !modcb.ValidOwnedKeyItem(opcode.CMSGUseItem, q.Payload) {
		return nil, status.Error(codes.PermissionDenied, "original item executor and bounded guarded frame required")
	}
	d, ok := m.registry.Lookup(caller)
	if !ok || !d.Requires(actionsModule) {
		return nil, status.Error(codes.PermissionDenied, "item executor lacks Actions dependency")
	}
	inst, _, err := m.lookup(actionsModule, "status", false)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	valid := m.currentRouteSessionLocked(q.Ground.SessionId, q.Ground.SelfGuid) && m.invocationAllowed(m.instances[caller], false)
	key := inst.launch.Environment[modcb.PolicyEncounterKeyEnv]
	m.mu.Unlock()
	if !valid || key == "" || q.Ground.VisitId == 0 {
		return nil, status.Error(codes.PermissionDenied, "current native item guard required")
	}
	call, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	stop := context.AfterFunc(m.ctx, cancel)
	defer stop()
	result := &actionsv1.GameObjectItemGuardResponse{}
	ready, healthErr := grpc_health_v1.NewHealthClient(inst.conn).Check(call, &grpc_health_v1.HealthCheckRequest{Service: actionsv1.OwnedItemInteractionGuard_ServiceDesc.ServiceName})
	if healthErr != nil || ready.GetStatus() != grpc_health_v1.HealthCheckResponse_SERVING {
		result.NotDispatched = true
		result.Reason = "native owned-item interaction guard unavailable"
		out, err := anypb.New(result)
		return &modv1.InvokeModuleResponse{Result: out}, err
	}
	if err := inst.conn.Invoke(modcb.WithPolicyEncounterAccess(call, key, q.Ground.VisitId), actionsv1.OwnedItemInteractionGuard_GuardItem_FullMethodName, q, result); err != nil {
		return nil, err
	}
	out, err := anypb.New(result)
	return &modv1.InvokeModuleResponse{Result: out}, err
}
