package buddytrade

import (
	"context"
	"math"
	"strconv"
	"sync"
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
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/emptypb"
)

const cancelIndicatedAndWritten = "server_cancel_indicated_cleanup_written"
const cancelWritePending = "server_cancel_indicated_cleanup_pending"

type sessionAPI interface {
	SendPacket(context.Context, *modv1.SendPacketRequest, ...grpc.CallOption) (*emptypb.Empty, error)
	InvokeModule(context.Context, *modv1.InvokeModuleRequest, ...grpc.CallOption) (*modv1.InvokeModuleResponse, error)
}
type Service struct {
	tradev1.UnimplementedBuddyTradeServer
	session                     sessionAPI
	selfGUID                    uint64
	opMu                        sync.Mutex
	mu                          sync.Mutex
	state                       *tradev1.State
	now                         func() time.Time
	deadline, renewAt           time.Time
	token                       string // protected by opMu, never returned through status
	pendingBegin, pendingCancel bool
	cancelWritten               bool
	// cancelWrittenAt bounds the wait for the realm to answer an own cancel.
	cancelWrittenAt             time.Time
	tradeWindows                uint64
	windowScope                 *modv1.TransportScope // retained for the original ordinary trade
	opening                     bool
	openObserved                bool
	beginWritten                bool
	accepting, completeObserved bool
	gift                        *partyGift
	policyGiftRevision          *uint64 // retained through terminal status until the next trade
	partnerSpell                uint32
	serviceItem                 tradeServiceItem
	pickLock                    tradePickLock
	pickLockCount               byte
	names                       map[uint32]string
	queried                     map[uint32]bool
	metadata                    map[uint32]itemMetadata
	lookup                      itemLookupRuntime
	junkPending                 *tradev1.JunkDisposal
	carriedJunkProof            *carriedJunkProof
	junkRequests                map[string]*junkRequestRecord
	junkUntil, junkNext         time.Time
	// staleCancel: an open pressed past an uncertain trade wrote a CANCEL
	// first; the next status 3 before this request's window opens may answer
	// either trade.
	staleCancel bool
}

func NewService(session sessionAPI, sessionID string, selfGUID uint64) *Service {
	return &Service{session: session, selfGUID: selfGUID, now: time.Now, names: map[uint32]string{}, queried: map[uint32]bool{}, metadata: map[uint32]itemMetadata{}, state: &tradev1.State{SessionId: sessionID, Phase: "IDLE", GiftTransportWrites: proto.Uint64(0), Limitation: "Open accepts a visible player GUID. Ordinary offers use whole backpack stacks or copper. Explicit party gifts bind the source stack and recipient. Each trade requires realm confirmation."}}
}

// Both launch modes expose the same trade mechanics. Existing launchers may
// still call this constructor for an independently controlled character.
func NewIndependentService(session sessionAPI, sessionID string, selfGUID uint64) *Service {
	return NewService(session, sessionID, selfGUID)
}
func (s *Service) invoke(ctx context.Context, module, method string, input, output proto.Message) error {
	if s.session == nil {
		return status.Error(codes.FailedPrecondition, "session unavailable")
	}
	request, err := anypb.New(input)
	if err != nil {
		return err
	}
	response, err := s.session.InvokeModule(ctx, &modv1.InvokeModuleRequest{Module: module, Method: method, Request: request})
	if err != nil {
		return err
	}
	if response == nil || response.Result == nil {
		return status.Error(codes.FailedPrecondition, "dependency returned no result")
	}
	return response.Result.UnmarshalTo(output)
}
func (s *Service) send(ctx context.Context, op uint32, payload []byte) error {
	if modcb.TradeWindowInput(op) {
		return status.Error(codes.FailedPrecondition, "original trade window proof required")
	}
	if s.session == nil {
		return status.Error(codes.FailedPrecondition, "session unavailable")
	}
	_, err := s.session.SendPacket(ctx, &modv1.SendPacketRequest{Opcode: uint32(op), Payload: payload})
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.state.Reason = "transport_unconfirmed_no_retry"
		return err
	}
	s.state.TransportWrites++
	return nil
}
func (s *Service) snapshot() *tradev1.State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return proto.Clone(s.state).(*tradev1.State)
}
func (s *Service) boundLocked(session string, revision uint64) error {
	if session != s.state.SessionId || revision != s.state.Revision {
		return status.Error(codes.FailedPrecondition, "trade session or revision changed")
	}
	return nil
}
func active(phase string) bool {
	return phase == "REQUESTED" || phase == "INVITED" || phase == "OPEN" || phase == "ACCEPT_SENT"
}
func (s *Service) unresolvedAcceptLocked() bool {
	return s.state.Phase == "ACCEPT_SENT" && s.state.Reason == "accept_trade_write_unconfirmed"
}
func (s *Service) cancelUnconfirmedLocked() bool {
	return (s.state.Phase == "CANCEL_SENT" || s.state.Phase == "CLOSED") && s.state.Reason == "transport_unconfirmed_no_retry"
}

// uncertainTradeLocked is a trade record whose outcome the realm never
// settled: an unconfirmed window or accept, or a cancel whose write was
// uncertain. It holds no native retry; only a Lua press or a realm answer ends it.
func (s *Service) uncertainTradeLocked() bool {
	return s.gift == nil && !s.pendingCancel && (s.state.Phase == "WINDOW_UNCONFIRMED" || s.unresolvedAcceptLocked() || s.cancelUnconfirmedLocked())
}

// supersedeUncertainLocked keeps the uncertain record's own phase and reason
// when a new Lua press replaces it. Nothing about its outcome is inferred.
func (s *Service) supersedeUncertainLocked() {
	s.state.UncertainTradesSuperseded++
	s.state.LastSupersededTrade = s.state.Phase + ":" + s.state.Reason
}

// pressCancelAfterUncertain writes a new CMSG_CANCEL_TRADE as its own press.
// The realm cancels whatever trade it holds and answers only if one existed
// (Player::TradeCancel), so this never replays an earlier write.
func (s *Service) pressCancelAfterUncertain(ctx context.Context) error {
	w, err := s.world(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if !s.uncertainTradeLocked() {
		s.mu.Unlock()
		return nil
	}
	s.supersedeUncertainLocked()
	if !sameTradeVisit(s.windowScope, giftScope(w)) {
		// The trade's visit is over; its window proof can no longer be written.
		s.resetLocked("CLOSED")
		s.state.Reason = "uncertain_trade_ended_by_visit_change"
		s.mu.Unlock()
		s.release(ctx)
		return nil
	}
	partner, window := s.state.PartnerGuid, s.tradeWindows
	s.state.Phase, s.state.Reason = "CANCEL_SENT", "cancel_pressed_after_uncertain_trade"
	s.cancelWritten, s.pendingBegin, s.accepting = false, false, false
	s.state.PartnerAccepted = false
	s.state.Revision++
	s.mu.Unlock()
	err = s.sendPeer(ctx, w, partner, window, opcode.CMSGCancelTrade, nil)
	s.mu.Lock()
	switch {
	case err == nil:
		s.cancelWritten = true
	case modcb.PacketWasNotDispatched(err):
		s.state.Reason = "cancel_not_dispatched"
	default:
		s.state.Reason = "transport_unconfirmed_no_retry"
	}
	s.state.Revision++
	s.mu.Unlock()
	s.release(ctx)
	return err
}
func (s *Service) world(ctx context.Context) (*worldv1.SnapshotResponse, error) {
	w := &worldv1.SnapshotResponse{}
	err := s.invoke(ctx, "buddy-world", "snapshot", &worldv1.SnapshotRequest{}, w)
	if err != nil {
		return nil, err
	}
	if w.Self == nil || w.Self.Guid != s.selfGUID {
		return nil, status.Error(codes.FailedPrecondition, "wrong character observation")
	}
	return w, nil
}
func (s *Service) inventory(ctx context.Context) (*worldv1.SnapshotResponse, error) {
	w, err := s.world(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if s.junkPending.GetInventoryRevision() != 0 && s.carriedJunkProof != nil {
		s.carriedJunkProof.observe(w, s.junkPending)
	}
	if w.SelfCopperRevision >= s.state.CopperRevision {
		s.state.CopperKnown = w.SelfCopperKnown
		s.state.Copper = w.SelfCopper
		s.state.CopperRevision = w.SelfCopperRevision
	}
	s.state.BackpackKnown = w.BackpackKnown && len(w.Backpack) == 16
	s.state.BackpackRevision = w.BackpackRevision
	s.state.Backpack = nil
	query := []uint32{}
	if s.state.BackpackKnown {
		for _, item := range w.Backpack {
			if item == nil || item.Slot >= 16 || item.Bag != 0 {
				s.state.BackpackKnown = false
				s.state.Backpack = nil
				break
			}
			if item.ItemGuid == 0 {
				continue
			}
			s.state.Backpack = append(s.state.Backpack, &tradev1.Item{Slot: item.Slot, Entry: item.Entry, Count: item.StackCount, ItemGuid: item.ItemGuid, MetadataKnown: item.MetadataKnown, Name: s.names[item.Entry]})
			if item.MetadataKnown && item.Entry != 0 && !s.queried[item.Entry] && len(s.queried) < 128 {
				s.queried[item.Entry] = true
				query = append(query, item.Entry)
			}
		}
	}
	s.mu.Unlock()
	for _, entry := range query {
		if err := s.send(ctx, opcode.CMSGItemQuerySingle, u32(entry)); err != nil {
			break
		}
	}
	return w, nil
}
func (s *Service) GetState(ctx context.Context, _ *emptypb.Empty) (*tradev1.State, error) {
	read, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if scope, scoped := modcb.IncomingPolicyGiftScope(read); scoped {
		return s.policyGiftState(read, scope)
	}
	if _, err := s.inventory(read); err != nil {
		return nil, err
	}
	return s.snapshot(), nil
}

var errMissingTradeToken = status.Error(codes.FailedPrecondition, "trade pause missing token")

func (s *Service) acquire(ctx context.Context) error {
	lease := &actionsv1.InteractionLease{}
	if err := s.invoke(ctx, "buddy-actions", "acquire_interaction", &actionsv1.InteractionRequest{Owner: "trade", Token: s.token, LeaseMs: 30000}, lease); err != nil {
		return err
	}
	if lease.Token == "" {
		return errMissingTradeToken
	}
	s.token = lease.Token
	s.renewAt = s.now().Add(10 * time.Second)
	return nil
}
func (s *Service) release(ctx context.Context) {
	_ = s.releaseInteraction(ctx)
}

func (s *Service) releaseInteraction(ctx context.Context) error {
	if s.token == "" {
		return nil
	}
	token := s.token
	s.token = ""
	return s.invoke(ctx, "buddy-actions", "release_interaction", &actionsv1.InteractionRelease{Owner: "trade", Token: token}, &actionsv1.State{})
}
func (s *Service) nearbyPeer(ctx context.Context, guid uint64, observedOwner bool) (*worldv1.SnapshotResponse, uint64, error) {
	a := &actionsv1.State{}
	if err := s.invoke(ctx, "buddy-actions", "status", &emptypb.Empty{}, a); err != nil {
		return nil, 0, err
	}
	w, err := s.world(ctx)
	if err != nil {
		return nil, 0, err
	}
	if guid == 0 && observedOwner {
		guid = w.GetOwner().GetGuid()
	}
	other, point := giftWorldPeer(w, guid), a.Position
	if !s.validPeer(guid) || giftScope(w) == nil || !giftAliveOutOfCombat(w.Self) || !giftAliveOutOfCombat(other) ||
		!other.GetMapKnown() || !other.GetPositionKnown() || other.GetPositionInferred() ||
		!point.GetKnown() || !point.GetMapKnown() || point.MapId != other.MapId || point.MapId != w.Self.MapId || a.Moving || a.MotionUnconfirmed || a.CastPending {
		return nil, 0, status.Error(codes.FailedPrecondition, "current stopped self and visible trade partner required")
	}
	dx, dy, dz := float64(point.X-other.X), float64(point.Y-other.Y), float64(point.Z-other.Z)
	if !(dx*dx+dy*dy+dz*dz <= 100) || (other.MovementFlags&0xff != 0 && other.PositionAgeMs > 1500) {
		return nil, 0, status.Error(codes.FailedPrecondition, "observed partner outside trade range")
	}
	return w, guid, nil
}

func (s *Service) validPeer(guid uint64) bool {
	return guid != 0 && guid != s.selfGUID && guid>>48 == 0
}

func (s *Service) nearby(ctx context.Context) error {
	s.mu.Lock()
	partner := s.state.PartnerGuid
	s.mu.Unlock()
	_, _, err := s.nearbyPeer(ctx, partner, false)
	return err
}

func (s *Service) resetLocked(phase string) {
	s.policyGiftRevision = nil
	s.pendingBegin, s.pendingCancel, s.cancelWritten = false, false, false
	s.staleCancel = false
	s.state.Phase = phase
	s.state.PartnerGuid = 0
	s.windowScope = nil
	s.opening, s.openObserved, s.beginWritten = false, false, false
	s.accepting, s.completeObserved = false, false
	s.state.PartnerAccepted = false
	s.state.AcceptTransportWritten = false
	s.state.OwnRequestedItems = nil
	s.state.OwnRequestedCopper = 0
	s.state.PartnerItems = nil
	s.state.PartnerCopper = 0
	s.state.Reason = ""
	s.partnerSpell, s.serviceItem, s.pickLock = 0, tradeServiceItem{}, tradePickLock{}
	s.state.Revision++
}
func (s *Service) Open(ctx context.Context, r *tradev1.BoundRequest) (*tradev1.State, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if r == nil {
		return nil, status.Error(codes.InvalidArgument, "request required")
	}
	s.mu.Lock()
	err := s.boundLocked(r.SessionId, r.Revision)
	// An uncertain earlier trade does not hold a new Lua press; see below.
	busy := s.gift != nil || active(s.state.Phase) && !s.unresolvedAcceptLocked() || s.pendingCancel || s.junkPending != nil
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if busy {
		return nil, status.Error(codes.FailedPrecondition, "trade already active")
	}
	call, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	before, partner, err := s.nearbyPeer(call, r.PartnerGuid, r.PartnerGuid == 0)
	if err != nil {
		return nil, err
	}
	if err := s.consentToRequest(call, r.SessionId, r.Revision, partner, "open", map[string]any{}); err != nil {
		return nil, err
	}
	if err := s.peerLease(call); err != nil {
		return nil, err
	}
	world, currentPeer, err := s.nearbyPeer(call, r.PartnerGuid, r.PartnerGuid == 0)
	if err != nil || currentPeer != partner || !sameTradeVisit(giftScope(before), giftScope(world)) {
		s.release(call)
		return nil, status.Error(codes.FailedPrecondition, "trade partner or visit changed")
	}
	s.mu.Lock()
	if err := s.boundLocked(r.SessionId, r.Revision); err != nil {
		s.mu.Unlock()
		s.release(call)
		return nil, err
	}
	staleCancel, preCancel := false, ""
	if s.uncertainTradeLocked() {
		preCancel = "skipped_visit_changed"
		// The realm ignores INITIATE while it still holds a trade, so first
		// cancel whatever it may hold. The earlier record is kept, not replayed.
		s.supersedeUncertainLocked()
		if sameTradeVisit(s.windowScope, giftScope(world)) {
			oldPartner, oldWindow := s.state.PartnerGuid, s.tradeWindows
			s.mu.Unlock()
			err := s.sendPeer(call, world, oldPartner, oldWindow, opcode.CMSGCancelTrade, nil)
			staleCancel = err == nil || !modcb.PacketWasNotDispatched(err)
			switch {
			case err == nil:
				preCancel = "written"
			case staleCancel:
				preCancel = "transport_unknown"
			default:
				preCancel = "not_dispatched"
			}
			s.mu.Lock()
			if err := s.boundLocked(r.SessionId, r.Revision); err != nil {
				s.mu.Unlock()
				s.release(call)
				return nil, err
			}
		}
	}
	s.resetLocked("REQUESTED")
	s.staleCancel = staleCancel
	s.state.PreOpenCancel = preCancel
	s.state.PartnerGuid = partner
	s.windowScope = giftScope(world)
	s.opening = true
	window := s.tradeWindows
	s.deadline = s.now().Add(20 * time.Second)
	s.mu.Unlock()
	err = s.sendPeer(call, world, partner, window, opcode.CMSGInitiateTrade, u64(partner))
	s.finishOpening(partner, err)
	return s.snapshot(), nil
}
func (s *Service) fail(reason string) {
	s.mu.Lock()
	s.state.Reason = reason
	s.pendingCancel = true
	s.state.Revision++
	s.mu.Unlock()
}
func (s *Service) offerGate(session string, revision uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.boundLocked(session, revision); err != nil {
		return err
	}
	if s.gift != nil || s.state.Phase != "OPEN" || !s.validPeer(s.state.PartnerGuid) || s.state.AcceptTransportWritten || !s.beginWritten || s.pendingCancel {
		return status.Error(codes.FailedPrecondition, "trade is not open for changes")
	}
	return nil
}
func (s *Service) OfferItem(ctx context.Context, r *tradev1.ItemRequest) (*tradev1.State, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if r == nil || r.BackpackSlot >= 16 || r.TradeSlot >= 6 || r.ExpectedItemGuid == 0 {
		return nil, status.Error(codes.InvalidArgument, "one whole backpack stack and transfer slot required")
	}
	if err := s.offerGate(r.SessionId, r.Revision); err != nil {
		return nil, err
	}
	call, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := s.nearby(call); err != nil {
		return nil, err
	}
	w, err := s.inventory(call)
	if err != nil {
		return nil, err
	}
	if !w.BackpackKnown || w.BackpackRevision != r.BackpackRevision {
		return nil, status.Error(codes.FailedPrecondition, "backpack changed")
	}
	var selected *worldv1.BackpackSlot
	for _, item := range w.Backpack {
		if item != nil && item.Slot == r.BackpackSlot && item.Bag == 0 && item.ItemGuid == r.ExpectedItemGuid && item.MetadataKnown && item.Entry != 0 && item.StackCount > 0 {
			selected = item
		}
	}
	if selected == nil {
		return nil, status.Error(codes.FailedPrecondition, "stack is not confirmed in this backpack slot")
	}
	peer := s.snapshot().PartnerGuid
	offer := map[string]any{"backpackSlot": r.BackpackSlot, "tradeSlot": r.TradeSlot, "itemGuid": strconv.FormatUint(selected.ItemGuid, 10), "entry": selected.Entry, "count": selected.StackCount}
	if err := s.consentToRequest(call, r.SessionId, r.Revision, peer, "offer_item", offer); err != nil {
		return nil, err
	}
	if err := s.peerLease(call); err != nil {
		return nil, err
	}
	s.mu.Lock()
	if err := s.boundLocked(r.SessionId, r.Revision); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	for _, item := range s.state.OwnRequestedItems {
		if item.ItemGuid == selected.ItemGuid || item.Slot == r.TradeSlot {
			s.mu.Unlock()
			return nil, status.Error(codes.FailedPrecondition, "item or trade slot already offered")
		}
	}
	s.state.PartnerAccepted = false
	s.state.Revision++
	s.state.OwnRequestedItems = append(s.state.OwnRequestedItems, &tradev1.Item{Slot: r.TradeSlot, ItemGuid: selected.ItemGuid, Entry: selected.Entry, Count: selected.StackCount, Name: s.names[selected.Entry], MetadataKnown: true})
	partner, window := s.state.PartnerGuid, s.tradeWindows
	s.mu.Unlock()
	if err := s.sendPeer(call, w, partner, window, opcode.CMSGSetTradeItem, []byte{byte(r.TradeSlot), 255, byte(23 + r.BackpackSlot)}); err != nil {
		s.fail("item_offer_write_unconfirmed")
	}
	return s.snapshot(), nil
}
func (s *Service) OfferGold(ctx context.Context, r *tradev1.GoldRequest) (*tradev1.State, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if r == nil || r.Copper > 2147483647 {
		return nil, status.Error(codes.InvalidArgument, "exact legal copper amount required")
	}
	if err := s.offerGate(r.SessionId, r.Revision); err != nil {
		return nil, err
	}
	call, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	partner := s.snapshot().PartnerGuid
	w, _, err := s.nearbyPeer(call, partner, false)
	if err != nil {
		return nil, err
	}
	if !w.SelfCopperKnown || r.Copper > w.SelfCopper {
		return nil, status.Error(codes.FailedPrecondition, "current carried copper required")
	}
	if err := s.consentToRequest(call, r.SessionId, r.Revision, partner, "offer_gold", map[string]any{"copper": r.Copper}); err != nil {
		return nil, err
	}
	if err := s.peerLease(call); err != nil {
		return nil, err
	}
	s.mu.Lock()
	if err := s.boundLocked(r.SessionId, r.Revision); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	window := s.tradeWindows
	s.state.OwnRequestedCopper = r.Copper
	s.state.PartnerAccepted = false
	s.state.Revision++
	s.mu.Unlock()
	if err := s.sendPeer(call, w, partner, window, opcode.CMSGSetTradeGold, u32(r.Copper)); err != nil {
		s.fail("gold_offer_write_unconfirmed")
	}
	return s.snapshot(), nil
}
func (s *Service) cancelTrade(ctx context.Context, queued bool) error {
	s.mu.Lock()
	if !queued && s.uncertainTradeLocked() {
		s.mu.Unlock()
		return s.pressCancelAfterUncertain(ctx)
	}
	if s.unresolvedAcceptLocked() || s.state.Phase == "WINDOW_UNCONFIRMED" || s.windowScope == nil || queued && !s.pendingCancel {
		s.mu.Unlock()
		return nil
	}
	if !s.pendingCancel && (s.cancelUnconfirmedLocked() ||
		s.cancelWritten && s.state.Phase == "CLOSED" && s.state.LastServerStatus == 3 && s.state.Reason == cancelIndicatedAndWritten) {
		s.mu.Unlock()
		s.release(ctx)
		return nil
	}
	// Reserve before the write so a concurrent realm reply or new invitation wins.
	partner, window := s.state.PartnerGuid, s.tradeWindows
	s.state.Phase = "CANCEL_SENT"
	if s.state.LastServerStatus == 3 && s.state.Reason == "server_closed_or_rejected_trade" {
		s.state.Reason = cancelWritePending
	}
	s.cancelWritten = false
	s.state.PartnerAccepted = false
	s.state.Revision++
	s.pendingBegin = false
	s.pendingCancel = false
	s.mu.Unlock()
	w, err := s.world(ctx)
	if err == nil {
		err = s.sendPeer(ctx, w, partner, window, opcode.CMSGCancelTrade, nil)
	}
	if err != nil {
		s.mu.Lock()
		if s.state.PartnerGuid == partner && s.state.Phase == "CANCEL_SENT" {
			s.state.Reason = "transport_unconfirmed_no_retry"
		}
		s.mu.Unlock()
	}
	if err == nil {
		s.mu.Lock()
		// Status 3 can also be sent when accept rejects an untradeable item.
		// Keep the ordinary cleanup write and the original offers in the receipt.
		indicated := s.state.LastServerStatus == 3 && (s.state.Reason == cancelWritePending || s.state.Reason == "server_closed_or_rejected_trade")
		if !s.pendingCancel && (s.state.Phase == "CANCEL_SENT" || s.state.Phase == "CLOSED" && indicated) {
			s.cancelWritten = true
			s.cancelWrittenAt = s.now()
			if indicated {
				s.state.Phase, s.state.Reason = "CLOSED", cancelIndicatedAndWritten
				s.state.Revision++
			}
		}
		s.mu.Unlock()
	}
	s.release(ctx)
	return err
}
func (s *Service) Cancel(ctx context.Context, r *tradev1.BoundRequest) (*tradev1.State, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if r == nil {
		return nil, status.Error(codes.InvalidArgument, "request required")
	}
	s.mu.Lock()
	err := s.boundLocked(r.SessionId, r.Revision)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	call, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	s.mu.Lock()
	g := s.gift
	s.mu.Unlock()
	if g != nil {
		s.cancelGift(call, g)
	} else {
		_ = s.cancelTrade(call, false)
	}
	return s.snapshot(), nil
}
func (s *Service) Run(ctx context.Context) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.Tick(ctx)
		}
	}
}
func (s *Service) Tick(ctx context.Context) {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	call, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	s.mu.Lock()
	phase, pendingBegin, pendingCancel, accepted, deadline := s.state.Phase, s.pendingBegin, s.pendingCancel, s.state.PartnerAccepted, s.deadline
	unresolved := s.unresolvedAcceptLocked() || phase == "WINDOW_UNCONFIRMED"
	g := s.gift
	s.mu.Unlock()
	if g != nil {
		s.giftTick(call, g)
		return
	}
	s.mu.Lock()
	if phase == "CANCEL_SENT" && s.cancelWritten && !s.pendingCancel && !s.cancelUnconfirmedLocked() && !s.cancelWrittenAt.IsZero() &&
		!s.now().Before(s.cancelWrittenAt.Add(giftCancelSettleWait)) {
		// No realm answer to a written cancel: the trade is over for this
		// client (the realm already closed it, or the partner left).
		s.state.Phase, s.state.Reason = "CLOSED", "cancel_unanswered"
		s.state.PartnerAccepted = false
		s.state.Revision++
		s.mu.Unlock()
		s.release(call)
		return
	}
	s.mu.Unlock()
	if unresolved {
		s.release(call)
		return
	}
	if pendingCancel {
		_ = s.cancelTrade(call, true)
		return
	}
	if !active(phase) {
		s.junkTick(call)
		return
	}
	if !deadline.IsZero() && !s.now().Before(deadline) {
		s.fail("trade_timed_out")
		_ = s.cancelTrade(call, false)
		return
	}
	if pendingBegin {
		s.beginInvitedTrade(call)
		return
	}
	if s.token == "" || !s.now().Before(s.renewAt) {
		if err := s.acquire(call); err != nil {
			s.fail("trade_pause_unavailable")
			_ = s.cancelTrade(call, false)
			return
		}
	}
	// A trade must yield promptly if an enemy engages either companion. The
	// combat/healing controller resumes as soon as this lease is released.
	wCombat, err := s.world(call)
	peer := giftWorldPeer(wCombat, s.snapshot().PartnerGuid)
	if err != nil || !giftAliveOutOfCombat(wCombat.GetSelf()) || !giftAliveOutOfCombat(peer) {
		s.fail("trade_preempted_by_combat_or_unknown_state")
		_ = s.cancelTrade(call, false)
		return
	}
	if phase != "OPEN" || s.prepareTradePickLock(call, wCombat) || !accepted {
		return
	}
	consent, reason := s.requestTradeConsent(call, wCombat)
	if consent == nil {
		s.tradeConsentWait(reason)
		return
	}
	if err := consent.renew(call, s); err != nil {
		s.tradeConsentWait("trade_consent_lease_unconfirmed")
		return
	}
	if err := s.nearby(call); err != nil {
		s.fail("trade_partner_not_nearby")
		return
	}
	// Nearby's Actions observation may follow a lease revocation/replacement.
	// Status exposes no token, so prove the same token again before last World.
	if err := consent.renew(call, s); err != nil {
		s.tradeConsentWait("trade_consent_lease_unconfirmed")
		return
	}
	// Check every offered GUID and entire stack again immediately before consent.
	w, err := s.inventory(call)
	if err != nil {
		s.fail("inventory_unavailable_at_accept")
		return
	}
	s.mu.Lock()
	if s.state.Phase != "OPEN" || !s.state.PartnerAccepted || !s.serviceOfferReadyLocked() {
		s.mu.Unlock()
		return
	}
	for _, offered := range s.state.OwnRequestedItems {
		found := false
		for _, item := range w.Backpack {
			if item != nil && item.MetadataKnown && item.ItemGuid == offered.ItemGuid && item.Entry == offered.Entry && item.StackCount == offered.Count {
				found = true
			}
		}
		if !w.BackpackKnown || !found {
			s.mu.Unlock()
			s.fail("offered_stack_changed")
			return
		}
	}
	if !consent.readyLocked(call, s, w) {
		s.mu.Unlock()
		s.tradeConsentWait("trade_consent_context_changed_before_accept")
		return
	}
	s.state.Phase = "ACCEPT_SENT"
	partner, window := s.state.PartnerGuid, s.tradeWindows
	s.accepting, s.completeObserved = true, false
	s.pickLock.accepted = s.pickLock.queued
	s.state.PartnerAccepted = false
	s.state.Revision++
	s.mu.Unlock()
	err = s.sendPeer(call, w, partner, window, opcode.CMSGAcceptTrade, nil)
	s.finishAccept(partner, err)
}
func (s *Service) OnPacket(_ context.Context, p *modv1.WorldPacket) (*emptypb.Empty, error) {
	if p == nil {
		return &emptypb.Empty{}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if p.Opcode == uint32(opcode.SMSGTradeStatus) || p.Opcode == uint32(opcode.SMSGTradeStatusExtended) {
		if s.tradeWindows < math.MaxUint64 {
			s.tradeWindows++
		}
		if s.gift == nil && s.windowScope != nil && active(s.state.Phase) && !sameTradeVisit(s.windowScope, p.TransportScope) {
			s.pendingBegin, s.pendingCancel, s.opening, s.accepting = false, false, false, false
			s.state.Phase, s.state.Reason = "WINDOW_UNCONFIRMED", "trade_visit_changed"
			s.state.Revision++
			return &emptypb.Empty{}, nil
		}
		if g := s.gift; g != nil && !g.sameScope(p.TransportScope) {
			g.unknown = true
			s.pendingCancel = false
			s.state.WaterGiftArmed = false
			s.state.Phase, s.state.Reason = "GIFT_UNCONFIRMED", "original_trade_window_unconfirmed"
			s.state.Revision++
			return &emptypb.Empty{}, nil
		}
	}
	switch p.Opcode {
	case uint32(opcode.SMSGTradeStatus):
		code, guid, err := parseStatus(p.Payload)
		if err != nil {
			if s.gift != nil {
				s.pendingCancel = true
				s.state.Revision++
			} else if active(s.state.Phase) {
				s.state.Phase, s.state.Reason = "WINDOW_UNCONFIRMED", "trade_status_malformed"
				s.state.Revision++
			}
			s.state.MalformedPackets++
			break
		}
		s.state.LastServerStatus = code
		s.state.Revision++
		if s.gift != nil {
			s.giftStatusLocked(s.gift, code, guid)
			break
		}
		if s.staleCancel {
			if code == 3 && s.state.Phase == "REQUESTED" && !s.openObserved {
				// Either the superseded trade's cancel answer or a decline of
				// this request: recorded, not applied. The request's own
				// deadline still ends it if nothing else answers.
				s.staleCancel = false
				s.state.AmbiguousTradeStatuses++
				break
			}
			if code == 1 || code == 2 {
				s.staleCancel = false
			}
		}
		if s.state.Phase == "WINDOW_UNCONFIRMED" {
			break
		}
		if (s.accepting || s.unresolvedAcceptLocked()) && code != 8 && code != 3 {
			s.state.Phase, s.state.Reason = "WINDOW_UNCONFIRMED", "trade_window_changed_during_accept"
			break
		}
		// A later status remains observable. Only a fresh invitation or open
		// window identifies work distinct from an uncertain cancellation.
		if !s.pendingCancel && s.cancelUnconfirmedLocked() && code != 1 && code != 2 {
			break
		}
		// A current invitation, open or participating window supersedes a prior cleanup.
		if code == 1 || code == 2 || code == 4 || code == 7 {
			s.cancelWritten = false
		}
		switch code {
		case 1:
			if active(s.state.Phase) {
				s.pendingBegin, s.pendingCancel, s.opening = false, false, false
				s.state.Phase, s.state.Reason = "WINDOW_UNCONFIRMED", "unexpected_trade_invitation"
				break
			}
			if !s.validPeer(guid) || !p.GetTransportScope().GetVisitBound() || p.TransportScope.SelfGuid != s.selfGUID {
				s.pendingCancel = true
				s.state.Reason = "current_trade_invitation_required"
				break
			}
			s.resetLocked("INVITED")
			s.state.PartnerGuid = guid
			s.windowScope = proto.Clone(p.TransportScope).(*modv1.TransportScope)
			if s.junkPending != nil {
				s.pendingCancel = true
				s.state.Reason = "inventory_mutation_awaits_confirmation"
			} else {
				s.pendingBegin = true
			}
			s.deadline = s.now().Add(20 * time.Second)
		case 2:
			if !s.validPeer(s.state.PartnerGuid) || !sameTradeVisit(s.windowScope, p.TransportScope) {
				break
			}
			if !active(s.state.Phase) {
				// An anonymous reopened window may still need cleanup. It
				// cannot authorize an offer or acceptance for the old peer.
				s.pendingCancel = true
				break
			}
			if s.opening {
				s.openObserved = true
				break
			}
			if !s.beginWritten {
				s.pendingBegin, s.pendingCancel = false, false
				s.state.Phase, s.state.Reason = "WINDOW_UNCONFIRMED", "original_trade_window_unconfirmed"
				break
			}
			s.state.Phase = "OPEN"
			s.deadline = s.now().Add(5 * time.Minute)
		case 4:
			if s.state.Phase == "OPEN" && s.validPeer(s.state.PartnerGuid) {
				s.state.PartnerAccepted = true
			}
		case 7:
			if s.beginWritten && (s.state.Phase == "OPEN" || s.state.Phase == "ACCEPT_SENT") {
				s.state.Phase = "OPEN"
				s.state.PartnerAccepted = false
				s.state.AcceptTransportWritten = false
				// Reopening alone does not prove the prior service had no effect.
				// Preserve custody until an exact TRY_AGAIN or changed service.
			}
		case 8:
			if s.validPeer(s.state.PartnerGuid) && s.state.Phase == "ACCEPT_SENT" {
				if s.accepting {
					s.completeObserved = true
				} else if s.state.AcceptTransportWritten || s.state.Reason == "accept_trade_write_unconfirmed" {
					s.completePeerTradeLocked()
				}
			} else {
				s.state.Reason = "unexpected_completion_status"
			}
		case 3:
			if s.cancelWritten && !s.pendingCancel && (s.state.Phase == "CANCEL_SENT" ||
				s.state.Phase == "CLOSED" && s.state.Reason == cancelIndicatedAndWritten) {
				s.state.Phase, s.state.Reason = "CLOSED", cancelIndicatedAndWritten
				break
			}
			fallthrough
		default:
			if (s.state.Phase == "IDLE" || s.state.Phase == "COMPLETE") && !s.pendingCancel && !s.pendingBegin {
				// No window is known here: a late close (such as the realm's
				// answer to a gift cancel already settled) closes nothing and
				// must not leave a CLOSED that holds the next gift.
				break
			}
			// Several server rejection paths only tell the normal client to
			// close its window; they leave TradeData allocated until the client
			// cancels. Send that cleanup once so another trade can start.
			if active(s.state.Phase) {
				s.pendingCancel = true
			}
			s.state.Phase = "CLOSED"
			s.state.PartnerAccepted = false
			s.state.Reason = "server_closed_or_rejected_trade"
			s.pendingBegin = false
		}
	case uint32(opcode.SMSGTradeStatusExtended):
		if s.gift == nil && (s.accepting || s.unresolvedAcceptLocked()) {
			s.state.Phase, s.state.Reason = "WINDOW_UNCONFIRMED", "trade_terms_changed_during_accept"
			s.state.Revision++
			break
		}
		view, err := parseWindowTerms(p.Payload, s.gift != nil)
		if err != nil {
			if s.gift != nil {
				s.pendingCancel = true
				s.state.Revision++
			} else if active(s.state.Phase) {
				s.state.Phase, s.state.Reason = "WINDOW_UNCONFIRMED", "trade_terms_malformed"
				s.state.Revision++
			}
			s.state.MalformedPackets++
			break
		}
		if s.gift != nil {
			s.state.Revision++
			s.giftTermsLocked(s.gift, view)
			break
		}
		if s.state.Phase != "OPEN" && s.state.Phase != "ACCEPT_SENT" || !s.validPeer(s.state.PartnerGuid) {
			break
		}
		s.state.Revision++
		s.state.PartnerAccepted = false
		s.state.AcceptTransportWritten = false
		s.state.Phase = "OPEN"
		if view.partner {
			s.state.PartnerCopper = view.copper
			s.state.PartnerItems = view.items
			s.partnerSpell = view.spell
			if s.serviceItem != view.serviceItem {
				s.serviceItem = view.serviceItem
				s.pickLock = tradePickLock{}
			}
		} else {
			// Some server paths echo our side too. If present, that view must
			// agree with the explicit requests before automatic consent.
			knownPickLock := view.spell == pickLockSpell && s.pickLock.item.entry != 0 && s.pickLock.item == s.serviceItem
			matches := view.copper == s.state.OwnRequestedCopper && (view.spell == 0 || knownPickLock) && len(view.items) == len(s.state.OwnRequestedItems)
			for _, item := range view.items {
				found := false
				for _, requested := range s.state.OwnRequestedItems {
					if item.Slot == requested.Slot && item.Entry == requested.Entry && item.Count == requested.Count {
						found = true
					}
				}
				matches = matches && found
			}
			if !matches {
				s.state.Reason = "unexpected_own_trade_offer"
				s.pendingCancel = true
			} else if knownPickLock {
				s.pickLock.queued = true
				s.pickLock.until = time.Time{}
				s.state.Reason = "trade_pick_lock_staged_waiting_for_joel"
			} else if s.pickLock.queued {
				if !s.pickLock.accepted && !s.pickLock.castGo {
					// A confirmed queue was canceled before any acceptance or
					// effect; a new preparation may stage the new own terms.
					s.pickLock = tradePickLock{}
				} else {
					// Queue removal after ACCEPT/GO cannot erase uncertainty
					// or effect proof and silently authorize another CAST.
					s.pickLock.queued = false
				}
			}
		}
	case opcode.SMSGCastFailed, opcode.SMSGSpellGo:
		s.tradePickLockPacketLocked(p.Opcode, p.Payload)
	case uint32(opcode.SMSGItemQuerySingleResponse):
		s.observeItemLookupLocked(p.Payload)
		entry, name, err := parseItemName(p.Payload)
		if err != nil {
			s.state.MalformedPackets++
			break
		}
		if s.queried[entry] && len(s.names) < 128 {
			s.names[entry] = name
			if metadata, metadataErr := parseItemMetadata(p.Payload); metadataErr == nil && metadata.known {
				s.metadata[entry] = metadata
			}
			for _, item := range s.state.Backpack {
				if item.Entry == entry {
					item.Name = name
				}
			}
		}
	}
	return &emptypb.Empty{}, nil
}
func (s *Service) BeforeLogout(ctx context.Context, _ *emptypb.Empty) (*emptypb.Empty, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.mu.Lock()
	g := s.gift
	s.mu.Unlock()
	if g != nil {
		s.cancelGift(ctx, g)
	} else if active(s.snapshot().Phase) {
		_ = s.cancelTrade(ctx, false)
	} else {
		s.release(ctx)
	}
	return &emptypb.Empty{}, nil
}
