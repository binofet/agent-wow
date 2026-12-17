package buddytrade

import (
	"context"
	"math"
	"math/bits"
	"strconv"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	tradev1 "github.com/agent-wow/agent-wow/modules/buddy-trade/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

// One explicit authorization on the normal Trade service. Selected entry, count
// and recipient come from the caller; an invitation never supplies these terms.
type partyGift struct {
	request                                                 *tradev1.WaterGiftRequest
	group, visit                                            uint64
	scope                                                   *modv1.TransportScope
	initiated, began, offered, accepted, cancelAttempted    bool
	waitWorld, waitWindow                                   uint64
	unknown                                                 bool
	writing, openObserved, completeObserved, cancelObserved bool
	// serverClosed: the realm reported the trade closed or refused before any
	// own cancel. Its trade is already gone, so the cleanup cancel written
	// afterwards gets no answer; the realm's status is the observed outcome.
	serverClosed bool
	// cancelWrittenAt bounds the wait for the realm to answer an own cancel.
	cancelWrittenAt time.Time
}

// A written cancel the realm never answers (the trade already closed, the
// partner left or logged out, a lost status) settles after this wait. It is
// never a permanent CANCEL_SENT.
const giftCancelSettleWait = 30 * time.Second

type giftObservation struct {
	world *worldv1.SnapshotResponse
	scope *modv1.TransportScope
	group uint64
}

func giftRequestValid(r *tradev1.WaterGiftRequest, self uint64) bool {
	if r.GetPartnerGuid() == 0 || r.PartnerGuid == self || r.PartnerGuid>>48 != 0 || r.GetSessionId() == "" || r.ItemEntry == 0 || r.ItemCount == 0 {
		return false
	}
	if r.ExpectedItemGuid == 0 {
		return r.BackpackRevision == 0 && r.BackpackSlot == 0 && r.InventoryRevision == 0 && r.SourceBag == 0 && r.SourceSlot == 0
	}
	if !carriedItemGUID(r.ExpectedItemGuid) {
		return false
	}
	if r.InventoryRevision != 0 {
		return r.SourceBag >= 1 && r.SourceBag <= 4 && r.SourceSlot < 36 && r.BackpackRevision == 0 && r.BackpackSlot == 0
	}
	return r.BackpackRevision != 0 && r.BackpackSlot < 16 && r.SourceBag == 0 && r.SourceSlot == 0
}

func giftStack(w *worldv1.SnapshotResponse, r *tradev1.WaterGiftRequest) *worldv1.BackpackSlot {
	if r.ExpectedItemGuid == 0 {
		return nil
	}
	rows, bag, slot := w.Backpack, uint32(0), r.BackpackSlot
	if r.InventoryRevision != 0 {
		if w.InventoryRevision != r.InventoryRevision {
			return nil
		}
		var ok bool
		rows, ok = knownCarriedSlots(w, false)
		if !ok {
			return nil
		}
		bag, slot = r.SourceBag, r.SourceSlot
	} else if !knownBackpackReferences(w) || w.BackpackRevision != r.BackpackRevision {
		return nil
	}
	for _, worn := range w.SelfEquipment {
		if worn.GetItemGuid() == r.ExpectedItemGuid {
			return nil
		}
	}
	for _, item := range rows {
		if item.Bag == bag && item.Slot == slot && item.ItemGuid == r.ExpectedItemGuid && item.MetadataKnown && item.Entry == r.ItemEntry && item.StackCount == r.ItemCount {
			return item
		}
	}
	return nil
}

func giftWorldPeer(w *worldv1.SnapshotResponse, guid uint64) *worldv1.PlayerState {
	if w == nil || guid == 0 {
		return nil
	}
	if w.GetOwner().GetGuid() == guid {
		return w.Owner
	}
	for _, p := range w.GetNearbyPlayers() {
		if p.GetGuid() == guid {
			return p
		}
	}
	return nil
}
func giftAliveOutOfCombat(p *worldv1.PlayerState) bool {
	return p.GetPresent() && p.GetAliveKnown() && p.GetAlive() && p.GetUnitFlagsKnown() && p.GetUnitFlags()&0x80000 == 0
}

func giftPlayerCurrent(row *actionsv1.EncounterPlayer, raw *worldv1.PlayerState, mapID uint32, own bool) bool {
	return row != nil && raw != nil && row.Guid == raw.Guid && row.Present && giftAliveOutOfCombat(raw) &&
		row.AliveKnown && row.GetAlive() &&
		row.MapKnown && row.MapId != nil && *row.MapId == mapID && raw.MapKnown && raw.MapId == mapID &&
		row.CombatKnown && !row.InCombat &&
		row.PositionKnown && !row.PositionInferred && (own || !row.PositionEstimated) && row.PositionAgeKnown &&
		raw.PositionKnown && raw.PositionRevision != 0 && row.PositionRevision == raw.PositionRevision && row.MovementKnown && !row.Moving &&
		(own && row.PositionEstimated || !raw.PositionInferred && raw.MovementFlagsKnown && raw.MovementFlags&0xff == 0)
}

// The socket owner counts every queued World callback, before World classifies it.
func giftWorldPacketCount(w *worldv1.SnapshotResponse) uint64 {
	n, carry := bits.Add64(w.GetObservedPackets(), w.GetIgnoredPackets(), 0)
	total, carry2 := bits.Add64(n, w.GetMalformedPackets(), 0)
	if carry != 0 || carry2 != 0 || total == math.MaxUint64 {
		return 0
	}
	return total
}

func giftScope(w *worldv1.SnapshotResponse) *modv1.TransportScope {
	a, p := w.GetSelfMotionAuthority(), w.GetSelf()
	scope := a.GetTransportScope()
	if w.GetObservedPackets() == 0 || giftWorldPacketCount(w) == 0 || a.GetSelfGuid() != p.GetGuid() || p.GetGuid() == 0 || !p.GetPresent() || !p.GetMapKnown() ||
		w.GetVisitRevision() == 0 || a.GetVisitRevision() != w.VisitRevision || !scope.GetVisitBound() || scope.GetSelfGuid() != p.Guid ||
		scope.GetVisitRevision() == 0 || scope.GetMotionRevision() == 0 || scope.GetConnectionId() == "" || scope.GetMapId() != p.MapId {
		return nil
	}
	return scope
}
func (g *partyGift) sameScope(scope *modv1.TransportScope) bool {
	return scope.GetVisitBound() && scope.GetSelfGuid() == g.scope.SelfGuid && scope.GetMapId() == g.scope.MapId &&
		scope.GetVisitRevision() == g.scope.VisitRevision && scope.GetConnectionId() == g.scope.ConnectionId
}

func (s *Service) observeGift(ctx context.Context, r *tradev1.WaterGiftRequest) (*giftObservation, error) {
	o := &actionsv1.EncounterObservationResponse{}
	if err := s.invoke(ctx, "buddy-actions", "encounter_observation", &emptypb.Empty{}, o); err != nil {
		return nil, err
	}
	w, err := s.world(ctx)
	if err != nil {
		return nil, err
	}
	scope := giftScope(w)
	group := o.GetParty().GetGroup()
	if o.SessionId != r.SessionId || o.SelfGuid != s.selfGUID || scope == nil || o.VisitId != w.VisitRevision || o.MapId == nil || *o.MapId != scope.MapId ||
		o.WorldObservationRevision == 0 || o.WorldObservationRevision > w.ObservedPackets || o.Navigation == nil || o.Navigation.MotionUnconfirmed ||
		!group.GetKnown() || !group.GetInGroup() || group.GetGroupGuid() == 0 {
		return nil, status.Error(codes.FailedPrecondition, "current party and body visit required")
	}
	var selfOnline, peerOnline bool
	for _, m := range group.Members {
		if m.GetGuid() == s.selfGUID && m.GetSelf() {
			selfOnline = m.Online
		}
		if m.GetGuid() == r.PartnerGuid && !m.GetSelf() {
			peerOnline = m.Online
		}
	}
	me, other := o.Players[strconv.FormatUint(s.selfGUID, 10)], o.Players[strconv.FormatUint(r.PartnerGuid, 10)]
	raw := giftWorldPeer(w, r.PartnerGuid)
	if !selfOnline || !peerOnline || !giftPlayerCurrent(me, w.Self, scope.MapId, true) || !giftPlayerCurrent(other, raw, scope.MapId, false) {
		return nil, status.Error(codes.FailedPrecondition, "current stopped living party participants outside combat required")
	}
	dx, dy, dz := float64(me.X-other.X), float64(me.Y-other.Y), float64(me.Z-other.Z)
	if !(dx*dx+dy*dy+dz*dz <= 100) {
		return nil, status.Error(codes.FailedPrecondition, "party gift recipient outside observed trade range")
	}
	if r.ExpectedItemGuid != 0 && giftStack(w, r) == nil {
		return nil, status.Error(codes.FailedPrecondition, "original whole carried stack or inventory revision changed")
	}
	return &giftObservation{w, scope, group.GroupGuid}, nil
}

func (s *Service) WaterGift(ctx context.Context, r *tradev1.WaterGiftRequest) (*tradev1.State, error) {
	scope, scoped := modcb.IncomingPolicyGiftScope(ctx)
	proof := modcb.PolicyGiftReceipt{Revision: r.GetRevision(), Disposition: modcb.GiftNotReserved}
	if scoped {
		// A transport error without this exact trailer proves nothing.
		defer func() { _ = grpc.SetTrailer(ctx, proof.Trailer()) }()
	}
	if !giftRequestValid(r, s.selfGUID) {
		return nil, status.Error(codes.InvalidArgument, "exact party recipient, whole-stack terms and one source encoding required")
	}
	s.opMu.Lock()
	defer s.opMu.Unlock()
	call, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	s.mu.Lock()
	err := s.boundLocked(r.SessionId, r.Revision)
	free := s.gift == nil && (s.state.Phase == "IDLE" || s.state.Phase == "COMPLETE") && !s.pendingBegin && !s.pendingCancel && !s.cancelUnconfirmedLocked() && s.junkPending == nil
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if !free {
		return nil, status.Error(codes.FailedPrecondition, "trade or inventory operation already active")
	}
	facts, err := s.observeGift(call, r)
	if err != nil {
		return nil, err
	}
	if scoped && (scope.Self != s.selfGUID || scope.Visit != facts.world.VisitRevision || scope.Group != facts.group) {
		return nil, status.Error(codes.FailedPrecondition, "selected party gift body, visit or group changed")
	}
	g := &partyGift{request: proto.Clone(r).(*tradev1.WaterGiftRequest), group: facts.group, visit: facts.world.VisitRevision, scope: facts.scope}
	if r.ExpectedItemGuid != 0 {
		if err = s.acquire(call); err != nil {
			proof.LeaseUnknown = err == errMissingTradeToken || (status.Code(err) != codes.FailedPrecondition && status.Code(err) != codes.InvalidArgument)
			return nil, err
		}
		facts, err = s.finalGift(call, g)
		if err != nil {
			proof.LeaseUnknown = s.releaseInteraction(call) != nil
			return nil, err
		}
	}
	s.mu.Lock()
	if err = s.boundLocked(r.SessionId, r.Revision); err != nil {
		s.mu.Unlock()
		if r.ExpectedItemGuid != 0 {
			proof.LeaseUnknown = s.releaseInteraction(call) != nil
		}
		return nil, err
	}
	s.resetLocked("IDLE")
	if scoped {
		s.policyGiftRevision = proto.Uint64(r.Revision)
	}
	s.state.PartnerGuid = r.PartnerGuid
	s.gift = g
	s.deadline = s.now().Add(20 * time.Second)
	s.state.WaterGiftArmed = r.ExpectedItemGuid == 0
	if s.state.WaterGiftArmed {
		proof.Disposition = modcb.GiftArmed
		s.state.Reason = "waiting_for_water_gift_invitation"
		s.mu.Unlock()
		return s.snapshot(), nil
	}
	proof.Disposition = modcb.GiftInitiateUnknown // never certify a refusal once reserved
	s.state.Phase = "REQUESTED"
	g.initiated = true
	g.writing = true
	window := s.tradeWindows
	s.mu.Unlock()
	proof.Disposition = s.sendGift(call, g, facts, window, opcode.CMSGInitiateTrade, u64(r.PartnerGuid))
	s.mu.Lock()
	proof.WindowUnknown = g.unknown
	snapshot := proto.Clone(s.state).(*tradev1.State)
	s.mu.Unlock()
	return snapshot, nil
}

func (s *Service) finalGift(ctx context.Context, g *partyGift) (*giftObservation, error) {
	// Renew the original trade token. A competing owner or an expired token
	// cannot be replaced here. Its validated duration covers this 3s call.
	lease := tradeConsentAdmission{token: s.token}
	if err := lease.renew(ctx, s); err != nil {
		return nil, err
	}
	facts, err := s.observeGift(ctx, g.request)
	if err != nil {
		return nil, err
	}
	if facts.group != g.group || facts.world.VisitRevision != g.visit || !g.sameScope(facts.scope) || ctx.Err() != nil || !s.now().Before(lease.until) {
		return nil, status.Error(codes.FailedPrecondition, "party gift body, visit, lease or party changed")
	}
	return facts, nil
}

func (s *Service) sendGift(ctx context.Context, g *partyGift, facts *giftObservation, windows uint64, op uint32, data []byte) (initial modcb.GiftDisposition) {
	proof := modcb.PartyGiftWindow{World: giftWorldPacketCount(facts.world), Windows: windows, Group: g.group, Partner: g.request.PartnerGuid}
	_, err := s.session.SendPacket(s.windowContext(ctx, proof, op), &modv1.SendPacketRequest{Opcode: op, Payload: data, TransportScope: facts.scope})
	if op == opcode.CMSGInitiateTrade {
		switch {
		case err == nil:
			initial = modcb.GiftInitiateWritten
		case modcb.PacketWasNotDispatched(err):
			initial = modcb.GiftInitiateNotDispatched
		default:
			initial = modcb.GiftInitiateUnknown
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		s.state.TransportWrites++
		if s.state.GiftTransportWrites != nil && *s.state.GiftTransportWrites < math.MaxUint64 {
			(*s.state.GiftTransportWrites)++
		}
	}
	if s.gift != g {
		return
	}
	g.writing = false
	if g.openObserved {
		g.openObserved = false
		if err != nil || g.unknown {
			// OPEN has no partner identity. Without a confirmed original
			// INITIATE/BEGIN, no further operation may use this window.
			s.holdGiftWindowLocked(g, "original_trade_window_unconfirmed")
			return
		}
		if s.state.Phase == "REQUESTED" || s.state.Phase == "INVITED" {
			s.state.Phase = "OPEN"
			if !s.pendingCancel {
				s.state.Reason = "party_gift_window_observed"
			}
			s.state.Revision++
		}
	}
	if err == nil {
		switch op {
		case opcode.CMSGAcceptTrade:
			s.state.AcceptTransportWritten = true
		case opcode.CMSGCancelTrade:
			s.cancelWritten = true
			g.cancelWrittenAt = s.now()
		}
		s.finishGiftLocked(g)
		return
	}
	if s.state.Phase == "GIFT_UNCONFIRMED" {
		return
	}
	if modcb.PacketWasNotDispatched(err) {
		// Nothing entered the socket. A future ordinary tick may reconsider only
		// the still-open original stage, after the new facts are observed.
		switch op {
		case opcode.CMSGInitiateTrade:
			g.initiated = false
		case opcode.CMSGBeginTrade:
			g.began = false
		case opcode.CMSGSetTradeItem:
			g.offered = false
			s.state.OwnRequestedItems = nil
		case opcode.CMSGAcceptTrade:
			g.accepted = false
			if g.completeObserved {
				g.unknown = true
				s.state.Phase, s.state.Reason = "GIFT_UNCONFIRMED", "completion_preceded_unwritten_accept"
				s.state.Revision++
				return
			}
			if s.state.Phase == "ACCEPT_SENT" {
				s.state.Phase = "OPEN"
			}
		case opcode.CMSGCancelTrade:
			g.cancelAttempted = false
			s.pendingCancel = true
		}
		g.waitWorld, g.waitWindow = proof.World, proof.Windows
		s.state.Reason = "party_gift_not_dispatched"
	} else {
		g.unknown = true
		s.state.Reason = "transport_unconfirmed_no_retry"
		s.finishGiftLocked(g)
	}
	s.state.Revision++
	return
}
