package buddytrade

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"strconv"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
	tradev1 "github.com/agent-wow/agent-wow/modules/buddy-trade/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

func giftFixture(self, other uint64) (*Service, *fakeSession, *tradev1.WaterGiftRequest) {
	_, f := carriedJunkFixture(1, 33)
	// Keep the synthetic carried layout; the new Trade session starts at revision zero.
	f.packets = nil
	sid := "party-gift-" + strconv.FormatUint(self, 10)
	s := NewService(f, sid, self)
	f.world.Self.Guid = self
	f.world.Self.UnitFlagsKnown, f.world.Self.MovementFlagsKnown = true, true
	f.world.Self.PositionKnown, f.world.Self.PositionRevision = true, 7
	f.world.Owner = nil
	peer := proto.Clone(f.world.Self).(*worldv1.PlayerState)
	peer.Guid, peer.X = other, 4
	f.world.NearbyPlayers = []*worldv1.PlayerState{peer}
	f.world.VisitRevision, f.world.ObservedPackets = 3, 65
	physical := &modv1.TransportScope{ConnectionId: sid + "-wire", SelfGuid: self, VisitBound: true, VisitRevision: 15, MotionRevision: 24}
	f.world.SelfMotionAuthority = &worldv1.OwnMotionAuthority{SelfGuid: self, VisitRevision: 3, TransportScope: physical}
	f.encounter = &actionsv1.EncounterObservationResponse{SessionId: sid, SelfGuid: self, VisitId: 3, MapId: proto.Uint32(0), WorldObservationRevision: 65, Navigation: &actionsv1.NavigationObservation{}, Players: map[string]*actionsv1.EncounterPlayer{},
		Party: &actionsv1.EncounterParty{Group: &partyv1.Group{Known: true, InGroup: true, GroupGuid: 900, LeaderGuid: other,
			Members: []*partyv1.Member{{Guid: self, Online: true, Self: true}, {Guid: other, Online: true}}}}}
	for _, v := range []*worldv1.PlayerState{f.world.Self, peer} {
		f.encounter.Players[strconv.FormatUint(v.Guid, 10)] = &actionsv1.EncounterPlayer{Guid: v.Guid, Present: true, AliveKnown: true, Alive: proto.Bool(true), MapKnown: true, MapId: proto.Uint32(0), CombatKnown: true, MovementKnown: true, PositionKnown: true, PositionRevision: 7, PositionAgeKnown: true, X: v.X}
	}
	item := f.world.InventoryBags[1].Slots[33]
	return s, f, &tradev1.WaterGiftRequest{SessionId: sid, PartnerGuid: other, ItemEntry: item.Entry, ItemCount: item.StackCount, ExpectedItemGuid: item.ItemGuid, InventoryRevision: f.world.InventoryRevision, SourceBag: 1, SourceSlot: 33, Revision: s.snapshot().Revision}
}

func TestPartyGiftRequiresCurrentPartySourceAndFreeCustody(t *testing.T) {
	for _, change := range []string{"backpack", "unrelated unknown metadata", "wrong peer", "self", "wrong session", "stale trade", "nonparty", "offline", "replaced visit", "wrong map", "unknown movement", "combat", "peer moving", "inferred peer", "out of reach", "unknown coordinates", "stale inventory", "wrong whole count", "wrong bag", "wrong slot", "mixed sources", "busy", "independent"} {
		t.Run(change, func(t *testing.T) {
			s, f, r := giftFixture(41, 72)
			switch change {
			case "backpack":
				item := f.world.Backpack[2]
				r.BackpackRevision = f.world.BackpackRevision
				r.BackpackSlot = 2
				r.InventoryRevision = 0
				r.SourceBag = 0
				r.SourceSlot = 0
				r.ExpectedItemGuid, r.ItemEntry, r.ItemCount = item.ItemGuid, item.Entry, item.StackCount
			case "unrelated unknown metadata":
				item := f.world.InventoryBags[1].Slots[0]
				item.MetadataKnown = false
				item.Entry = 0
				item.StackCount = 0
			case "wrong peer":
				r.PartnerGuid = 115
			case "self":
				r.PartnerGuid = s.selfGUID
			case "wrong session":
				r.SessionId = "different"
			case "stale trade":
				r.Revision++
			case "nonparty":
				f.encounter.Party.Group.Members = f.encounter.Party.Group.Members[:1]
			case "offline":
				f.encounter.Party.Group.Members[1].Online = false
			case "replaced visit":
				f.world.VisitRevision++
			case "wrong map":
				f.encounter.MapId = proto.Uint32(1)
			case "unknown movement":
				f.encounter.Players["41"].MovementKnown = false
			case "combat":
				f.world.Self.UnitFlags |= 0x80000
			case "peer moving":
				f.encounter.Players["72"].Moving = true
			case "inferred peer":
				f.encounter.Players["72"].PositionInferred = true
			case "out of reach":
				f.encounter.Players["72"].X = 11
			case "unknown coordinates":
				f.encounter.Players["72"].X = float32(math.NaN())
			case "stale inventory":
				r.InventoryRevision++
			case "wrong whole count":
				r.ItemCount++
			case "wrong bag":
				r.SourceBag = 3
			case "wrong slot":
				r.SourceSlot = 34
			case "mixed sources":
				r.BackpackRevision = f.world.BackpackRevision
			case "busy":
				s.junkPending = &tradev1.JunkDisposal{ItemGuid: r.ExpectedItemGuid}
			case "independent":
				s = NewIndependentService(f, r.SessionId, s.selfGUID)
			}
			result, err := s.WaterGift(context.Background(), r)
			if change == "backpack" || change == "unrelated unknown metadata" || change == "independent" {
				if err != nil || result.GetPhase() != "REQUESTED" || f.count(opcode.CMSGInitiateTrade) != 1 {
					t.Fatal(result, err)
				}
				if change == "backpack" {
					giftPacket(s, f, opcode.SMSGTradeStatus, append(u32(2), u32(0)...))
					s.Tick(context.Background())
					last := f.packets[len(f.packets)-1]
					if last.Opcode != opcode.CMSGSetTradeItem || !bytes.Equal(last.Payload, []byte{0, 255, 25}) {
						t.Fatal(last)
					}
				}
			} else if err == nil || len(f.packets) != 0 || s.gift != nil {
				t.Fatal("invalid request admitted", result, err, f.packets)
			}
		})
	}
}
func giftPacket(s *Service, f *fakeSession, op uint32, wire []byte) {
	_, _ = s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: op, Payload: wire, TransportScope: f.world.SelfMotionAuthority.TransportScope})
}
func TestPartyGiftReservationAndTermsRejectUnrelatedWrites(t *testing.T) {
	ctx := context.Background()
	for _, change := range []string{"expires", "duplicate", "ordinary offer", "wrong invitation", "wrong receive scope", "unexpected open", "wrong entry", "wrong count", "gold", "service", "nontraded slot", "own consideration", "changed after accept", "foreign completion", "cancel superseded", "unknown accept"} {
		t.Run(change, func(t *testing.T) {
			s, f, r := giftFixture(72, 3)
			// The ordinary owner is also a party member; the gift cannot be edited
			// with the legacy OfferGold/OfferItem route even in that case.
			r.ExpectedItemGuid = 0
			r.SourceBag = 0
			r.SourceSlot = 0
			r.InventoryRevision = 0
			now := time.Unix(100, 0)
			s.now = func() time.Time { return now }
			state, err := s.WaterGift(ctx, r)
			if err != nil {
				t.Fatal(err)
			}
			if change == "expires" {
				now = now.Add(21 * time.Second)
				s.Tick(ctx)
				v := s.snapshot()
				if v.WaterGiftArmed || v.Phase != "IDLE" || v.PartnerGuid != 0 || v.Reason != "water_gift_reservation_expired" || len(f.packets) != 0 {
					t.Fatal(v)
				}
				return
			}
			if change == "duplicate" {
				r.Revision = state.Revision
				if _, err = s.WaterGift(ctx, r); err == nil || len(f.packets) != 0 {
					t.Fatal("arm overwritten")
				}
				return
			}
			if change == "wrong invitation" {
				giftPacket(s, f, opcode.SMSGTradeStatus, append(u32(1), u64(44)...))
				s.Tick(ctx)
				if f.count(opcode.CMSGBeginTrade) != 0 || s.snapshot().Phase != "GIFT_UNCONFIRMED" {
					t.Fatal(s.snapshot())
				}
				return
			}
			if change == "wrong receive scope" {
				f.world.SelfMotionAuthority.TransportScope.VisitRevision++
				giftPacket(s, f, opcode.SMSGTradeStatus, append(u32(1), u64(3)...))
				s.Tick(ctx)
				if f.count(opcode.CMSGBeginTrade) != 0 || s.snapshot().Phase != "GIFT_UNCONFIRMED" {
					t.Fatal(s.snapshot())
				}
				return
			}
			if change == "unexpected open" {
				giftPacket(s, f, opcode.SMSGTradeStatus, append(u32(2), u32(0)...))
				s.Tick(ctx)
				if s.snapshot().Phase != "GIFT_UNCONFIRMED" || len(f.packets) != 0 {
					t.Fatal(s.snapshot())
				}
				return
			}
			giftPacket(s, f, opcode.SMSGTradeStatus, append(u32(1), u64(3)...))
			s.Tick(ctx)
			giftPacket(s, f, opcode.SMSGTradeStatus, append(u32(2), u32(0)...))
			if change == "ordinary offer" {
				v := s.snapshot()
				_, err = s.OfferGold(ctx, &tradev1.GoldRequest{SessionId: v.SessionId, Revision: v.Revision, Copper: 5})
				if err == nil || f.count(opcode.CMSGSetTradeGold) != 0 {
					t.Fatal(err)
				}
				return
			}
			if change == "foreign completion" {
				giftPacket(s, f, opcode.SMSGTradeStatus, u32(8))
				if s.snapshot().CompletedTrades != 0 {
					t.Fatal("premature receipt")
				}
				return
			}
			p := extended(true, r.ItemEntry, r.ItemCount, 0, 0)
			switch change {
			case "wrong entry":
				p = extended(true, r.ItemEntry+1, r.ItemCount, 0, 0)
			case "wrong count":
				p = extended(true, r.ItemEntry, r.ItemCount+1, 0, 0)
			case "gold":
				binary.LittleEndian.PutUint32(p[13:], 5)
			case "nontraded slot":
				p = extended(true, r.ItemEntry, r.ItemCount, 6, 0)
			case "service":
				binary.LittleEndian.PutUint32(p[17:], 9)
			case "own consideration":
				p = extended(false, r.ItemEntry, r.ItemCount, 0, 0)
			case "unknown accept":
				f.fail = opcode.CMSGAcceptTrade
			}
			giftPacket(s, f, opcode.SMSGTradeStatusExtended, p)
			s.Tick(ctx)
			switch change {
			case "unknown accept":
				s.Tick(ctx)
				now = now.Add(time.Minute)
				s.Tick(ctx)
				v := s.snapshot()
				if v.CompletedTrades != 0 || f.count(opcode.CMSGAcceptTrade) != 1 || v.Reason != "transport_unconfirmed_no_retry" {
					t.Fatal(v)
				}
				r.Revision = v.Revision
				if _, err = s.WaterGift(ctx, r); err == nil {
					t.Fatal("uncertain accept replaced")
				}
				giftPacket(s, f, opcode.SMSGTradeStatus, u32(8))
				if s.snapshot().CompletedTrades != 1 {
					t.Fatal("exact terminal did not reconcile original accept")
				}
				return
			case "changed after accept":
				giftPacket(s, f, opcode.SMSGTradeStatusExtended, extended(true, r.ItemEntry+1, r.ItemCount, 0, 0))
				s.Tick(ctx)
				giftPacket(s, f, opcode.SMSGTradeStatus, u32(8))
				if f.count(opcode.CMSGAcceptTrade) != 1 || s.snapshot().CompletedTrades != 0 {
					t.Fatal(s.snapshot())
				}
				return
			case "cancel superseded":
				v := s.snapshot()
				f.fail = opcode.CMSGCancelTrade
				s.Cancel(ctx, &tradev1.BoundRequest{SessionId: v.SessionId, Revision: v.Revision})
				giftPacket(s, f, opcode.SMSGTradeStatus, append(u32(1), u64(44)...))
				s.Tick(ctx)
				giftPacket(s, f, opcode.SMSGTradeStatus, u32(3))
				if f.count(opcode.CMSGCancelTrade) != 1 || s.snapshot().Phase != "GIFT_UNCONFIRMED" {
					t.Fatal(s.snapshot())
				}
				return
			}
			if f.count(opcode.CMSGAcceptTrade) != 0 || f.count(opcode.CMSGCancelTrade) != 1 {
				t.Fatal("replacement terms were not refused", s.snapshot())
			}
		})
	}
}
func TestPartyGiftAmbiguousDonorOrChangedWholeStackCannotRepeat(t *testing.T) {
	for _, change := range []string{"unknown initiation", "unknown offer", "stack replaced", "party changed", "combat while awaiting", "revoked lease"} {
		t.Run(change, func(t *testing.T) {
			s, f, r := giftFixture(41, 72)
			ctx := context.Background()
			if change == "unknown initiation" {
				f.fail = opcode.CMSGInitiateTrade
			}
			v, err := s.WaterGift(ctx, r)
			if err != nil {
				t.Fatal(err)
			}
			if change == "unknown initiation" {
				s.Tick(ctx)
				r.Revision = v.Revision
				if _, err = s.WaterGift(ctx, r); err == nil || f.count(opcode.CMSGInitiateTrade) != 1 || f.count(opcode.CMSGSetTradeItem) != 0 {
					t.Fatal(err, s.snapshot())
				}
				return
			}
			if change == "combat while awaiting" {
				f.world.Self.UnitFlags |= 0x80000
				s.Tick(ctx)
				if f.count(opcode.CMSGCancelTrade) != 1 || f.count(opcode.CMSGSetTradeItem) != 0 {
					t.Fatal(s.snapshot())
				}
				return
			}
			giftPacket(s, f, opcode.SMSGTradeStatus, append(u32(2), u32(0)...))
			switch change {
			case "unknown offer":
				f.fail = opcode.CMSGSetTradeItem
			case "stack replaced":
				f.world.InventoryBags[1].Slots[33].ItemGuid++
			case "party changed":
				f.encounter.Party.Group.GroupGuid++
			case "revoked lease":
				f.actions.InteractionOwner = "recovery"
			}
			s.Tick(ctx)
			s.Tick(ctx)
			if change == "unknown offer" {
				if f.count(opcode.CMSGSetTradeItem) != 1 || s.snapshot().Reason != "transport_unconfirmed_no_retry" || f.count(opcode.CMSGAcceptTrade) != 0 {
					t.Fatal(s.snapshot())
				}
			} else if f.count(opcode.CMSGSetTradeItem) != 0 || f.count(opcode.CMSGCancelTrade) != 1 {
				t.Fatal(s.snapshot())
			}
		})
	}
}

func TestPartyGiftDefiniteNoWriteReconsidersOnlyFreshOriginalFacts(t *testing.T) {
	s, f, r := giftFixture(41, 72)
	attempts := 0
	f.beforeSend = func(p *modv1.SendPacketRequest) error {
		if p.Opcode == opcode.CMSGInitiateTrade {
			attempts++
			if attempts == 1 {
				return modcb.PacketNotDispatchedError("world advanced")
			}
		}
		return nil
	}
	ctx := context.Background()
	v, err := s.WaterGift(ctx, r)
	if err != nil || v.Phase != "REQUESTED" || attempts != 1 || f.count(opcode.CMSGInitiateTrade) != 0 {
		t.Fatal(v, attempts, err)
	}
	s.Tick(ctx)
	s.Tick(ctx)
	if attempts != 1 {
		t.Fatal("repeated same no-write evidence", attempts)
	}
	f.world.ObservedPackets++
	f.encounter.WorldObservationRevision++
	s.Tick(ctx)
	s.Tick(ctx)
	if attempts != 2 || f.count(opcode.CMSGInitiateTrade) != 1 || s.gift == nil || s.gift.request.ExpectedItemGuid != r.ExpectedItemGuid {
		t.Fatal("fresh original source did not initiate exactly once", attempts, s.snapshot())
	}
}

func TestPartyGiftCompletionDuringAcceptWaitsForPhysicalResult(t *testing.T) {
	for _, written := range []bool{false, true} {
		t.Run(strconv.FormatBool(written), func(t *testing.T) {
			s, f, r := giftFixture(72, 41)
			ctx := context.Background()
			r.ExpectedItemGuid = 0
			r.SourceBag = 0
			r.SourceSlot = 0
			r.InventoryRevision = 0
			if _, err := s.WaterGift(ctx, r); err != nil {
				t.Fatal(err)
			}
			giftPacket(s, f, opcode.SMSGTradeStatus, append(u32(1), u64(41)...))
			s.Tick(ctx)
			giftPacket(s, f, opcode.SMSGTradeStatus, append(u32(2), u32(0)...))
			giftPacket(s, f, opcode.SMSGTradeStatusExtended, extended(true, r.ItemEntry, r.ItemCount, 0, 0))
			f.beforeSend = func(p *modv1.SendPacketRequest) error {
				if p.Opcode != opcode.CMSGAcceptTrade {
					return nil
				}
				giftPacket(s, f, opcode.SMSGTradeStatus, u32(8))
				if s.snapshot().CompletedTrades != 0 {
					t.Fatal("pre-write terminal claimed")
				}
				if !written {
					return modcb.PacketNotDispatchedError("window changed before entry")
				}
				return nil
			}
			s.Tick(ctx)
			v := s.snapshot()
			if written {
				if v.CompletedTrades != 1 || !v.AcceptTransportWritten || v.Phase != "COMPLETE" {
					t.Fatal(v)
				}
			} else if v.CompletedTrades != 0 || v.AcceptTransportWritten || v.Phase != "GIFT_UNCONFIRMED" {
				t.Fatal(v)
			}
		})
	}
}

func TestPartyGiftOpenWaitsForOriginalInitiateOrBegin(t *testing.T) {
	for _, receiver := range []bool{false, true} {
		for _, outcome := range []string{"written", "unwritten", "unknown"} {
			t.Run(fmt.Sprintf("receiver=%t/%s", receiver, outcome), func(t *testing.T) {
				s, f, r := giftFixture(41, 72)
				start, next := uint32(opcode.CMSGInitiateTrade), uint32(opcode.CMSGSetTradeItem)
				if receiver {
					r.ExpectedItemGuid, r.InventoryRevision, r.SourceBag, r.SourceSlot = 0, 0, 0, 0
					start, next = opcode.CMSGBeginTrade, opcode.CMSGAcceptTrade
				}
				f.beforeSend = func(p *modv1.SendPacketRequest) error {
					if p.Opcode != start {
						return nil
					}
					giftPacket(s, f, opcode.SMSGTradeStatus, append(u32(2), u32(0)...))
					if receiver {
						giftPacket(s, f, opcode.SMSGTradeStatusExtended, extended(true, r.ItemEntry, r.ItemCount, 0, 0))
					}
					if s.snapshot().Phase == "OPEN" {
						t.Fatal("OPEN attributed before the original send returned")
					}
					switch outcome {
					case "unwritten":
						return modcb.PacketNotDispatchedError("window changed at final drain")
					case "unknown":
						return context.DeadlineExceeded
					}
					return nil
				}
				ctx := context.Background()
				if _, err := s.WaterGift(ctx, r); err != nil {
					t.Fatal(err)
				}
				if receiver {
					giftPacket(s, f, opcode.SMSGTradeStatus, append(u32(1), u64(r.PartnerGuid)...))
					s.Tick(ctx)
				}
				s.Tick(ctx)
				s.Tick(ctx)
				v := s.snapshot()
				if outcome == "written" {
					if f.count(next) != 1 {
						t.Fatal("confirmed original window lost its terms", v)
					}
				} else if f.count(next) != 0 || f.count(opcode.CMSGCancelTrade) != 0 || v.Phase != "GIFT_UNCONFIRMED" || v.CompletedTrades != 0 {
					t.Fatal("unlinked window used by original request", v, f.packets)
				}
			})
		}
	}
}

func TestExplicitPartyGiftUsesArmedRecipientAndOriginalCarriedStack(t *testing.T) {
	ctx := context.Background()
	donor, from, request := giftFixture(41, 72)
	receiver, to, _ := giftFixture(72, 41)
	arm := &tradev1.WaterGiftRequest{SessionId: receiver.snapshot().SessionId, PartnerGuid: 41, ItemEntry: request.ItemEntry, ItemCount: request.ItemCount}
	armed, err := receiver.WaterGift(ctx, arm)
	if err != nil || !armed.GetWaterGiftArmed() || armed.GetPhase() != "IDLE" || armed.GetRevision() <= arm.Revision || len(to.packets) != 0 {
		t.Fatalf("expected a local receiver reservation, got %v, %v", armed, err)
	}
	opened, err := donor.WaterGift(ctx, request)
	if err != nil || opened.GetPartnerGuid() != 72 || opened.GetPhase() != "REQUESTED" || from.count(opcode.CMSGInitiateTrade) != 1 {
		t.Fatalf("explicit carried gift did not initiate: %v, %v", opened, err)
	}
	feed := func(s *Service, f *fakeSession, op uint32, p []byte) {
		_, err := s.OnPacket(ctx, &modv1.WorldPacket{Opcode: op, Payload: p, TransportScope: f.world.SelfMotionAuthority.TransportScope})
		if err != nil {
			t.Fatal(err)
		}
	}
	feed(receiver, to, opcode.SMSGTradeStatus, append(u32(1), u64(41)...))
	receiver.Tick(ctx)
	if to.count(opcode.CMSGBeginTrade) != 1 {
		t.Fatalf("missing reserved BEGIN: %v", receiver.snapshot())
	}
	for _, pair := range []struct {
		s *Service
		f *fakeSession
	}{{donor, from}, {receiver, to}} {
		feed(pair.s, pair.f, opcode.SMSGTradeStatus, append(u32(2), u32(0)...))
	}
	donor.Tick(ctx)
	donor.Tick(ctx)
	if from.count(opcode.CMSGSetTradeItem) != 1 || from.count(opcode.CMSGAcceptTrade) != 0 {
		t.Fatalf("incorrect donor offer %v", donor.snapshot())
	}
	for _, p := range from.packets {
		if p.Opcode == opcode.CMSGSetTradeItem && (string(p.Payload) != string([]byte{0, 19, 33}) || p.TransportScope.GetVisitRevision() != 15) {
			t.Fatalf("wrong carried address or visit: %v", p)
		}
	}
	feed(donor, from, opcode.SMSGTradeStatus, u32(7))
	feed(receiver, to, opcode.SMSGTradeStatus, u32(7))
	terms := extended(true, request.ItemEntry, request.ItemCount, 0, 0)
	// AzerothCore may send the changing client state index at offset five.
	binary.LittleEndian.PutUint32(terms[5:], 8)
	feed(receiver, to, opcode.SMSGTradeStatusExtended, terms)
	receiver.Tick(ctx)
	receiver.Tick(ctx)
	if to.count(opcode.CMSGAcceptTrade) != 1 {
		t.Fatalf("receiver omitted exact gift acceptance: %v", receiver.snapshot())
	}
	feed(donor, from, opcode.SMSGTradeStatus, u32(4))
	donor.Tick(ctx)
	donor.Tick(ctx)
	if from.count(opcode.CMSGAcceptTrade) != 1 {
		t.Fatalf("donor did not consent once after receiving partner acceptance: %v", donor.snapshot())
	}
	for _, pair := range []struct {
		s *Service
		f *fakeSession
	}{{donor, from}, {receiver, to}} {
		if pair.s.snapshot().CompletedTrades != 0 {
			t.Fatal("premature completion")
		}
		feed(pair.s, pair.f, opcode.SMSGTradeStatus, u32(8))
		if v := pair.s.snapshot(); v.Phase != "COMPLETE" || v.CompletedTrades != 1 || v.WaterGiftArmed {
			t.Fatalf("missing server completion: %v", v)
		}
	}
	if donor.snapshot().GetOwnRequestedItems()[0].ItemGuid != request.ExpectedItemGuid || receiver.snapshot().GetPartnerItems()[0].Entry != request.ItemEntry {
		t.Fatal("original terms lost")
	}
}
