package buddytrade

import (
	"context"
	"errors"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"testing"
	"time"
)

func TestPartyGiftTerminalNoWriteIsDistinctFromEnteredAndUnknown(t *testing.T) {
	for _, kind := range []string{"unwritten", "written", "partial", "foreign window"} {
		t.Run(kind, func(t *testing.T) {
			s, f, r := giftFixture(41, 72)
			now := time.Unix(100, 0)
			s.now = func() time.Time { return now }
			f.beforeSend = func(p *modv1.SendPacketRequest) error {
				if p.Opcode != opcode.CMSGInitiateTrade {
					return nil
				}
				switch kind {
				case "unwritten":
					return modcb.PacketNotDispatchedError("fresh facts required")
				case "partial":
					return errors.New("entered outcome uncertain")
				case "foreign window":
					giftPacket(s, f, opcode.SMSGTradeStatus, append(u32(2), u32(0)...))
					return modcb.PacketNotDispatchedError("unlinked window")
				}
				return nil
			}
			if _, err := s.WaterGift(context.Background(), r); err != nil {
				t.Fatal(err)
			}
			now = now.Add(21 * time.Second)
			s.Tick(context.Background())
			if kind == "written" {
				giftPacket(s, f, opcode.SMSGTradeStatus, u32(3))
			}
			v := s.snapshot()
			terminal := v.Phase == "IDLE" && v.Reason == "party_gift_reservation_canceled" && v.TransportWrites == 0
			if terminal != (kind == "unwritten") {
				t.Fatalf("wrong terminal proof for %s: %v", kind, v)
			}
			if kind == "unwritten" && (f.count(opcode.CMSGInitiateTrade) != 0 || f.count(opcode.CMSGCancelTrade) != 0 || s.gift != nil) {
				t.Fatal("unwritten reservation still owns work", v)
			}
			if kind == "partial" || kind == "foreign window" {
				if f.count(opcode.CMSGCancelTrade) != 0 || s.gift == nil {
					t.Fatal("unknown operation was retired or replayed", v)
				}
			}
		})
	}
}
