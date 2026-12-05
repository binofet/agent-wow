package buddytrade

import (
	"context"
	"fmt"
	"testing"

	tradev1 "github.com/agent-wow/agent-wow/modules/buddy-trade/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

// Exercise real constructor modes, not a post-construction admission override.
func modeGiftService(self, peer uint64, independent bool) (*Service, *fakeSession, *tradev1.WaterGiftRequest) {
	s, f, r := giftFixture(self, peer)
	if independent {
		s = NewIndependentService(f, r.SessionId, self)
	}
	return s, f, r
}

type modeGiftPair struct {
	donor, receiver *Service
	from, to        *fakeSession
	request         *tradev1.WaterGiftRequest
}

func openModeGiftPair(t *testing.T, donorIndependent, receiverIndependent bool) modeGiftPair {
	t.Helper()
	ctx := context.Background()
	d, from, r := modeGiftService(41, 72, donorIndependent)
	receiver, to, _ := modeGiftService(72, 41, receiverIndependent)
	arm := &tradev1.WaterGiftRequest{SessionId: receiver.snapshot().SessionId, PartnerGuid: 41, ItemEntry: r.ItemEntry, ItemCount: r.ItemCount}
	v, err := receiver.WaterGift(ctx, arm)
	if err != nil || !v.GetWaterGiftArmed() || v.GetPhase() != "IDLE" || len(to.packets) != 0 {
		t.Fatalf("receiver mode=%t could not reserve: %v %v", receiverIndependent, v, err)
	}
	receiver.Tick(ctx)
	if to.count(opcode.CMSGBeginTrade) != 0 || to.count(opcode.CMSGAcceptTrade) != 0 {
		t.Fatal("reservation invented a realm invitation")
	}
	v, err = d.WaterGift(ctx, r)
	if err != nil || v.GetPhase() != "REQUESTED" || from.count(opcode.CMSGInitiateTrade) != 1 {
		t.Fatalf("donor mode=%t could not initiate: %v %v", donorIndependent, v, err)
	}
	giftPacket(receiver, to, opcode.SMSGTradeStatus, append(u32(1), u64(41)...))
	receiver.Tick(ctx)
	if to.count(opcode.CMSGBeginTrade) != 1 {
		t.Fatal("exact invitation did not produce one BEGIN", receiver.snapshot())
	}
	for _, p := range []struct {
		s *Service
		f *fakeSession
	}{{d, from}, {receiver, to}} {
		giftPacket(p.s, p.f, opcode.SMSGTradeStatus, append(u32(2), u32(0)...))
	}
	return modeGiftPair{d, receiver, from, to, r}
}
func (p modeGiftPair) offer(t *testing.T) {
	t.Helper()
	p.donor.Tick(context.Background())
	p.donor.Tick(context.Background())
	if p.from.count(opcode.CMSGSetTradeItem) != 1 || p.from.count(opcode.CMSGAcceptTrade) != 0 {
		t.Fatal("offer was repeated or self-approved", p.donor.snapshot())
	}
	for _, packet := range p.from.packets {
		if packet.Opcode == opcode.CMSGSetTradeItem && string(packet.Payload) != string([]byte{0, 19, 33}) {
			t.Fatal("original carried address changed", packet)
		}
	}
}
func (p modeGiftPair) receiverAccept(t *testing.T) {
	t.Helper()
	p.receiver.Tick(context.Background())
	if p.to.count(opcode.CMSGAcceptTrade) != 0 {
		t.Fatal("accepted without the exact received terms")
	}
	giftPacket(p.receiver, p.to, opcode.SMSGTradeStatusExtended, extended(true, p.request.ItemEntry, p.request.ItemCount, 0, 0))
	p.receiver.Tick(context.Background())
	p.receiver.Tick(context.Background())
	if p.to.count(opcode.CMSGAcceptTrade) != 1 {
		t.Fatal("receiver did not consent exactly once", p.receiver.snapshot())
	}
	giftPacket(p.donor, p.from, opcode.SMSGTradeStatus, u32(4))
}

func TestExplicitGiftCompletesAcrossRealProfileModes(t *testing.T) {
	for _, modes := range [][2]bool{{false, false}, {true, true}, {true, false}, {false, true}} {
		t.Run(fmt.Sprintf("donor=%t/receiver=%t", modes[0], modes[1]), func(t *testing.T) {
			p := openModeGiftPair(t, modes[0], modes[1])
			p.offer(t)
			p.receiverAccept(t)
			p.donor.Tick(context.Background())
			p.donor.Tick(context.Background())
			if p.from.count(opcode.CMSGAcceptTrade) != 1 {
				t.Fatal("donor did not accept once", p.donor.snapshot())
			}
			for _, v := range []*Service{p.donor, p.receiver} {
				if v.snapshot().CompletedTrades != 0 {
					t.Fatal("write was mistaken for completion", v.snapshot())
				}
			}
			for _, v := range []struct {
				s *Service
				f *fakeSession
			}{{p.donor, p.from}, {p.receiver, p.to}} {
				giftPacket(v.s, v.f, opcode.SMSGTradeStatus, u32(8))
				v.s.Tick(context.Background())
				state := v.s.snapshot()
				if state.Phase != "COMPLETE" || state.CompletedTrades != 1 || state.WaterGiftArmed {
					t.Fatal("received completion lost", state)
				}
			}
			if p.donor.snapshot().OwnRequestedItems[0].ItemGuid != p.request.ExpectedItemGuid {
				t.Fatal("original source custody lost")
			}
		})
	}
}

func TestExplicitIndependentGiftKeepsEnteredUnknownAndDoesNotReplay(t *testing.T) {
	for _, failed := range []uint32{opcode.CMSGSetTradeItem, opcode.CMSGAcceptTrade} {
		t.Run(fmt.Sprint(failed), func(t *testing.T) {
			p := openModeGiftPair(t, true, true)
			p.from.fail = failed
			p.offer(t)
			if failed == opcode.CMSGAcceptTrade {
				p.receiverAccept(t)
				p.donor.Tick(context.Background())
			}
			before := p.from.count(failed)
			if before != 1 {
				t.Fatal("expected the one original entered attempt", p.donor.snapshot())
			}
			for i := 0; i < 3; i++ {
				p.donor.Tick(context.Background())
			}
			state := p.donor.snapshot()
			if p.from.count(failed) != before || state.CompletedTrades != 0 || state.Reason != "transport_unconfirmed_no_retry" || p.donor.gift == nil {
				t.Fatal("unknown was retired, completed or replayed", state)
			}
			next := proto.Clone(p.request).(*tradev1.WaterGiftRequest)
			next.Revision = state.Revision
			if _, err := p.donor.WaterGift(context.Background(), next); err == nil {
				t.Fatal("fresh request bypassed the original unknown")
			}
			if p.from.count(opcode.CMSGInitiateTrade) != 1 {
				t.Fatal("original unknown became another initiation")
			}
		})
	}
}
