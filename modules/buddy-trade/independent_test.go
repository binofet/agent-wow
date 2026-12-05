package buddytrade

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"testing"

	tradev1 "github.com/agent-wow/agent-wow/modules/buddy-trade/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func TestTradeModesOpenObservedNonpartyPeerAndOfferExactTerms(t *testing.T) {
	for _, independent := range []bool{false, true} {
		t.Run(fmt.Sprint(independent), func(t *testing.T) {
			s, f := fixture()
			peer := proto.Clone(f.world.Owner).(*worldv1.PlayerState)
			peer.Guid = 27
			f.world.Owner = nil
			f.world.NearbyPlayers = []*worldv1.PlayerState{peer}
			if independent {
				s = NewIndependentService(f, "session-A", 1)
			}
			ctx := context.Background()
			request := &tradev1.BoundRequest{SessionId: "session-A"}
			if _, err := s.Open(ctx, request); err == nil || f.count(opcode.CMSGInitiateTrade) != 0 {
				t.Fatal("missing owner resolved to a fabricated player")
			}
			request.PartnerGuid = 27
			if _, err := s.Open(ctx, request); err != nil {
				t.Fatal(err)
			}
			if f.count(opcode.CMSGInitiateTrade) != 1 || binary.LittleEndian.Uint64(f.packets[len(f.packets)-1].Payload) != peer.Guid {
				t.Fatal("explicit peer not used", f.packets)
			}
			statusPacket(s, 2)
			st, err := s.OfferGold(ctx, &tradev1.GoldRequest{SessionId: "session-A", Revision: s.snapshot().Revision, Copper: 9})
			if err != nil || st.OwnRequestedCopper != 9 || f.count(opcode.CMSGSetTradeGold) != 1 {
				t.Fatal(st, err)
			}
			item := f.world.Backpack[2]
			st, err = s.OfferItem(ctx, &tradev1.ItemRequest{SessionId: "session-A", Revision: st.Revision, BackpackRevision: f.world.BackpackRevision, BackpackSlot: 2, ExpectedItemGuid: item.ItemGuid, TradeSlot: 5})
			if err != nil || len(st.GetOwnRequestedItems()) != 1 || f.count(opcode.CMSGSetTradeItem) != 1 || !bytes.Equal(f.packets[len(f.packets)-1].Payload, []byte{5, 255, 25}) {
				t.Fatal(st, err)
			}
			statusPacket(s, 4)
			s.Tick(ctx)
			if f.count(opcode.CMSGAcceptTrade) != 1 || s.snapshot().CompletedTrades != 0 {
				t.Fatal(s.snapshot())
			}
			statusPacket(s, 8)
			if st = s.snapshot(); st.CompletedTrades != 1 || st.PartnerGuid != 27 || st.Phase != "COMPLETE" {
				t.Fatal(st)
			}
		})
	}
}

func TestIndependentTradeInvitationWaitsForLuaAndExactCurrentPeer(t *testing.T) {
	_, f := fixture()
	peer := proto.Clone(f.world.Owner).(*worldv1.PlayerState)
	peer.Guid = 27
	f.world.NearbyPlayers = []*worldv1.PlayerState{peer}
	f.world.Owner = nil
	policy := &tradeConsentSession{fakeSession: f, response: tradeConsentResponse("wait")}
	s := NewIndependentService(policy, "session-A", 1)
	ctx := context.Background()
	packet(s, opcode.SMSGTradeStatus, append(u32(1), u64(27)...))
	s.Tick(ctx)
	if f.count(opcode.CMSGBeginTrade) != 0 || len(policy.inputs) != 1 || f.leases != 0 || s.snapshot().PartnerGuid != 27 {
		t.Fatal(s.snapshot(), policy.inputs)
	}
	policy.response = tradeConsentResponse("begin")
	s.Tick(ctx)
	if f.count(opcode.CMSGBeginTrade) != 1 {
		t.Fatal(s.snapshot())
	}
	statusPacket(s, 2)
	statusPacket(s, 4)
	policy.response = tradeConsentResponse("wait")
	s.Tick(ctx)
	if f.count(opcode.CMSGAcceptTrade) != 0 {
		t.Fatal("declined consent wrote acceptance")
	}
	policy.response = tradeConsentResponse("accept")
	peer.Present = false
	s.Tick(ctx)
	if f.count(opcode.CMSGAcceptTrade) != 0 || s.snapshot().CompletedTrades != 0 {
		t.Fatal("departed peer accepted")
	}
}

func TestOrdinaryTradeRequiresScopedOriginalWindow(t *testing.T) {
	s, f := fixture()
	for _, op := range []uint32{opcode.CMSGInitiateTrade, opcode.CMSGBeginTrade, opcode.CMSGBusyTrade, opcode.CMSGIgnoreTrade, opcode.CMSGAcceptTrade, opcode.CMSGUnacceptTrade, opcode.CMSGSetTradeItem, opcode.CMSGClearTradeItem, opcode.CMSGSetTradeGold, opcode.CMSGCancelTrade} {
		if err := s.send(context.Background(), op, nil); status.Code(err) != codes.FailedPrecondition {
			t.Fatal(op, err)
		}
	}
	if len(f.packets) != 0 {
		t.Fatal(f.packets)
	}
}

func TestOrdinaryTradeAcceptCorrelatesRealmCompletionToItsWrite(t *testing.T) {
	for _, tc := range []struct {
		name     string
		writeErr error
		during   bool
		want     string
	}{
		{"confirmed", nil, true, "COMPLETE"},
		{"entered unknown", errors.New("partial callback"), true, "COMPLETE"},
		{"definite no write", modcb.PacketNotDispatchedError("window advanced"), true, "WINDOW_UNCONFIRMED"},
		{"late confirmed", nil, false, "COMPLETE"},
		{"late entered unknown", errors.New("partial callback"), false, "COMPLETE"},
		{"late no write", modcb.PacketNotDispatchedError("window advanced"), false, "OPEN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := fixture()
			openIncoming(s)
			statusPacket(s, 4)
			calls := 0
			f.beforeSend = func(p *modv1.SendPacketRequest) error {
				if p.Opcode != opcode.CMSGAcceptTrade {
					return nil
				}
				calls++
				if tc.during {
					statusPacket(s, 8)
					if s.snapshot().CompletedTrades != 0 {
						t.Fatal("completed before original write outcome")
					}
				}
				return tc.writeErr
			}
			s.Tick(context.Background())
			if !tc.during {
				statusPacket(s, 8)
			}
			s.Tick(context.Background())
			got := s.snapshot()
			wantCount := uint64(0)
			if tc.want == "COMPLETE" {
				wantCount = 1
			}
			if got.Phase != tc.want || got.CompletedTrades != wantCount || calls != 1 || got.AcceptTransportWritten != (tc.writeErr == nil) {
				t.Fatal(got, calls)
			}
		})
	}
}

func TestOrdinaryTradeUnknownAcceptSurvivesChangedTerms(t *testing.T) {
	s, f := fixture()
	openIncoming(s)
	statusPacket(s, 4)
	f.fail = opcode.CMSGAcceptTrade
	s.Tick(context.Background())
	packet(s, opcode.SMSGTradeStatusExtended, extended(true, 159, 5, 0, 0))
	statusPacket(s, 4)
	statusPacket(s, 8)
	s.Tick(context.Background())
	if got := s.snapshot(); got.Phase != "WINDOW_UNCONFIRMED" || got.CompletedTrades != 0 || f.count(opcode.CMSGAcceptTrade) != 1 {
		t.Fatal(got)
	}
}

func TestIndependentTradeRetainsOwnWalletAndServerConfirmedJunkDisposal(t *testing.T) {
	_, f := junkFixture()
	f.world.Self.Guid = 6
	f.world.Owner = nil
	f.world.SelfCopperKnown, f.world.SelfCopper, f.world.SelfCopperRevision = true, 1234, 1
	s := NewIndependentService(f, "independent", 6)
	st, err := s.GetState(context.Background(), nil)
	if err != nil || !st.CopperKnown || st.Copper != 1234 || !st.BackpackKnown || len(st.Backpack) != 16 {
		t.Fatal("independent wallet or backpack unavailable", st, err)
	}
	packet(s, opcode.SMSGItemQuerySingleResponse, itemQuery(4865, 0, 15, 0))
	packet(s, opcode.SMSGItemQuerySingleResponse, itemQuery(117, 1, 0, 0))
	st, err = s.DestroyJunk(context.Background(), requestJunk(s, f))
	if err != nil || st.JunkStacksDestroyed != 0 || st.LastJunkDisposal.Status != "AWAITING_SERVER_SLOT_UPDATE" {
		t.Fatal("own junk disposal unavailable or transport treated as success", st, err)
	}
	f.world.Backpack[2] = &worldv1.BackpackSlot{Slot: 2}
	f.world.BackpackRevision++
	s.Tick(context.Background())
	st = s.snapshot()
	if st.JunkStacksDestroyed != 1 || st.LastJunkDisposal.Status != "SERVER_SLOT_REMOVAL_CONFIRMED" || f.count(opcode.CMSGDestroyitem) != 1 {
		t.Fatal("independent disposal lost actual inventory confirmation", st)
	}
}
