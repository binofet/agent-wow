package buddyactions

import (
	"context"
	"crypto/subtle"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/types/known/emptypb"
)

// An ordinary release (including one by a policy that observed the token)
// uses this same mutex. Hold it until the scoped write returns. The deadline
// also prevents a queued packet from outliving the finite lease.
func (s *Service) SendUnderTradeLease(ctx context.Context, frame *modv1.SendPacketRequest) (*emptypb.Empty, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	scope := frame.GetTransportScope()
	proof, valid, _ := modcb.IncomingPartyGift(ctx)
	if !valid || !s.trustedEncounterHostLocked(ctx) || !scope.GetVisitBound() ||
		scope.GetSelfGuid() != s.selfGUID || scope.GetVisitRevision() == 0 ||
		modcb.IncomingPolicyEncounterVisit(ctx) != scope.VisitRevision ||
		proof.Partner == s.selfGUID || frame.GetOpcode() == opcode.CMSGCancelTrade || !proof.Allows(frame.GetOpcode(), frame.GetPayload()) {
		return nil, modcb.PacketNotDispatchedError("authenticated original trade frame and current body required")
	}
	token := modcb.IncomingTradeLease(ctx)
	if s.session == nil || s.closed || s.clientControlLost || s.clientControlRestoring || s.state.MotionUnconfirmed ||
		s.state.Moving || s.state.Traveling || s.state.CastPending || s.state.AutoAttacking || s.state.AutoAttackRequested || s.state.AutoAttackUnconfirmed ||
		!s.matchesCurrentEncounterVisitLocked(s.lastWorld) || s.lastWorld.VisitRevision != scope.VisitRevision ||
		s.lastWorld.Self.MapId != scope.MapId || s.state.InteractionOwner != "trade" || token == "" ||
		subtle.ConstantTimeCompare([]byte(token), []byte(s.interactionToken)) != 1 || !s.now().Before(s.interactionUntil) {
		return nil, modcb.PacketNotDispatchedError("exact unexpired trade interaction required")
	}
	call, cancel := context.WithDeadline(ctx, s.interactionUntil)
	defer cancel()
	if call.Err() != nil {
		return nil, modcb.PacketNotDispatchedError("trade interaction expired before write")
	}
	return s.session.SendPacket(proof.WithWindow(call), frame)
}
