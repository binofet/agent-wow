package modrt

import (
	"context"
	"math"
	"strconv"
	"time"

	tradev1 "github.com/agent-wow/agent-wow/modules/buddy-trade/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/emptypb"
)

const policyTradeModule = "buddy-trade"

// Lua chooses the partner, terms and exact source. Presence matters: silently
// dropping a misspelled source would turn a donor into an armed recipient.
func policyGiftRequest(a map[string]any, sid string, body uint64) (*tradev1.WaterGiftRequest, bool) {
	u32 := func(name string, max float64) (uint32, bool) {
		n, ok := a[name].(float64)
		return uint32(n), ok && n >= 0 && n <= max && n == math.Trunc(n)
	}
	revision, rOK := instanceEntryUint64(a["revision"], true)
	peer, pOK := instanceEntryUint64(a["partnerGuid"], false)
	entry, eOK := u32("itemEntry", math.MaxUint32)
	count, cOK := u32("itemCount", math.MaxUint32)
	if !rOK || !pOK || peer == body || peer>>48 != 0 || !eOK || !cOK || entry == 0 || count == 0 {
		return nil, false
	}
	r := &tradev1.WaterGiftRequest{SessionId: sid, Revision: revision, PartnerGuid: peer, ItemEntry: entry, ItemCount: count}
	if len(a) == 10 {
		return r, true
	}
	item, ok := instanceEntryUint64(a["expectedItemGuid"], false)
	if !ok || item>>48 != 0x4000 || item&0xffffffffffff == 0 {
		return nil, false
	}
	r.ExpectedItemGuid = item
	if len(a) == 13 {
		var slotOK bool
		r.BackpackRevision, ok = instanceEntryUint64(a["backpackRevision"], false)
		r.BackpackSlot, slotOK = u32("backpackSlot", 15)
		return r, ok && slotOK
	}
	var bagOK, slotOK bool
	r.InventoryRevision, ok = instanceEntryUint64(a["inventoryRevision"], false)
	r.SourceBag, bagOK = u32("sourceBag", 4)
	r.SourceSlot, slotOK = u32("sourceSlot", 35)
	return r, len(a) == 14 && ok && bagOK && r.SourceBag > 0 && slotOK
}

// Return only the facts the party-gift policy consumes, including explicit
// zero counters. Do not relay arbitrary module results to a script.
func policyGiftView(s *tradev1.State) map[string]any {
	decimal := func(n uint64) string { return strconv.FormatUint(n, 10) }
	items := func(rows []*tradev1.Item) []any {
		out := []any{}
		for _, r := range rows {
			out = append(out, map[string]any{"metadataKnown": r.GetMetadataKnown(), "itemGuid": decimal(r.GetItemGuid()), "entry": r.GetEntry(), "count": r.GetCount(), "slot": r.GetSlot()})
		}
		return out
	}
	junk := []any{}
	for _, op := range s.JunkOperations {
		junk = append(junk, map[string]any{"status": op.GetStatus()})
	}
	return map[string]any{"sessionId": s.SessionId, "revision": decimal(s.Revision), "partnerGuid": decimal(s.PartnerGuid),
		"phase": s.Phase, "reason": s.Reason, "waterGiftArmed": s.WaterGiftArmed, "completedTrades": decimal(s.CompletedTrades),
		"giftTransportWrites": decimal(s.GetGiftTransportWrites()), "backpackKnown": s.BackpackKnown, "backpackRevision": decimal(s.BackpackRevision),
		"lastServerStatus": s.LastServerStatus, "ownRequestedItems": items(s.OwnRequestedItems), "partnerItems": items(s.PartnerItems), "ownRequestedCopper": s.OwnRequestedCopper, "partnerCopper": s.PartnerCopper,
		"lastJunkDisposal": map[string]any{"status": s.LastJunkDisposal.GetStatus()}, "junkOperations": junk}
}

func (p *SessionPolicy) resolveWaterGift(a map[string]any, capability string) (PolicyDispatch, error) {
	sid, _ := a["sessionId"].(string)
	self, _ := a["selfGuid"].(string)
	body, bOK := instanceEntryUint64(self, false)
	visit, vOK := instanceEntryUint64(a["visitId"], false)
	group, gOK := instanceEntryUint64(a["expectedGroupGuid"], false)
	seq, _ := a["observationSequence"].(string)
	if sid == "" || !bOK || !vOK || !gOK || seq == "" || !p.instanceEntryIdentity(sid, self, body) {
		return PolicyDispatch{}, status.Error(codes.InvalidArgument, "current party gift actor and observation required")
	}
	var req *tradev1.WaterGiftRequest
	var ok bool
	if capability == "water_gift" {
		if req, ok = policyGiftRequest(a, sid, body); !ok {
			return PolicyDispatch{}, status.Error(codes.InvalidArgument, "exact party gift terms and a single source required")
		}
	} else if len(a) != 6 {
		return PolicyDispatch{}, status.Error(codes.InvalidArgument, "unexpected party gift observation fields")
	}
	inst, read, err := p.manager.lookup(policyTradeModule, "state", true)
	if err != nil {
		return PolicyDispatch{}, err
	}
	trade, write, err := p.manager.lookup(policyTradeModule, "water_gift", true)
	if err != nil {
		return PolicyDispatch{}, err
	}
	matches := func(d protoreflect.MessageDescriptor) bool {
		return instanceEntryDescriptorMatches(d, (&tradev1.State{}).ProtoReflect().Descriptor(), map[protoreflect.FullName]bool{})
	}
	if inst != trade || read.Path() != tradev1.BuddyTrade_GetState_FullMethodName || write.Path() != tradev1.BuddyTrade_WaterGift_FullMethodName ||
		!observedRequestMatches(read.Descriptor().Input(), &emptypb.Empty{}) || !observedRequestMatches(write.Descriptor().Input(), &tradev1.WaterGiftRequest{}) ||
		!matches(read.Descriptor().Output()) || !matches(write.Descriptor().Output()) {
		return PolicyDispatch{}, status.Error(codes.FailedPrecondition, "incompatible party gift contract")
	}

	return PolicyDispatch{Module: policyTradeModule, Send: func(ctx context.Context) (behavior.ActionOutcome, map[string]any) {
		payload := map[string]any{"capability": capability, "effect_observed": false}
		stop := func(reason string) (behavior.ActionOutcome, map[string]any) {
			payload["error"], payload["transport_written"] = reason, false
			return behavior.ActionNotDispatched, payload
		}
		unknown := func(reason string) (behavior.ActionOutcome, map[string]any) {
			payload["error"], payload["reconciliationRequired"] = reason, true
			return behavior.ActionUnknown, payload
		}
		current, observed := ctx.Value(policyEncounterVisitKey{}).(policyEncounterObservation)
		origin := modsession.WriteOriginFromContext(ctx)
		if !observed || current.visit != visit || current.sequence != seq || current.group != group || origin.Writer != "lua" || origin.Module != policyTradeModule || origin.SessionID != sid || origin.ActionID == "" || !p.instanceEntryIdentity(sid, self, body) {
			return stop("party gift observation changed")
		}
		probe, cancel := context.WithTimeout(ctx, 2*time.Second)
		ready, err := grpc_health_v1.NewHealthClient(inst.conn).Check(probe, &grpc_health_v1.HealthCheckRequest{Service: modcb.PolicyGiftService})
		cancel()
		if err != nil || ready.GetStatus() != grpc_health_v1.HealthCheckResponse_SERVING {
			return stop("scoped party gift service unavailable")
		}
		ctx = (modcb.PolicyGiftScope{Self: body, Visit: visit, Group: group}).With(ctx)
		before := new(tradev1.State)
		var header metadata.MD
		readCtx := context.WithValue(ctx, policyObservationReadKey{}, read.Path())
		if err := p.manager.invoke(readCtx, internalCall, "session-policy", policyTradeModule, inst, read, &emptypb.Empty{}, before, grpc.Header(&header)); err != nil {
			return stop(err.Error())
		}
		if ack := header.Get(modcb.PolicyGiftScopeKey); len(ack) != 1 || ack[0] != "1" || before.SessionId != sid || before.GiftTransportWrites == nil {
			return stop("scoped party gift observation unavailable")
		}
		if req == nil {
			view := policyGiftView(before)
			if v := header.Get(modcb.PolicyGiftUnknownKey); len(v) > 0 {
				view["giftUnconfirmed"] = true
			}
			if origin := header.Get(modcb.PolicyGiftRevisionKey); len(origin) == 1 {
				view["giftRequestRevision"] = origin[0]
			}
			payload["trade"], payload["transport_written"] = view, false
			return behavior.ActionConfirmed, payload
		}
		if before.Revision != req.Revision || !p.instanceEntryIdentity(sid, self, body) {
			return stop("party gift revision or session changed")
		}
		res := new(tradev1.State)
		var trailer metadata.MD
		callErr := p.manager.invoke(ctx, internalCall, "session-policy", policyTradeModule, trade, write, req, res, grpc.Trailer(&trailer))
		proof, valid := modcb.ReadPolicyGiftReceipt(trailer)
		if !valid || proof.Revision != req.Revision {
			if callErr != nil {
				return unknown(callErr.Error())
			}
			return unknown("party gift dispatch proof unavailable")
		}
		if proof.Disposition == modcb.GiftNotReserved {
			if callErr == nil {
				return unknown("inconsistent party gift refusal")
			}
			payload["reservation"] = "not_reserved"
			payload["leaseOutcomeUnknown"] = proof.LeaseUnknown
			return stop(callErr.Error())
		}
		if (proof.Disposition == modcb.GiftArmed) != (req.ExpectedItemGuid == 0) {
			return unknown("party gift role mismatch")
		}
		// Bind transport before interpreting the mutable window. An
		// unconfirmed window cannot erase a positively written initiation.
		if proof.Disposition != modcb.GiftInitiateUnknown {
			payload["transport_written"] = proof.Disposition == modcb.GiftInitiateWritten
		}
		if callErr != nil {
			return unknown(callErr.Error())
		}
		if res.SessionId != sid || res.PartnerGuid != req.PartnerGuid || res.Revision <= before.Revision || res.GiftTransportWrites == nil || res.GetGiftTransportWrites() < before.GetGiftTransportWrites() {
			return unknown("party gift response lost its original binding")
		}
		view := policyGiftView(res)
		view["giftRequestRevision"] = strconv.FormatUint(proof.Revision, 10)
		payload["trade"] = view
		if proof.Disposition == modcb.GiftInitiateUnknown || proof.WindowUnknown || res.Phase == "GIFT_UNCONFIRMED" {
			view["giftUnconfirmed"] = true
			return unknown("party gift initiation or window unconfirmed")
		}
		return behavior.ActionSettledUnverified, payload
	}}, nil
}
