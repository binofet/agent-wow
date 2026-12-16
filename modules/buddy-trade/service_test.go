package buddytrade

import (
	"context"
	"encoding/binary"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	tradev1 "github.com/agent-wow/agent-wow/modules/buddy-trade/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/structpb"
)

const ownerGUID uint64 = 3 // The observed owner in these fixtures.

type fakeSession struct {
	mu               sync.Mutex
	world            *worldv1.SnapshotResponse
	actions          *actionsv1.State
	encounter        *actionsv1.EncounterObservationResponse
	toolkit          *actionsv1.SpellToolkitState
	packets          []*modv1.SendPacketRequest
	fail             uint32
	leases, releases int
	leaseChange      func()
	toolkitChange    func()
	beforeCancel     func()
	beforeSend       func(*modv1.SendPacketRequest) error
}

func fixture() (*Service, *fakeSession) {
	f := &fakeSession{world: &worldv1.SnapshotResponse{
		Self:          &worldv1.PlayerState{Guid: 1, Present: true, AliveKnown: true, Alive: true, UnitFlagsKnown: true, MovementFlagsKnown: true, MapKnown: true, PositionKnown: true, PositionRevision: 1},
		Owner:         &worldv1.PlayerState{Guid: 3, Present: true, AliveKnown: true, Alive: true, MapKnown: true, PositionKnown: true, PositionRevision: 1, UnitFlagsKnown: true, MovementFlagsKnown: true, X: 1},
		BackpackKnown: true, BackpackRevision: 4, ObservedPackets: 1, VisitRevision: 1, SelfCopperKnown: true, SelfCopper: 50000, SelfMotionAuthority: &worldv1.OwnMotionAuthority{SelfGuid: 1, VisitRevision: 1, TransportScope: &modv1.TransportScope{SelfGuid: 1, ConnectionId: "fixture-wire", VisitBound: true, VisitRevision: 1, MotionRevision: 1}},
	}, actions: &actionsv1.State{Position: &actionsv1.ClientPosition{Known: true, MapKnown: true}}}
	for i := range 16 {
		f.world.Backpack = append(f.world.Backpack, &worldv1.BackpackSlot{Slot: uint32(i)})
	}
	f.world.Backpack[2] = &worldv1.BackpackSlot{Slot: 2, ItemGuid: 0x4000000000000007, Entry: 159, StackCount: 5, MetadataKnown: true}
	return NewService(f, "session-A", 1), f
}
func (f *fakeSession) SendPacket(_ context.Context, r *modv1.SendPacketRequest, _ ...grpc.CallOption) (*emptypb.Empty, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.beforeSend != nil {
		if err := f.beforeSend(r); err != nil {
			return nil, err
		}
	}
	f.packets = append(f.packets, proto.Clone(r).(*modv1.SendPacketRequest))
	if r.Opcode == opcode.CMSGCancelTrade && f.beforeCancel != nil {
		f.beforeCancel()
	}
	if r.Opcode == f.fail {
		return nil, errors.New("ambiguous write")
	}
	return &emptypb.Empty{}, nil
}
func (f *fakeSession) InvokeModule(_ context.Context, r *modv1.InvokeModuleRequest, _ ...grpc.CallOption) (*modv1.InvokeModuleResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var result proto.Message
	switch r.Module + "." + r.Method {
	case "session.trade_consent":
		// Existing tests exercise native mechanics with explicit policy consent.
		kind := "accept"
		input := &structpb.Struct{}
		if r.GetRequest().UnmarshalTo(input) == nil {
			if body, ok := input.AsMap()["input"].(map[string]any); ok {
				if body["kind"] == "prepare_trade_service" {
					kind = "prepare"
				} else if body["kind"] == "outgoing_trade" {
					kind, _ = body["request"].(map[string]any)["kind"].(string)
				} else if trade, ok := body["trade"].(map[string]any); ok && trade["phase"] == "INVITED" {
					kind = "begin"
				}
			}
		}
		result, _ = structpb.NewStruct(map[string]any{"available": true, "revision": strings.Repeat("ab", 32),
			"decision": map[string]any{"kind": kind, "reason": "fixture_" + kind}})
	case "buddy-world.snapshot":
		result = f.world
	case "buddy-actions.encounter_observation":
		result = f.encounter
	case "buddy-actions.status":
		result = f.actions
	case "buddy-actions.spell_toolkit":
		if f.toolkitChange != nil {
			f.toolkitChange()
		}
		if f.toolkit == nil {
			return nil, errors.New("spell toolkit unavailable")
		}
		result = f.toolkit
	case "buddy-actions.acquire_interaction":
		f.leases++
		if f.leaseChange != nil {
			f.leaseChange()
		}
		leaseState := proto.Clone(f.actions).(*actionsv1.State)
		if leaseState.InteractionOwner == "" {
			leaseState.InteractionOwner = "trade"
		}
		if leaseState.InteractionLeaseRemainingMs == 0 {
			leaseState.InteractionLeaseRemainingMs = 30000
		}
		result = &actionsv1.InteractionLease{Token: "lease-token", State: leaseState}
	case "buddy-actions.release_interaction":
		f.releases++
		result = f.actions
	default:
		return nil, errors.New("unexpected dependency call")
	}
	value, err := anypb.New(result)
	return &modv1.InvokeModuleResponse{Result: value}, err
}
func (f *fakeSession) count(op uint32) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, p := range f.packets {
		if p.Opcode == op {
			n++
		}
	}
	return n
}
func packet(s *Service, op uint32, data []byte) {
	_, _ = s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: op, Payload: data, TransportScope: &modv1.TransportScope{SelfGuid: s.selfGUID, ConnectionId: "fixture-wire", VisitBound: true, VisitRevision: 1, MotionRevision: 1}})
}
func statusPacket(s *Service, code uint32) {
	data := u32(code)
	if code == 2 {
		data = append(data, u32(0)...)
	}
	packet(s, opcode.SMSGTradeStatus, data)
}
func openIncoming(s *Service) {
	packet(s, opcode.SMSGTradeStatus, append(u32(1), u64(3)...))
	s.Tick(context.Background())
	statusPacket(s, 2)
}
func extended(partner bool, entry, count, slot, spell uint32) []byte {
	data := make([]byte, 532)
	if partner {
		data[0] = 1
	}
	binary.LittleEndian.PutUint32(data[5:], 7)
	binary.LittleEndian.PutUint32(data[9:], 7)
	binary.LittleEndian.PutUint32(data[17:], spell)
	for i := range 7 {
		at := 21 + i*73
		data[at] = byte(i)
		if uint32(i) == slot {
			binary.LittleEndian.PutUint32(data[at+1:], entry)
			binary.LittleEndian.PutUint32(data[at+9:], count)
		}
	}
	return data
}
func TestReceiveGiftWaitsForJoelAndServerCompletion(t *testing.T) {
	s, f := fixture()
	openIncoming(s)
	if f.count(opcode.CMSGBeginTrade) != 1 || s.snapshot().Phase != "OPEN" {
		t.Fatal(s.snapshot())
	}
	packet(s, opcode.SMSGTradeStatusExtended, extended(true, 117, 2, 0, 0))
	s.Tick(context.Background())
	if f.count(opcode.CMSGAcceptTrade) != 0 {
		t.Fatal("accepted without Joel")
	}
	statusPacket(s, 4)
	s.Tick(context.Background())
	if f.count(opcode.CMSGAcceptTrade) != 1 || s.snapshot().CompletedTrades != 0 {
		t.Fatal(s.snapshot())
	}
	s.Tick(context.Background())
	if f.count(opcode.CMSGAcceptTrade) != 1 {
		t.Fatal("repeated ambiguous consent")
	}
	statusPacket(s, 8)
	s.Tick(context.Background())
	if s.snapshot().CompletedTrades != 1 || s.snapshot().Phase != "COMPLETE" || f.releases != 1 {
		t.Fatal(s.snapshot(), f.releases)
	}
}
func TestUnknownPartnerIsCanceledWithoutOpening(t *testing.T) {
	s, f := fixture()
	packet(s, opcode.SMSGTradeStatus, append(u32(1), u64(2)...))
	s.Tick(context.Background())
	if f.count(opcode.CMSGBeginTrade) != 0 || f.count(opcode.CMSGCancelTrade) != 1 {
		t.Fatal(f.packets)
	}
}

func TestServerWindowErrorsCancelAllocatedTradeOnce(t *testing.T) {
	for _, code := range []uint32{3, 10, 12, 23} {
		t.Run(string(rune('A'+code)), func(t *testing.T) {
			s, f := fixture()
			openIncoming(s)
			data := u32(code)
			if code == 12 {
				data = append(data, make([]byte, 9)...)
			}
			if code == 23 {
				data = append(data, 0)
			}
			packet(s, opcode.SMSGTradeStatus, data)
			s.Tick(context.Background())
			s.Tick(context.Background())
			if f.count(opcode.CMSGCancelTrade) != 1 || f.releases != 1 {
				t.Fatal("server trade allocation was not canceled exactly once", s.snapshot())
			}
		})
	}
}
func TestWholeStackOfferBindsSessionInventoryAndSlot(t *testing.T) {
	s, f := fixture()
	openIncoming(s)
	current := s.snapshot()
	request := &tradev1.ItemRequest{SessionId: current.SessionId, Revision: current.Revision, BackpackRevision: 4, BackpackSlot: 2, ExpectedItemGuid: f.world.Backpack[2].ItemGuid, TradeSlot: 0}
	stale := proto.Clone(request).(*tradev1.ItemRequest)
	stale.BackpackRevision = 3
	if _, err := s.OfferItem(context.Background(), stale); err == nil {
		t.Fatal("accepted stale inventory")
	}
	stale = proto.Clone(request).(*tradev1.ItemRequest)
	stale.ExpectedItemGuid++
	if _, err := s.OfferItem(context.Background(), stale); err == nil {
		t.Fatal("accepted wrong GUID")
	}
	offered, err := s.OfferItem(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if len(offered.OwnRequestedItems) != 1 || offered.OwnRequestedItems[0].Count != 5 {
		t.Fatal(offered)
	}
	found := false
	for _, p := range f.packets {
		if p.Opcode == opcode.CMSGSetTradeItem {
			found = true
			if string(p.Payload) != string([]byte{0, 255, 25}) {
				t.Fatal(p)
			}
		}
	}
	if !found {
		t.Fatal("no offer")
	}
	if _, err := s.OfferItem(context.Background(), request); err == nil {
		t.Fatal("reused revision")
	}
	statusPacket(s, 4)
	f.world.Backpack[2].StackCount = 4
	s.Tick(context.Background())
	if f.count(opcode.CMSGAcceptTrade) != 0 {
		t.Fatal("accepted changed stack")
	}
	s.Tick(context.Background())
	if f.count(opcode.CMSGCancelTrade) != 1 {
		t.Fatal("changed trade not canceled")
	}
}
func TestPartnerChangesTermsInvalidatePriorConsent(t *testing.T) {
	s, f := fixture()
	openIncoming(s)
	statusPacket(s, 4)
	packet(s, opcode.SMSGTradeStatusExtended, extended(true, 117, 1, 0, 0))
	s.Tick(context.Background())
	if f.count(opcode.CMSGAcceptTrade) != 0 {
		t.Fatal("accepted changed terms")
	}
	statusPacket(s, 4)
	s.Tick(context.Background())
	if f.count(opcode.CMSGAcceptTrade) != 1 {
		t.Fatal("new consent not accepted")
	}
}
func TestEnchantSlotNeverAutoAccepted(t *testing.T) {
	s, f := fixture()
	openIncoming(s)
	packet(s, opcode.SMSGTradeStatusExtended, extended(true, 117, 1, 6, 0))
	statusPacket(s, 4)
	s.Tick(context.Background())
	if f.count(opcode.CMSGAcceptTrade) != 0 {
		t.Fatal("accepted nontraded slot")
	}
}
func TestUncertainAcceptNotRetried(t *testing.T) {
	s, f := fixture()
	openIncoming(s)
	f.fail = opcode.CMSGAcceptTrade
	statusPacket(s, 4)
	s.Tick(context.Background())
	s.Tick(context.Background())
	s.Tick(context.Background())
	if f.count(opcode.CMSGAcceptTrade) != 1 || s.snapshot().CompletedTrades != 0 {
		t.Fatal(s.snapshot())
	}
}
func TestTradeTimeoutReleasesPause(t *testing.T) {
	s, f := fixture()
	openIncoming(s)
	future := time.Now().Add(6 * time.Minute)
	s.now = func() time.Time { return future }
	s.Tick(context.Background())
	if f.count(opcode.CMSGCancelTrade) != 1 || f.releases != 1 {
		t.Fatal(s.snapshot())
	}
}

func TestTradeYieldsToCombatAndUnknownOwnOffers(t *testing.T) {
	s, f := fixture()
	openIncoming(s)
	f.world.Owner.UnitFlags = 0x80000
	s.Tick(context.Background())
	if f.count(opcode.CMSGCancelTrade) != 1 || f.releases != 1 {
		t.Fatal("trade did not yield to combat", s.snapshot())
	}
	s, f = fixture()
	openIncoming(s)
	packet(s, opcode.SMSGTradeStatusExtended, extended(false, 159, 5, 0, 0))
	statusPacket(s, 4)
	s.Tick(context.Background())
	if f.count(opcode.CMSGAcceptTrade) != 0 || f.count(opcode.CMSGCancelTrade) != 1 {
		t.Fatal("accepted an unrequested own offer", s.snapshot())
	}
}
func TestGoldAndOutgoingTradeAreExplicitAndRevisionBound(t *testing.T) {
	s, f := fixture()
	if _, err := s.Open(context.Background(), &tradev1.BoundRequest{SessionId: "stale"}); err == nil {
		t.Fatal("wrong session")
	}
	st, err := s.Open(context.Background(), &tradev1.BoundRequest{SessionId: "session-A"})
	if err != nil {
		t.Fatal(err)
	}
	if st.Phase != "REQUESTED" || f.count(opcode.CMSGInitiateTrade) != 1 {
		t.Fatal(st)
	}
	statusPacket(s, 2)
	st = s.snapshot()
	st, err = s.OfferGold(context.Background(), &tradev1.GoldRequest{SessionId: st.SessionId, Revision: st.Revision, Copper: 12345})
	if err != nil || st.OwnRequestedCopper != 12345 {
		t.Fatal(st, err)
	}
	if f.count(opcode.CMSGSetTradeGold) != 1 {
		t.Fatal("gold not offered")
	}
}
func TestConcurrentPacketStatusAndTick(t *testing.T) {
	s, _ := fixture()
	openIncoming(s)
	var wg sync.WaitGroup
	for i := range 3 {
		wg.Go(func() {
			for range 100 {
				switch i {
				case 0:
					packet(s, opcode.SMSGTradeStatusExtended, extended(true, 117, 1, 0, 0))
				case 1:
					s.Tick(context.Background())
				case 2:
					_, _ = s.GetState(context.Background(), &emptypb.Empty{})
				}
			}
		})
	}
	wg.Wait()
}

func TestStrictProtocolAndItemName(t *testing.T) {
	data := extended(true, 159, 5, 0, 0)
	view, err := parseExtended(data)
	if err != nil || !view.partner || len(view.items) != 1 || view.items[0].Count != 5 {
		t.Fatal(view.items, err)
	}
	for i := range len(data) {
		if _, err := parseExtended(data[:i]); err == nil {
			t.Fatalf("accepted truncation %d", i)
		}
	}
	data[21+73] = 0
	if _, err := parseExtended(data); err == nil {
		t.Fatal("duplicate slot")
	}
	name := append(make([]byte, 16), []byte("Refreshing Spring Water\x00\x00\x00\x00")...)
	name = append(name, make([]byte, 100)...)
	binary.LittleEndian.PutUint32(name, 159)
	entry, value, err := parseItemName(name)
	if err != nil || entry != 159 || value != "Refreshing Spring Water" {
		t.Fatal(entry, value, err)
	}
	name[17] = '|'
	if _, _, err := parseItemName(name); err == nil {
		t.Fatal("markup name")
	}
}
func FuzzTradePackets(f *testing.F) {
	f.Add(extended(true, 159, 5, 0, 0))
	f.Add(u32(4))
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _, _ = parseStatus(data)
		_, _ = parseExtended(data)
		_, _, _ = parseItemName(data)
	})
}

func TestServerCanceledTradeRetainsReceiptAfterCleanup(t *testing.T) {
	s, f := fixture()
	openIncoming(s)
	packet(s, opcode.SMSGTradeStatusExtended, extended(true, 3772, 8, 0, 0))
	statusPacket(s, 4)
	s.Tick(context.Background())
	if st := s.snapshot(); st.Phase != "ACCEPT_SENT" || !st.AcceptTransportWritten {
		t.Fatal(st)
	}
	statusPacket(s, 3)
	f.beforeCancel = func() {
		if st := s.snapshot(); st.Phase != "CANCEL_SENT" || st.Reason != "server_cancel_indicated_cleanup_pending" {
			t.Fatal("unwritten cleanup looked settled", st)
		}
	}
	s.Tick(context.Background())
	if st := s.snapshot(); st.Phase != "CLOSED" || st.LastServerStatus != 3 || st.Reason != "server_cancel_indicated_cleanup_written" || st.CompletedTrades != 0 || st.PartnerGuid != 3 || !st.AcceptTransportWritten || st.PartnerAccepted || len(st.PartnerItems) != 1 || st.PartnerItems[0].Entry != 3772 {
		t.Fatal(st)
	}
	// The realm may return another 3 after the normal cleanup.
	statusPacket(s, 3)
	s.Tick(context.Background())
	if st := s.snapshot(); st.Phase != "CLOSED" || st.Reason != "server_cancel_indicated_cleanup_written" || f.count(opcode.CMSGCancelTrade) != 1 || f.releases != 1 {
		t.Fatal(st, f.packets, f.releases)
	}
	// A new OPEN_WINDOW requires its own cleanup even if another code 3 follows.
	statusPacket(s, 2)
	statusPacket(s, 3)
	if st := s.snapshot(); st.Reason == cancelIndicatedAndWritten {
		t.Fatal("new window retained the previous cleanup", st)
	}
	s.Tick(context.Background())
	if st := s.snapshot(); st.Reason != cancelIndicatedAndWritten || f.count(opcode.CMSGCancelTrade) != 2 || s.pendingCancel {
		t.Fatal(st, f.packets)
	}
}

func TestServerCanceledTradeWithUncertainCleanupStaysUnconfirmed(t *testing.T) {
	s, f := fixture()
	openIncoming(s)
	statusPacket(s, 3)
	f.fail = opcode.CMSGCancelTrade
	s.Tick(context.Background())
	s.Tick(context.Background())
	statusPacket(s, 3)
	packet(s, opcode.SMSGTradeStatus, append(u32(12), make([]byte, 9)...))
	st := s.snapshot()
	if st.LastServerStatus != 12 || st.Phase != "CANCEL_SENT" || st.Reason != "transport_unconfirmed_no_retry" || f.count(opcode.CMSGCancelTrade) != 1 {
		t.Fatal("Go replayed the uncertain cleanup on its own", st, f.packets)
	}
	// A new invitation may still start its own trade.
	packet(s, opcode.SMSGTradeStatus, append(u32(1), u64(ownerGUID)...))
	s.Tick(context.Background())
	if st := s.snapshot(); st.Phase != "INVITED" || f.count(opcode.CMSGBeginTrade) != 2 || f.count(opcode.CMSGCancelTrade) != 1 {
		t.Fatal("a new realm invitation could not begin", st, f.packets)
	}
}

func TestNewRealmInvitationSupersedesQueuedCleanup(t *testing.T) {
	s, f := fixture()
	openIncoming(s)
	statusPacket(s, 3)
	old := s.snapshot()
	if _, err := s.Open(context.Background(), &tradev1.BoundRequest{SessionId: old.SessionId, Revision: old.Revision}); err == nil || f.count(opcode.CMSGInitiateTrade) != 0 {
		t.Fatal("outbound request overtook the queued realm cleanup", err)
	}
	packet(s, opcode.SMSGTradeStatus, append(u32(1), u64(ownerGUID)...))
	s.Tick(context.Background())
	if st := s.snapshot(); st.Phase != "INVITED" || f.count(opcode.CMSGBeginTrade) != 2 || f.count(opcode.CMSGCancelTrade) != 0 {
		t.Fatal("old cleanup canceled the current realm invitation", st, f.packets)
	}
}

// An uncertain cancel write keeps its own record; a Lua cancel press is a new
// distinct write, and a Lua open press is admitted after cancelling whatever
// trade the realm may still hold (it ignores INITIATE while one exists).
func TestUncertainCancelAdmitsNewCancelAndOpenPresses(t *testing.T) {
	uncertain := func(t *testing.T) (*Service, *fakeSession) {
		s, f := fixture()
		openIncoming(s)
		statusPacket(s, 3)
		f.fail = opcode.CMSGCancelTrade
		s.Tick(context.Background())
		f.fail = 0
		if st := s.snapshot(); st.Phase != "CANCEL_SENT" || st.Reason != "transport_unconfirmed_no_retry" || f.count(opcode.CMSGCancelTrade) != 1 {
			t.Fatal("fixture must hold an uncertain cancel", st)
		}
		return s, f
	}
	t.Run("cancel", func(t *testing.T) {
		s, f := uncertain(t)
		st := s.snapshot()
		if _, err := s.Cancel(context.Background(), &tradev1.BoundRequest{SessionId: st.SessionId, Revision: st.Revision}); err != nil {
			t.Fatal(err)
		}
		st = s.snapshot()
		if f.count(opcode.CMSGCancelTrade) != 2 || st.Phase != "CANCEL_SENT" || st.Reason != "cancel_pressed_after_uncertain_trade" ||
			st.UncertainTradesSuperseded != 1 || st.LastSupersededTrade != "CANCEL_SENT:transport_unconfirmed_no_retry" {
			t.Fatal("a new cancel press was not written as its own press", st, f.packets)
		}
		statusPacket(s, 3)
		if st = s.snapshot(); st.Phase != "CLOSED" || st.Reason != cancelIndicatedAndWritten {
			t.Fatal("the new cancel's answer did not settle it", st)
		}
	})
	t.Run("open", func(t *testing.T) {
		s, f := uncertain(t)
		st, err := s.Open(context.Background(), &tradev1.BoundRequest{SessionId: "session-A", Revision: s.snapshot().Revision})
		if err != nil || st.Phase != "REQUESTED" || f.count(opcode.CMSGCancelTrade) != 2 || f.count(opcode.CMSGInitiateTrade) != 1 ||
			f.packets[len(f.packets)-1].Opcode != opcode.CMSGInitiateTrade || st.UncertainTradesSuperseded != 1 || st.PreOpenCancel != "written" {
			t.Fatal("an open press was refused or not preceded by its own reported cancel", err, st, f.packets)
		}
		// A 3 before this request's window opens may answer either trade.
		statusPacket(s, 3)
		if st = s.snapshot(); st.Phase != "REQUESTED" || st.AmbiguousTradeStatuses != 1 {
			t.Fatal("an ambiguous cancel status was applied to the new request", st)
		}
		statusPacket(s, 2)
		if st = s.snapshot(); st.Phase != "OPEN" {
			t.Fatal("the new request's own window", st)
		}
	})
}

// WINDOW_UNCONFIRMED ignored every later status and made Cancel a no-op, so the
// body could never trade again in that session.
func TestUnconfirmedWindowAdmitsANewCancelPress(t *testing.T) {
	s, f := fixture()
	openIncoming(s)
	statusPacket(s, 4)
	f.fail = opcode.CMSGAcceptTrade
	s.Tick(context.Background())
	packet(s, opcode.SMSGTradeStatusExtended, extended(true, 159, 5, 0, 0))
	f.fail = 0
	st := s.snapshot()
	if st.Phase != "WINDOW_UNCONFIRMED" {
		t.Fatal("fixture must hold an unconfirmed window", st)
	}
	cancels := f.count(opcode.CMSGCancelTrade)
	if _, err := s.Cancel(context.Background(), &tradev1.BoundRequest{SessionId: st.SessionId, Revision: st.Revision}); err != nil {
		t.Fatal(err)
	}
	st = s.snapshot()
	if f.count(opcode.CMSGCancelTrade) != cancels+1 || st.Phase != "CANCEL_SENT" || st.LastSupersededTrade != "WINDOW_UNCONFIRMED:trade_terms_changed_during_accept" || st.CompletedTrades != 0 {
		t.Fatal("Cancel stayed a no-op behind the unconfirmed window", st, f.packets)
	}
	statusPacket(s, 3)
	if st = s.snapshot(); st.Phase != "CLOSED" {
		t.Fatal("the cancel's answer did not settle it", st)
	}
	if _, err := s.Open(context.Background(), &tradev1.BoundRequest{SessionId: st.SessionId, Revision: st.Revision}); err != nil || f.count(opcode.CMSGInitiateTrade) != 1 {
		t.Fatal("a new trade could not start after the cancel", err)
	}
}
