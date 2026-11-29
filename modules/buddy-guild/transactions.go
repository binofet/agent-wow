package buddyguild

import (
	"context"
	"encoding/binary"
	"slices"
	"strings"
	"unicode/utf8"

	guildv1 "github.com/agent-wow/agent-wow/modules/buddy-guild/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func (s *Service) SetDepositAccess(ctx context.Context, q *guildv1.SetDepositAccessRequest) (*guildv1.Operation, error) {
	if q == nil || q.RankIndex == nil || q.GetRankIndex() == 0 || q.GetRankIndex() >= rankCount || q.TabIndex == nil || q.GetTabIndex() >= tabCount ||
		len(q.RankMembers) == 0 || q.GetMoneyWithdrawalLimit() != 0 || q.GetDailyItemWithdrawals() > 0x7fffffff {
		return nil, status.Error(codes.InvalidArgument, "exact ordinary rank, member GUIDs, tab and finite requested allowance required; money may only be capped at zero")
	}
	q = proto.Clone(q).(*guildv1.SetDepositAccessRequest)
	return s.change(ctx, q.Actor, q.RequestId, q.ExpectedRevision, nil, &guildv1.Operation{RequestId: q.RequestId, Request: &guildv1.Operation_DepositAccess{DepositAccess: q}})
}

func (s *Service) BuyTab(ctx context.Context, q *guildv1.BuyTabRequest) (*guildv1.Operation, error) {
	if q == nil || q.Vault == nil || q.NextTabIndex == nil || q.GetNextTabIndex() >= tabCount || q.ExpectedCopper == nil || q.GetExpectedCopper() == 0 || q.ExpectedCopperRevision == 0 {
		return nil, status.Error(codes.InvalidArgument, "selected guild vault, exact next tab and observed own wallet required")
	}
	q = proto.Clone(q).(*guildv1.BuyTabRequest)
	return s.change(ctx, q.Actor, q.RequestId, q.ExpectedRevision, q.Vault, &guildv1.Operation{RequestId: q.RequestId, Request: &guildv1.Operation_Purchase{Purchase: q}})
}

func rankWithDeposit(view *guildv1.Observation, q *guildv1.SetDepositAccessRequest) (*guildv1.Rank, error) {
	rankIndex, tab := q.GetRankIndex(), q.GetTabIndex()
	if int(rankIndex) >= len(view.Ranks) || tab >= view.PurchasedTabs {
		return nil, denied("selected rank or purchased tab unavailable")
	}
	var actual []uint64
	for _, member := range view.Members {
		if member.RankIndex == rankIndex {
			actual = append(actual, member.Guid)
		}
	}
	want := slices.Clone(q.RankMembers)
	slices.Sort(want)
	if !slices.Equal(actual, want) {
		return nil, denied("the exact membership of the selected rank changed")
	}
	original := view.Ranks[rankIndex]
	target := proto.Clone(original).(*guildv1.Rank)
	target.Tabs[tab].Flags |= depositRights
	if q.DailyItemWithdrawals != nil {
		target.Tabs[tab].WithdrawalStacksPerDay = q.GetDailyItemWithdrawals()
	}
	if q.MoneyWithdrawalLimit != nil {
		target.MoneyWithdrawalLimit = 0
	}
	if proto.Equal(original, target) {
		return target, nil
	}
	if target.GuildFlags == 0 || utf8.RuneCountInString(target.Name) > 15 || strings.Contains(target.Name, "|") {
		return nil, denied("realm rank update cannot preserve the observed guild flags or rank name")
	}
	// GuildSetRankPermissions rewrites zero item limits. Only purchased tabs
	// are stored. Never turn a selected or unrelated zero into open withdrawals.
	for _, rights := range target.Tabs[:view.PurchasedTabs] {
		// RankInfo exposes a signed byte via a 32-bit packet member. Values
		// such as full access may arrive sign-extended and round-trip normally.
		flags := rights.Flags
		representable := flags == uint32(uint8(flags)) || flags == uint32(int32(int8(flags)))
		if rights.WithdrawalStacksPerDay == 0 || !representable {
			return nil, denied("realm full-rank update cannot preserve a zero daily withdrawal limit or these flags on a purchased tab")
		}
	}
	return target, nil
}

func (s *Service) change(ctx context.Context, actor *guildv1.Actor, id, revision string, vault *guildv1.Vault, requested *guildv1.Operation) (*guildv1.Operation, error) {
	if err := s.actor(actor); err != nil {
		return nil, err
	}
	if id == "" || len(id) > 128 || len(revision) != 64 {
		return nil, status.Error(codes.InvalidArgument, "one request ID and a current inspection revision required")
	}
	s.calls.Lock()
	defer s.calls.Unlock()
	s.mu.Lock()
	if previous := s.attempts[id]; previous != nil {
		defer s.mu.Unlock()
		if !proto.Equal(previous.op.GetPurchase(), requested.GetPurchase()) || !proto.Equal(previous.op.GetDepositAccess(), requested.GetDepositAccess()) {
			return nil, status.Error(codes.AlreadyExists, "request ID already bound to a different guild change")
		}
		return proto.Clone(previous.op).(*guildv1.Operation), nil
	}
	if s.closed || s.active != nil && s.active.entered && !s.active.op.RequestedStateObserved {
		s.mu.Unlock()
		return nil, denied("a prior guild change remains unconfirmed or the session is closing")
	}
	if len(s.attempts) >= 256 {
		s.mu.Unlock()
		return nil, status.Error(codes.ResourceExhausted, "guild change history full")
	}
	a := &attempt{op: requested}
	a.op.Phase = "reserved"
	s.attempts[id] = a
	s.mu.Unlock()
	unsent := func(reason string) (*guildv1.Operation, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		a.op.Phase = "not_dispatched"
		a.op.Reason = reason
		return proto.Clone(a.op).(*guildv1.Operation), nil
	}
	view, source, err := s.observe(ctx, actor, vault)
	if err != nil {
		return unsent(err.Error())
	}
	if view.Revision != revision || view.SelfRank != 0 {
		return unsent("current observed guildmaster and the original guild setup revision required")
	}
	var op uint32
	var packet []byte
	if q := requested.GetDepositAccess(); q != nil {
		a.expectedRank, err = rankWithDeposit(view, q)
		if err != nil {
			return unsent(err.Error())
		}
		if proto.Equal(a.expectedRank, view.Ranks[q.GetRankIndex()]) {
			s.mu.Lock()
			defer s.mu.Unlock()
			a.op.RequestedStateObserved = true
			a.op.Phase = "already_observed"
			return proto.Clone(a.op).(*guildv1.Operation), nil
		}
		op, packet = opcode.CMSGGuildRank, encodeRank(a.expectedRank)
	} else {
		q := requested.GetPurchase()
		if view.PurchasedTabs != q.GetNextTabIndex() || view.SelfCopper == nil || view.GetSelfCopper() != q.GetExpectedCopper() ||
			view.CopperRevision != q.ExpectedCopperRevision {
			return unsent("the next tab or the observed purchaser wallet changed")
		}
		op = opcode.CMSGGuildBankBuyTab
		packet = append(binary.LittleEndian.AppendUint64(nil, vault.Guid), byte(q.GetNextTabIndex()))
	}
	s.mu.Lock()
	if s.closed || s.generation != source.generation || ctx.Err() != nil {
		s.mu.Unlock()
		return unsent("guild or visit changed before dispatch")
	}
	a.scope = source.scope
	a.entered = true
	a.op.Phase = "outcome_unconfirmed"
	s.active = a
	s.mu.Unlock()
	_, err = s.session.SendPacket(modcb.WithGuildSetup(ctx, source.digest), &modv1.SendPacketRequest{Opcode: op, Payload: packet, TransportScope: source.scope})
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case err == nil:
		a.op.TransportWritten = true
		a.op.Phase = "written_awaiting_observation"
	case modcb.PacketWasNotDispatched(err):
		a.entered = false
		a.op.Phase = "not_dispatched"
		a.op.Reason = err.Error()
	default:
		a.op.TransportOutcomeUnknown = true
		a.op.Reason = "original guild write outcome unknown"
	}
	return proto.Clone(a.op).(*guildv1.Operation), nil
}

func (s *Service) Receipt(ctx context.Context, q *guildv1.ReceiptRequest) (*guildv1.Operation, error) {
	if err := s.actor(q.GetActor()); err != nil {
		return nil, err
	}
	s.calls.Lock()
	defer s.calls.Unlock()
	s.mu.Lock()
	a := s.attempts[q.RequestId]
	if a == nil {
		s.mu.Unlock()
		return nil, status.Error(codes.NotFound, "unknown guild change")
	}
	source := a.op.GetDepositAccess().GetActor()
	var vault *guildv1.Vault
	if purchase := a.op.GetPurchase(); purchase != nil {
		source = purchase.Actor
		vault = purchase.Vault
	}
	if !proto.Equal(source, q.Actor) {
		s.mu.Unlock()
		return nil, denied("original actor, guild and visit required")
	}
	out := proto.Clone(a.op).(*guildv1.Operation)
	checkWallet := vault != nil && a.op.ObservedWalletDecrease == nil && a == s.active
	check := !s.closed && a.entered && (a.op.TransportWritten || a.op.TransportOutcomeUnknown) && (!a.op.RequestedStateObserved || checkWallet)
	s.mu.Unlock()
	if !check {
		return out, nil
	}
	view, observed, err := s.observe(ctx, source, vault)
	if err != nil || !sameVisit(a.scope, observed.scope) {
		return out, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.generation != observed.generation {
		return proto.Clone(a.op).(*guildv1.Operation), nil
	}
	if rank := a.expectedRank; rank != nil {
		a.op.RequestedStateObserved = int(rank.Index) < len(view.Ranks) && proto.Equal(view.Ranks[rank.Index], rank)
	} else {
		purchase := a.op.GetPurchase()
		a.op.RequestedStateObserved = a.op.RequestedStateObserved || view.PurchasedTabs == purchase.GetNextTabIndex()+1
		if checkWallet && a.op.RequestedStateObserved && view.SelfCopper != nil && view.CopperRevision > purchase.ExpectedCopperRevision && view.CopperRevision-purchase.ExpectedCopperRevision == 1 && view.GetSelfCopper() < purchase.GetExpectedCopper() {
			a.op.ObservedWalletDecrease = proto.Uint32(purchase.GetExpectedCopper() - view.GetSelfCopper())
		}
	}
	if a.op.RequestedStateObserved {
		a.op.Phase = "requested_state_observed"
	}
	return proto.Clone(a.op).(*guildv1.Operation), nil
}
