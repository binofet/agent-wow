package buddytrade

import (
	"context"

	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// The ordinary request may acquire a new lease only once. Each subsequent
// write must still own the same live token after its final policy read.
func (s *Service) peerLease(ctx context.Context) error {
	if s.token == "" {
		if err := s.acquire(ctx); err != nil {
			return err
		}
	}
	lease := tradeConsentAdmission{token: s.token}
	return lease.renew(ctx, s)
}

// A realm OPEN carries no peer. Retain the original participant and visit
// from the outgoing request or the GUID-bearing incoming invitation.
func sameTradeVisit(a, b *modv1.TransportScope) bool {
	return a.GetVisitBound() && b.GetVisitBound() && a.GetConnectionId() != "" &&
		a.ConnectionId == b.ConnectionId && a.GetSelfGuid() != 0 && a.SelfGuid == b.SelfGuid &&
		a.VisitRevision != 0 && a.VisitRevision == b.VisitRevision && a.MapId == b.MapId
}

func (s *Service) sendPeer(ctx context.Context, w *worldv1.SnapshotResponse, peer, window uint64, op uint32, data []byte) error {
	scope := giftScope(w)
	s.mu.Lock()
	current := s.validPeer(peer) && s.state.PartnerGuid == peer && s.tradeWindows == window && sameTradeVisit(s.windowScope, scope)
	s.mu.Unlock()
	if !current || s.session == nil {
		return modcb.PacketNotDispatchedError("original trade participant, visit or window changed")
	}
	proof := modcb.PartyGiftWindow{World: giftWorldPacketCount(w), Windows: window, Partner: peer}
	_, err := s.session.SendPacket(proof.WithPeerTrade(ctx), &modv1.SendPacketRequest{Opcode: op, Payload: data, TransportScope: scope})
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		s.state.TransportWrites++
	}
	return err
}

func (s *Service) finishOpening(peer uint64, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.PartnerGuid != peer || !s.opening {
		return
	}
	s.opening = false
	if err != nil {
		// A concurrent anonymous OPEN cannot establish which invitation won.
		if !s.openObserved && modcb.PacketWasNotDispatched(err) {
			s.state.Phase, s.state.Reason = "CLOSED", "trade_open_not_dispatched"
		} else {
			s.state.Phase, s.state.Reason = "WINDOW_UNCONFIRMED", "trade_window_unconfirmed_no_retry"
		}
		s.pendingBegin, s.pendingCancel = false, false
		s.state.Revision++
		return
	}
	s.beginWritten = true
	if s.openObserved && (s.state.Phase == "REQUESTED" || s.state.Phase == "INVITED") {
		s.state.Phase = "OPEN"
		s.state.Revision++
	}
}

// COMPLETE can arrive during SendPacket. A definite pre-write refusal cannot
// take credit for an anonymous realm completion observed during that call.
func (s *Service) finishAccept(peer uint64, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.accepting || s.state.PartnerGuid != peer {
		return
	}
	s.accepting = false
	if s.state.Phase != "ACCEPT_SENT" {
		return
	}
	if modcb.PacketWasNotDispatched(err) {
		if s.completeObserved {
			s.state.Phase, s.state.Reason = "WINDOW_UNCONFIRMED", "original_trade_accept_not_dispatched"
		} else {
			s.state.Phase, s.state.Reason = "OPEN", "trade_accept_not_dispatched"
		}
		s.pickLock.accepted = false
	} else {
		s.state.AcceptTransportWritten = err == nil
		if s.completeObserved {
			s.completePeerTradeLocked()
		} else if err != nil {
			s.state.Reason = "accept_trade_write_unconfirmed"
		}
	}
	s.state.Revision++
}

func (s *Service) completePeerTradeLocked() {
	s.state.Phase = "COMPLETE"
	s.state.CompletedTrades++
	s.state.Reason = "server_confirmed_trade_complete"
	if s.pickLock.accepted && s.pickLock.castGo {
		s.state.Reason = "server_confirmed_trade_and_pick_lock_cast"
	}
}

// Unscoped legacy sends are limited to operations outside the ordinary trade
// window. Stack, gold and accept packets use the captured peer-window proof.
func ordinaryTradeInput(op uint32) bool {
	switch op {
	case opcode.CMSGCastSpell, opcode.CMSGInitiateTrade, opcode.CMSGBeginTrade, opcode.CMSGAcceptTrade,
		opcode.CMSGUnacceptTrade, opcode.CMSGSetTradeItem, opcode.CMSGClearTradeItem,
		opcode.CMSGSetTradeGold, opcode.CMSGBusyTrade, opcode.CMSGIgnoreTrade, opcode.CMSGCancelTrade:
		return true
	}
	return false
}

// The GUID on an incoming invitation is an observation. Only the current Lua
// policy can choose to begin this window; simply observing it acquires no lease.
func (s *Service) beginInvitedTrade(ctx context.Context) {
	peer := s.snapshot().PartnerGuid
	w, _, err := s.nearbyPeer(ctx, peer, false)
	if err != nil {
		s.fail("trade_partner_not_nearby")
		_ = s.cancelTrade(ctx, true)
		return
	}
	consent, reason := s.requestTradeConsent(ctx, w)
	if consent == nil {
		s.tradeConsentWait(reason)
		return
	}
	if err := s.acquire(ctx); err != nil {
		s.tradeConsentWait("trade_pause_unavailable")
		return
	}
	consent.token = s.token
	if err := consent.renew(ctx, s); err != nil {
		s.tradeConsentWait("trade_consent_lease_unconfirmed")
		return
	}
	w, _, err = s.nearbyPeer(ctx, peer, false)
	if err != nil {
		s.tradeConsentWait("trade_partner_not_nearby")
		return
	}
	s.mu.Lock()
	if !s.pendingBegin || !consent.readyLocked(ctx, s, w) {
		s.mu.Unlock()
		s.tradeConsentWait("trade_consent_context_changed_before_begin")
		return
	}
	s.pendingBegin, s.opening = false, true
	window := s.tradeWindows
	s.mu.Unlock()
	err = s.sendPeer(ctx, w, peer, window, opcode.CMSGBeginTrade, nil)
	s.finishOpening(peer, err)
}
