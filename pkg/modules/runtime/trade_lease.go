package modrt

import (
	"context"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"google.golang.org/grpc/health/grpc_health_v1"
)

// The Trade callback has already authenticated its caller. Route its exact
// packet via the private Actions guard, whose token check and write share the
// interaction mutex. Actions calls the scoped socket writer with the same
// counters; neither module's state mutex is taken by the final Core check.
func (m *Manager) guardTradePacket(ctx context.Context, sessionID string, proof modcb.PartyGiftWindow, frame *modv1.SendPacketRequest) error {
	token := modcb.IncomingTradeLease(ctx)
	inst, _, err := m.lookup(actionsModule, "status", false)
	if err != nil || token == "" {
		return modcb.PacketNotDispatchedError("current native trade interaction required")
	}
	m.mu.Lock()
	trader := m.instances["buddy-trade"]
	current := m.currentRouteSessionLocked(sessionID, frame.TransportScope.SelfGuid) &&
		m.invocationAllowed(trader, false) && trader.definition != nil && trader.definition.Requires(actionsModule)
	key := inst.launch.Environment[modcb.PolicyEncounterKeyEnv]
	m.mu.Unlock()
	if !current || key == "" || inst.conn == nil {
		return modcb.PacketNotDispatchedError("current original Trade and Actions session required")
	}
	call, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	stop := context.AfterFunc(m.ctx, cancel)
	defer stop()
	ready, err := grpc_health_v1.NewHealthClient(inst.conn).Check(call, &grpc_health_v1.HealthCheckRequest{Service: modcb.TradeLeaseService})
	if err != nil || ready.GetStatus() != grpc_health_v1.HealthCheckResponse_SERVING {
		return modcb.PacketNotDispatchedError("native trade lease guard unavailable")
	}
	call = proof.WithWindow(modcb.WithTradeLease(modcb.WithPolicyEncounterAccess(call, key, frame.TransportScope.VisitRevision), token))
	// Once the guard call begins, only its explicit no-write error is definite.
	return modcb.SendUnderTradeLease(call, inst.conn, frame)
}
