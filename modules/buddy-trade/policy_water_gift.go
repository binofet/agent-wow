package buddytrade

import (
	"context"
	"strconv"

	tradev1 "github.com/agent-wow/agent-wow/modules/buddy-trade/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// Unlike ordinary GetState, this private view never drives template queries
// or advances a pending junk proof. The selected stack is rechecked at offer.
func (s *Service) policyGiftState(ctx context.Context, scope modcb.PolicyGiftScope) (*tradev1.State, error) {
	if scope.Self == 0 || scope.Self != s.selfGUID || scope.Visit == 0 || scope.Group == 0 {
		return nil, status.Error(codes.InvalidArgument, "party gift scope required")
	}
	w, err := s.world(ctx)
	if err != nil {
		return nil, err
	}
	if w.VisitRevision != scope.Visit {
		return nil, status.Error(codes.FailedPrecondition, "party gift visit changed")
	}
	header := metadata.Pairs(modcb.PolicyGiftScopeKey, "1")
	s.mu.Lock()
	t := proto.Clone(s.state).(*tradev1.State)
	if s.policyGiftRevision != nil {
		header.Set(modcb.PolicyGiftRevisionKey, strconv.FormatUint(*s.policyGiftRevision, 10))
	}
	if s.gift != nil && s.gift.unknown {
		header.Set(modcb.PolicyGiftUnknownKey, "1")
	}
	s.mu.Unlock()
	view := &tradev1.State{SessionId: t.SessionId, Revision: t.Revision, PartnerGuid: t.PartnerGuid, Phase: t.Phase, Reason: t.Reason, WaterGiftArmed: t.WaterGiftArmed,
		GiftTransportWrites: t.GiftTransportWrites, CompletedTrades: t.CompletedTrades, LastJunkDisposal: t.LastJunkDisposal, JunkOperations: t.JunkOperations,
		LastServerStatus: t.LastServerStatus, OwnRequestedItems: t.OwnRequestedItems, PartnerItems: t.PartnerItems, OwnRequestedCopper: t.OwnRequestedCopper, PartnerCopper: t.PartnerCopper,
		BackpackKnown: knownBackpackReferences(w), BackpackRevision: w.BackpackRevision}
	if err := grpc.SetHeader(ctx, header); err != nil {
		return nil, err
	}
	return view, nil
}
