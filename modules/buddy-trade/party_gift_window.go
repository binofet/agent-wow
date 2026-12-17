package buddytrade

import (
	"context"

	tradev1 "github.com/agent-wow/agent-wow/modules/buddy-trade/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func (s *Service) endGiftArmLocked(reason string) {
	s.gift = nil
	s.state.WaterGiftArmed = false
	s.state.PartnerGuid = 0
	s.state.Phase, s.state.Reason = "IDLE", reason
	s.state.Revision++
}

func (s *Service) holdGiftWindowLocked(g *partyGift, reason string) {
	g.unknown = true
	s.pendingCancel = false
	s.state.WaterGiftArmed = false
	s.state.Phase, s.state.Reason = "GIFT_UNCONFIRMED", reason
	s.state.Revision++
}

// Called under mu. Bind realm status to the one local reservation and its
// physical visit. OPEN and COMPLETE do not contain a participant GUID.
func (s *Service) giftStatusLocked(g *partyGift, code uint32, peer uint64) {
	phase := s.state.Phase
	if phase == "GIFT_UNCONFIRMED" {
		return
	}
	switch code {
	case 1:
		if phase == "IDLE" && s.state.WaterGiftArmed && peer == g.request.PartnerGuid && s.now().Before(s.deadline) {
			s.state.Phase = "INVITED"
			s.state.Reason = "party_gift_invitation_observed"
			return
		}
		// A different allocation cannot grant a BEGIN or settle this gift.
		s.holdGiftWindowLocked(g, "unexpected_trade_invitation")
	case 2:
		if !g.unknown && (phase == "REQUESTED" && g.initiated || phase == "INVITED" && g.began) {
			if g.writing {
				g.openObserved = true
				return
			}
			s.state.Phase = "OPEN"
			s.state.Reason = "party_gift_window_observed"
		} else if phase == "IDLE" || phase == "REQUESTED" || phase == "INVITED" {
			s.holdGiftWindowLocked(g, "unexpected_trade_window")
		}
	case 4:
		if phase == "OPEN" && g.offered && !s.pendingCancel {
			s.state.PartnerAccepted = true
		}
	case 7:
		s.state.PartnerAccepted = false
		if g.accepted {
			s.pendingCancel = true
			s.state.Reason = "party_gift_acceptance_invalidated"
		}
	case 8:
		if phase == "ACCEPT_SENT" && g.accepted {
			g.completeObserved = true
			s.finishGiftLocked(g)
		}
	default:
		if phase == "IDLE" {
			return
		}
		if g.cancelAttempted {
			if phase == "CANCEL_SENT" && code == 3 {
				g.cancelObserved = true
				s.finishGiftLocked(g)
			}
			return
		}
		g.serverClosed = true
		s.pendingCancel = true
		s.state.WaterGiftArmed = false
		s.state.Reason = "server_closed_or_rejected_trade"
	}
}

// A status can arrive while the callback is in flight. In particular a window
// change can also cause the final socket guard to positively refuse that write.
func (s *Service) finishGiftLocked(g *partyGift) {
	if g.writing {
		return
	}
	if g.completeObserved && s.state.Phase == "ACCEPT_SENT" && g.accepted && !s.pendingCancel && !g.cancelAttempted && (s.state.AcceptTransportWritten || g.unknown) {
		s.state.CompletedTrades++
		s.state.Phase, s.state.Reason = "COMPLETE", "server_confirmed_trade_complete"
	} else if (g.cancelObserved || g.serverClosed) && s.state.Phase == "CANCEL_SENT" && s.cancelWritten {
		s.pendingCancel = false
		s.state.Phase, s.state.Reason = "IDLE", "party_gift_server_canceled"
	} else {
		return
	}
	s.state.WaterGiftArmed = false
	s.gift = nil
	s.state.Revision++
}

func (s *Service) giftTermsLocked(g *partyGift, v extendedTrade) {
	if s.state.Phase != "OPEN" && s.state.Phase != "ACCEPT_SENT" && !g.openObserved {
		return
	}
	receiving := g.request.ExpectedItemGuid == 0
	givingSide := v.partner == receiving
	exact := v.copper == 0 && v.spell == 0 && len(v.items) == 0
	if givingSide && len(v.items) == 1 {
		i := v.items[0]
		exact = v.copper == 0 && v.spell == 0 && i.Slot == 0 && i.Entry == g.request.ItemEntry && i.Count == g.request.ItemCount &&
			(v.partner || g.offered)
	}
	if v.partner {
		s.state.PartnerItems = v.items
		s.state.PartnerCopper = v.copper
		s.partnerSpell = v.spell
	}
	if !exact || givingSide && len(v.items) == 0 && (g.accepted || !v.partner && g.offered) {
		s.pendingCancel = true
		s.state.PartnerAccepted = false
		s.state.Reason = "party_gift_terms_changed"
	}
}

// A failed or ambiguous accept never becomes another accept on a changed
// window. A cancel is a separate, once-reserved cleanup of the same visit.
func (s *Service) cancelGift(ctx context.Context, g *partyGift) {
	s.mu.Lock()
	if s.gift != g {
		s.mu.Unlock()
		return
	}
	if s.state.Phase == "IDLE" || s.state.Phase == "REQUESTED" && !g.initiated {
		s.pendingCancel = false
		s.endGiftArmLocked("party_gift_reservation_canceled")
		s.mu.Unlock()
		return
	}
	if g.cancelAttempted || s.state.Phase == "GIFT_UNCONFIRMED" {
		s.mu.Unlock()
		s.release(ctx)
		return
	}
	windows := s.tradeWindows
	s.mu.Unlock()
	w, err := s.world(ctx)
	s.mu.Lock()
	if s.gift != g || windows != s.tradeWindows {
		s.mu.Unlock()
		return
	}
	scope := giftScope(w)
	if err != nil || !g.sameScope(scope) || w.VisitRevision != g.visit {
		g.unknown = true
		s.state.Phase, s.state.Reason = "GIFT_UNCONFIRMED", "original_trade_window_unconfirmed"
		s.pendingCancel = false
		s.state.WaterGiftArmed = false
		s.state.Revision++
		s.mu.Unlock()
		s.release(ctx)
		return
	}
	if g.waitWorld == giftWorldPacketCount(w) && g.waitWindow == windows {
		s.mu.Unlock()
		s.release(ctx)
		return
	}
	g.cancelAttempted = true
	g.writing = true
	s.cancelWritten = false
	s.pendingCancel = false
	s.state.Phase = "CANCEL_SENT"
	s.state.WaterGiftArmed = false
	s.state.Revision++
	s.mu.Unlock()
	s.sendGift(ctx, g, &giftObservation{w, scope, g.group}, windows, opcode.CMSGCancelTrade, nil)
	s.release(ctx)
}

func (s *Service) giftTick(ctx context.Context, g *partyGift) {
	s.mu.Lock()
	phase := s.state.Phase
	if phase == "CANCEL_SENT" && g.cancelAttempted && s.cancelWritten && !g.writing && !g.cancelWrittenAt.IsZero() &&
		!s.now().Before(g.cancelWrittenAt.Add(giftCancelSettleWait)) {
		s.pendingCancel = false
		s.endGiftArmLocked("party_gift_cancel_unanswered")
		s.mu.Unlock()
		s.release(ctx)
		return
	}
	expired := !s.now().Before(s.deadline)
	if phase == "IDLE" && expired {
		s.endGiftArmLocked("water_gift_reservation_expired")
		s.mu.Unlock()
		return
	}
	if s.pendingCancel || expired && !g.unknown {
		s.mu.Unlock()
		s.cancelGift(ctx, g)
		return
	}
	if g.unknown || g.cancelAttempted {
		s.mu.Unlock()
		s.release(ctx)
		return
	}
	var op uint32
	switch {
	case phase == "REQUESTED" && !g.initiated:
		op = opcode.CMSGInitiateTrade
	case phase == "INVITED" && !g.began:
		op = opcode.CMSGBeginTrade
	case phase == "OPEN" && g.request.ExpectedItemGuid != 0 && !g.offered:
		op = opcode.CMSGSetTradeItem
	case phase == "OPEN" && !g.accepted && (g.offered && s.state.PartnerAccepted || g.request.ExpectedItemGuid == 0 && len(s.state.PartnerItems) == 1):
		op = opcode.CMSGAcceptTrade
	default:
		s.mu.Unlock()
		if phase != "IDLE" && s.token != "" {
			w, err := s.world(ctx)
			peer := giftWorldPeer(w, g.request.PartnerGuid)
			if err != nil || !g.sameScope(giftScope(w)) || w.GetVisitRevision() != g.visit || !giftAliveOutOfCombat(w.GetSelf()) || !giftAliveOutOfCombat(peer) {
				s.cancelGift(ctx, g)
			}
		}
		return
	}
	windows := s.tradeWindows
	s.mu.Unlock()
	if s.token == "" {
		if err := s.acquire(ctx); err != nil {
			s.fail("party_gift_pause_unavailable")
			return
		}
	}
	facts, err := s.finalGift(ctx, g)
	if err != nil {
		s.fail("party_gift_scope_stack_or_lease_changed")
		s.cancelGift(ctx, g)
		return
	}
	s.mu.Lock()
	if s.gift != g || windows != s.tradeWindows || s.state.Phase != phase || s.pendingCancel || g.unknown || !s.now().Before(s.deadline) || g.waitWorld == giftWorldPacketCount(facts.world) && g.waitWindow == windows {
		s.mu.Unlock()
		return
	}
	var data []byte
	switch op {
	case opcode.CMSGInitiateTrade:
		g.initiated = true
		g.writing = true
		data = u64(g.request.PartnerGuid)
	case opcode.CMSGBeginTrade:
		g.began = true
		g.writing = true
	case opcode.CMSGSetTradeItem:
		r := g.request
		data = []byte{0, 255, byte(23 + r.BackpackSlot)}
		if r.InventoryRevision != 0 {
			data = []byte{0, byte(18 + r.SourceBag), byte(r.SourceSlot)}
		}
		s.state.OwnRequestedItems = []*tradev1.Item{{Slot: 0, ItemGuid: r.ExpectedItemGuid, Entry: r.ItemEntry, Count: r.ItemCount, MetadataKnown: true}}
		g.offered = true
		s.state.PartnerAccepted = false
	case opcode.CMSGAcceptTrade:
		g.accepted = true
		g.writing = true
		s.state.Phase = "ACCEPT_SENT"
	}
	s.state.Revision++
	s.mu.Unlock()
	s.sendGift(ctx, g, facts, windows, op, data)
}
