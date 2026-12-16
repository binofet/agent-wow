package buddytrade

import (
	"context"
	"testing"
	"time"

	tradev1 "github.com/agent-wow/agent-wow/modules/buddy-trade/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// DMW 15 Dec 23:47:49: Mira (donor) wrote INITIATE to Arlen; Arlen's client
// declined, and the realm sent TRADE_CANCELED (3) to both at 23:47:50.136.
// Mira then wrote the cleanup CANCEL at 23:47:50.438 for a trade the realm had
// already destroyed, so no further status ever came. buddy-trade held
// CANCEL_SENT until a relog at 00:00, and mana-supply saw a busy mage. A sent
// cancel must settle by itself with an explicit observed outcome.
func TestPartyGiftCancelAfterServerCancelSettles(t *testing.T) {
	ctx := context.Background()
	s, f, request := giftFixture(93, 92)
	now := time.Unix(100, 0)
	s.now = func() time.Time { return now }
	if v, err := s.WaterGift(ctx, request); err != nil || v.GetPhase() != "REQUESTED" || f.count(opcode.CMSGInitiateTrade) != 1 {
		t.Fatalf("gift did not initiate: %v, %v", v, err)
	}
	now = now.Add(500 * time.Millisecond)
	giftPacket(s, f, opcode.SMSGTradeStatus, u32(3))
	now = now.Add(300 * time.Millisecond)
	s.Tick(ctx)
	if f.count(opcode.CMSGCancelTrade) != 1 {
		t.Fatalf("expected the one cleanup cancel, got %v", s.snapshot())
	}
	v := s.snapshot()
	if v.Phase != "IDLE" || v.Reason != "party_gift_server_canceled" || s.gift != nil || v.WaterGiftArmed {
		t.Fatalf("the realm's cancel did not settle the cleanup: %v", v)
	}
	for i := 0; i < 3; i++ {
		now = now.Add(10 * time.Second)
		s.Tick(ctx)
	}
	if f.count(opcode.CMSGCancelTrade) != 1 {
		t.Fatal("the settled cancel was repeated")
	}
	// The trade service is free for the next gift.
	request.Revision = s.snapshot().Revision
	if v, err := s.WaterGift(ctx, request); err != nil || v.GetPhase() != "REQUESTED" || f.count(opcode.CMSGInitiateTrade) != 2 {
		t.Fatalf("next gift refused after settlement: %v, %v", v, err)
	}
}

// A cancel the realm never answers (the partner left, logged out, or the
// status was lost) settles after a bounded wait with that outcome named.
func TestPartyGiftUnansweredCancelSettlesAfterBoundedWait(t *testing.T) {
	ctx := context.Background()
	s, f, request := giftFixture(93, 92)
	now := time.Unix(100, 0)
	s.now = func() time.Time { return now }
	if _, err := s.WaterGift(ctx, request); err != nil {
		t.Fatal(err)
	}
	// No answer to INITIATE: the reservation expires and the gift writes its cancel.
	now = now.Add(21 * time.Second)
	s.Tick(ctx)
	if v := s.snapshot(); f.count(opcode.CMSGCancelTrade) != 1 || v.Phase != "CANCEL_SENT" {
		t.Fatalf("expected an own cancel awaiting the realm: %v", v)
	}
	now = now.Add(giftCancelSettleWait - time.Second)
	s.Tick(ctx)
	if v := s.snapshot(); v.Phase != "CANCEL_SENT" {
		t.Fatalf("settled before the bounded wait: %v", v)
	}
	now = now.Add(2 * time.Second)
	s.Tick(ctx)
	v := s.snapshot()
	if v.Phase != "IDLE" || v.Reason != "party_gift_cancel_unanswered" || s.gift != nil || f.count(opcode.CMSGCancelTrade) != 1 {
		t.Fatalf("unanswered cancel was not settled: %v", v)
	}
	// A late realm cancel for that trade changes nothing.
	giftPacket(s, f, opcode.SMSGTradeStatus, u32(3))
	if v := s.snapshot(); v.Phase == "CANCEL_SENT" {
		t.Fatal(v)
	}
	request.Revision = s.snapshot().Revision
	if _, err := s.WaterGift(ctx, request); err != nil {
		t.Fatalf("next gift refused: %v", err)
	}
}

// The same bound holds for an ordinary trade's own cancel.
func TestOrdinaryUnansweredCancelSettlesAfterBoundedWait(t *testing.T) {
	ctx := context.Background()
	s, f := fixture()
	now := time.Unix(100, 0)
	s.now = func() time.Time { return now }
	openIncoming(s)
	st := s.snapshot()
	if _, err := s.Cancel(ctx, &tradev1.BoundRequest{SessionId: st.SessionId, Revision: st.Revision}); err != nil {
		t.Fatal(err)
	}
	if st = s.snapshot(); st.Phase != "CANCEL_SENT" || f.count(opcode.CMSGCancelTrade) != 1 {
		t.Fatal(st)
	}
	now = now.Add(giftCancelSettleWait - time.Second)
	s.Tick(ctx)
	if st = s.snapshot(); st.Phase != "CANCEL_SENT" {
		t.Fatal("settled early", st)
	}
	now = now.Add(2 * time.Second)
	s.Tick(ctx)
	if st = s.snapshot(); st.Phase != "CLOSED" || st.Reason != "cancel_unanswered" || f.count(opcode.CMSGCancelTrade) != 1 {
		t.Fatal(st)
	}
}
