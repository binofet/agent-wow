package buddyactions

import (
	"context"
	"encoding/binary"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"strings"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/spellcatalog"
)

// These are receipt projections. They never decide whether to send a press.
func (s *Service) prepareCastPressProjectionLocked(op *supportAttempt) {
	switch op.view.Capability {
	case "buff":
		s.buffSequence++
		s.state.BuffAttempts++
		op.buffProjection = &buffAttempt{view: actionsv1.BuffOperation{Sequence: s.buffSequence, SpellId: op.view.SpellId, TargetGuid: op.view.TargetGuid, Phase: "waiting_server"}, baseline: s.buffAuraRevision, count: op.count, until: op.until, press: op}
		s.buffOp = op.buffProjection
	case "heal":
		if spell, known := s.learnedContractsLocked()[op.view.SpellId]; known && len(spell.Effects) == 1 && spell.TargetMask&^uint32(2) == 0 {
			e := spell.Effects[0]
			op.effectLogEligible = e.Kind == 10 && (e.A == 1 || e.A == 21) && e.B == 0 && e.Aura == 0 && e.Trigger == 0 && e.PeriodMs == 0 && e.Chain <= 1 && e.Radius == 0
		}
	case "offense":
		if spell, known := s.learnedContractsLocked()[op.view.SpellId]; known {
			op.effectLogEligible = directOffenseLog(spell)
		}
	case "resurrect":
		if op.owner != 0 {
			if s.resurrectionBindings == nil {
				s.resurrectionBindings = map[uint64]bool{}
			}
			s.resurrectionBindings[op.owner] = true
		}
	}
}
func (s *Service) projectCastPressTransportLocked(op *supportAttempt) {
	if b := op.buffProjection; b != nil {
		b.view.TransportWritten = op.view.TransportWritten
		if op.view.TransportOutcomeUnknown {
			b.view.Phase = "outcome_unconfirmed"
		} else if op.view.Phase == "not_dispatched" {
			b.view.Phase = "not_dispatched"
		}
	}
}
func (s *Service) projectCastPressResultLocked(op *supportAttempt, code uint32, p []byte, off int, hadStart, hadGo bool) {
	if code == opcode.SMSGSpellStart && !hadStart {
		if op.view.Capability == "heal" {
			s.state.ServerCastStarts++
		} else if op.view.Capability == "offense" || op.view.Capability == "interrupt" {
			s.state.ServerAssistStarts++
		}
	}
	if op.view.ServerFailureKnown {
		if b := op.buffProjection; b != nil {
			b.view.Phase = "server_rejected"
		}
		return
	}
	if code != opcode.SMSGSpellGo {
		return
	}
	if s.starterSpells.uncertainStrike == op && (op.view.Capability == "offense" || op.view.Capability == "interrupt") {
		s.starterSpells.uncertainStrike = nil
	}
	if !hadGo {
		if op.view.Capability == "heal" {
			s.state.ServerCastGo++
		} else if op.view.Capability == "offense" || op.view.Capability == "interrupt" {
			s.state.ServerAssistGo++
		}
	}
	if b := op.buffProjection; b != nil {
		b.view.ServerCastGo = true
		op.view.Phase = "waiting_buff_aura"
		s.holdCastPressEffectLocked(op)
		s.confirmCastPressBuffLocked(op)
	}
	if spellcatalog.Kind(op.view.Capability).BreaksOnDamage() {
		hits := off + 8
		if len(p) >= hits+10 && p[hits] == 1 && binary.LittleEndian.Uint64(p[hits+1:]) == op.view.TargetGuid && p[hits+9] == 0 {
			op.view.Phase = "waiting_control_aura"
			s.holdCastPressEffectLocked(op)
			s.confirmCastPressControlAuraLocked(op)
		} else {
			op.receiptScopeClosed = true
			s.finishCastPressEffectLocked(op, "server_cast_go_no_target_hit")
		}
	}
	if op.view.Capability == "stealth" {
		op.view.Phase = "waiting_self_aura"
		s.holdCastPressEffectLocked(op)
		s.confirmCastPressSelfAuraLocked(op)
	}
	if op.cleanseAura != 0 {
		op.view.Phase = "waiting_cleanse_effect"
		s.holdCastPressEffectLocked(op)
		s.confirmCleanseAttemptLocked(op)
	}
	if op.creation != nil && !op.effectDeadlineClosed {
		op.view.Phase = "waiting_created_item"
		s.holdCastPressEffectLocked(op)
	}
	if op.view.Capability == "resurrect" && op.resurrectionEffect != 0 {
		op.view.Phase = "waiting_resurrection_effect"
		op.effectTargetHit = castGoListsHit(p[off+8:], op.owner)
		if !castGoListsHit(p[off+8:], op.owner) {
			op.view.Phase = "waiting_resurrection_effect_without_patient_hit"
		}
		s.holdCastPressEffectLocked(op)
	}
	if (op.view.Capability == "heal" || op.view.Capability == "offense") && op.effectLogEligible && !op.effectDeadlineClosed {
		hits := off + 8
		if len(p) >= hits+10 && p[hits] == 1 && binary.LittleEndian.Uint64(p[hits+1:]) == op.view.TargetGuid && p[hits+9] == 0 {
			op.effectTargetHit = true
			op.view.Phase = "waiting_" + op.view.Capability + "_effect"
			s.holdCastPressEffectLocked(op)
		}
	}
}
func (s *Service) holdCastPressEffectLocked(op *supportAttempt) {
	if s.supportOp == op {
		s.state.CastPending = true
		s.pendingSpell = op.view.SpellId
		s.pendingTarget = op.view.TargetGuid
	}
}
func (s *Service) finishCastPressEffectLocked(op *supportAttempt, phase string) {
	op.view.Phase = phase
	s.castPressRevision++
	s.castPressChanged = append(s.castPressChanged, op)
	if s.supportOp == op && s.castCount == op.count && s.pendingSpell == op.view.SpellId && s.pendingTarget == op.view.TargetGuid {
		s.state.CastPending = false
		s.pendingSpell = 0
		s.pendingTarget = 0
	}
}
func (s *Service) confirmCastPressBuffLocked(op *supportAttempt) {
	b := op.buffProjection
	if b == nil || !s.castPressAuraOpenLocked(op) || op.effectAmbiguous || op.view.ServerFailureKnown || !b.view.ServerCastGo || !b.view.AuraConfirmed || b.view.Phase == "confirmed" {
		return
	}
	b.view.Phase = "confirmed"
	op.view.EffectObserved = true
	s.finishCastPressEffectLocked(op, "confirmed_aura")
	s.state.BuffsConfirmed++
	if s.buffOp == b {
		s.state.BuffReason = "server_cast_and_fresh_own_aura_confirmed"
	}
}
func (s *Service) observeCastPressAuraLocked(guid uint64, a observedBuffAura) {
	if !a.positive || a.caster != s.selfGUID || a.durationKnown && a.duration == 0 {
		return
	}
	var matches []*supportAttempt
	for _, op := range s.castPresses {
		b := op.buffProjection
		if b != nil && s.castPressAuraOpenLocked(op) && b.view.TargetGuid == guid && op.view.SpellId == a.spell && !op.view.ServerFailureKnown && !op.view.EffectObserved && op.view.Phase != "not_dispatched" && a.revision > b.baseline {
			matches = append(matches, op)
		}
	}
	if len(matches) > 1 {
		for _, op := range matches {
			op.effectAmbiguous = true
			op.buffProjection.view.Phase = "effect_ambiguous_unassigned"
		}
		s.castPressAmbiguousResults++
		return
	}
	if len(matches) == 1 {
		op := matches[0]
		if op.effectAmbiguous || op.view.CorrelationAmbiguous {
			return
		}
		b := op.buffProjection
		b.view.AuraConfirmed = true
		b.view.AuraRevision = a.revision
		s.confirmCastPressBuffLocked(op)
	}
}
func (s *Service) castPressEffectCandidatesLocked(capability string, spell uint32, target uint64) []*supportAttempt {
	var matches []*supportAttempt
	for _, op := range s.castPresses {
		effectTarget := op.view.TargetGuid
		if capability == "resurrect" {
			effectTarget = op.owner
		}
		if op.view.Capability == capability && op.view.SpellId == spell && effectTarget == target && !op.view.ServerFailureKnown && !op.effectLogConsumed && !op.effectDeadlineClosed && s.castPressBodyCurrentLocked(op) && !op.view.EffectObserved && op.view.Phase != "not_dispatched" {
			matches = append(matches, op)
		}
	}
	return matches
}
func (s *Service) castPressEffectPacketLocked(code uint32, p []byte) (bool, error) {
	if code == opcode.SMSGSpellheallog {
		target, caster, spell, effective, err := decodeHealReceipt(p)
		if err != nil {
			return true, err
		}
		if caster != s.selfGUID {
			return true, nil
		}
		matches := s.castPressEffectCandidatesLocked("heal", spell, target)
		if len(matches) != 1 {
			if len(matches) > 1 {
				s.castPressAmbiguousResults++
			}
			return true, nil
		}
		op := matches[0]
		if !op.view.ServerCastGo || !op.effectTargetHit || !op.effectLogEligible || op.view.CorrelationAmbiguous || !s.now().Before(op.until) {
			return true, nil
		}
		op.effectLogConsumed = true
		if effective > 0 {
			op.view.EffectObserved = true
			s.finishCastPressEffectLocked(op, "confirmed_heal")
		} else {
			s.finishCastPressEffectLocked(op, "server_cast_go_effect_unverified")
		}
		return true, nil
	}
	if code == opcode.SMSGSpellnonmeleedamagelog {
		caster, target, spell, damage, err := decodeSpellDamage(p)
		if err != nil {
			return false, nil
		}
		if caster != s.selfGUID {
			return false, nil
		}
		matches := s.castPressEffectCandidatesLocked("offense", spell, target)
		if len(matches) == 1 {
			op := matches[0]
			if op.view.ServerCastGo && op.effectTargetHit && op.effectLogEligible && !op.view.CorrelationAmbiguous && s.now().Before(op.until) {
				op.effectLogConsumed = true
				if damage > 0 {
					op.view.EffectObserved = true
					s.finishCastPressEffectLocked(op, "confirmed_effect")
				} else {
					s.finishCastPressEffectLocked(op, "server_cast_go_effect_unverified")
				}
			}
		} else if len(matches) > 1 {
			s.castPressAmbiguousResults++
		}
		return false, nil // existing aggregate damage observations also consume it
	}
	if code == opcode.SMSGSpelllogexecute {
		caster, n, err := readGUID(p)
		if err != nil || len(p) < n+16 {
			return false, nil
		}
		if caster != s.selfGUID {
			return false, nil
		}
		body := p[n:]
		spell := binary.LittleEndian.Uint32(body)
		patient, m, err := readGUID(body[16:])
		if err != nil || len(body) != 16+m {
			return false, nil
		}
		matches := s.castPressEffectCandidatesLocked("resurrect", spell, patient)
		if len(matches) == 0 {
			return false, nil
		}
		if len(matches) != 1 {
			s.castPressAmbiguousResults++
			return true, nil
		}
		op := matches[0]
		if !op.view.ServerCastGo || op.view.CorrelationAmbiguous || !s.now().Before(op.until) {
			return true, nil
		}
		if binary.LittleEndian.Uint32(body[4:]) != 1 || binary.LittleEndian.Uint32(body[8:]) != op.resurrectionEffect || binary.LittleEndian.Uint32(body[12:]) != 1 {
			return true, nil
		}
		op.view.EffectObserved = true
		op.effectLogConsumed = true
		s.finishCastPressEffectLocked(op, "confirmed_resurrection_offer_effect")
		s.retireResurrectionBindingLocked(op)
		return true, nil
	}
	if code == opcode.SMSGSpelldispellog {
		target, n, err := readGUID(p)
		if err != nil {
			return false, nil
		}
		caster, m, err := readGUID(p[n:])
		if err != nil || len(p) < n+m+4 || caster != s.selfGUID {
			return false, nil
		}
		spell := binary.LittleEndian.Uint32(p[n+m:])
		matches := s.castPressEffectCandidatesLocked("cleanse", spell, target)
		if len(matches) == 0 {
			return false, nil
		}
		if len(matches) != 1 {
			for _, op := range matches {
				op.effectAmbiguous = true
			}
			s.castPressAmbiguousResults++
			return true, nil
		}
		return true, s.observeCleanseAttemptLocked(matches[0], p)
	}
	return false, nil
}

// A changed application retires the watched circumstance, not the unknown
// press's transport outcome or a claim that this press removed the aura.
func (s *Service) retireCastPressControlLocked() {
	for _, op := range s.castPresses {
		if op.view.Capability == fearBreakCapability && s.castPressBodyCurrentLocked(op) && !op.view.ServerFailureKnown && op.breakAuraRevision != 0 && !op.view.EffectObserved && op.view.Phase != "observed_control_clear_effect_unverified" && s.controlBreakRetiredLocked(op.breakAuraSlot, op.breakAura) {
			s.finishCastPressEffectLocked(op, "observed_control_clear_effect_unverified")
		}
	}
}

func (s *Service) cancelMountPressLocked(ctx context.Context, r *actionsv1.DismountGroundRequest) (*actionsv1.State, error) {
	if r.GetSessionId() == "" || r.GetSelfGuid() == 0 {
		return nil, status.Error(codes.InvalidArgument, "connected caster required")
	}
	if r.SessionId != s.sessionID || r.SelfGuid != s.selfGUID || s.closed || s.session == nil {
		return nil, status.Error(codes.FailedPrecondition, "current connected caster required")
	}
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	r = proto.Clone(r).(*actionsv1.DismountGroundRequest)
	token, supplied := modcb.IncomingPolicySpell(ctx)
	if supplied && token == "" {
		return nil, status.Error(codes.InvalidArgument, "malformed press token")
	}
	if held := s.castPressTokens[token]; token != "" && held != nil {
		if held.view.Opcode != opcode.CMSGCancelMountAura {
			return nil, status.Error(codes.InvalidArgument, "same operation cannot change its packet")
		}
		return s.castPressResultLocked(held), nil
	}
	visit := uint64(0)
	if s.encounterVisit.bound {
		visit = s.encounterVisit.revision
	}
	op := &supportAttempt{view: actionsv1.SpellOperation{SpellId: r.SpellId, Capability: "dismount_ground", Phase: "waiting_for_aura", Opcode: opcode.CMSGCancelMountAura, RequestedVisitId: r.VisitId}, pressManaged: true, policySpellToken: token}
	if err := s.initializeSpellLifecycleLocked(op, false, visit); err != nil {
		return nil, err
	}
	s.registerCastPressLocked(op)
	m := s.startFollowMountLocked(r.SpellId, true)
	m.cast = op
	m.visit = visit
	m.ownDismount = r.FollowMount == nil
	if r.FollowMount != nil {
		m.revision = r.FollowMount.OwnerMountRevision
	}
	err := s.sendCastPressPacketLocked(ctx, opcode.CMSGCancelMountAura, nil)
	m.written = err == nil
	op.view.TransportWritten = err == nil
	if modcb.PacketWasNotDispatched(err) {
		m.phase = "not_dispatched"
		op.view.Phase = "not_dispatched"
		return s.castPressResultLocked(op), err
	}
	if err != nil {
		m.phase = "transport_unknown"
		op.view.Phase = "transport_unconfirmed_no_retry"
		op.view.TransportOutcomeUnknown = true
	}
	return s.castPressResultLocked(op), nil
}

// Closing an observation scope cannot establish a server effect or a failed
// write. Retain every press, original counter and transport uncertainty.
func (s *Service) castPressBodyCurrentLocked(op *supportAttempt) bool {
	return op != nil && !op.receiptScopeClosed && !s.closed && op.lifecycleSession == s.sessionID && op.lifecycleSelf == s.selfGUID && (op.view.VisitId == 0 || s.encounterVisit.bound && op.view.VisitId == s.encounterVisit.revision && op.lifecycleEncounter == s.encounterVisit)
}
func (s *Service) castPressAuraOpenLocked(op *supportAttempt) bool {
	return s.castPressBodyCurrentLocked(op) && (!op.effectDeadlineClosed && s.now().Before(op.until) || op.view.ServerCastGo && s.now().Before(op.auraUntil))
}
func (s *Service) closeCastPressObservationsLocked(code uint32, p []byte) {
	boundary := code == opcode.SMSGTransferPending && (len(p) == 4 || len(p) == 12) || (code == opcode.SMSGNewWorld || code == opcode.SMSGLoginVerifyWorld) && validEncounterWorldEntry(p)
	for _, op := range s.castPresses {
		if boundary {
			if !op.receiptScopeClosed {
				op.receiptScopeClosed = true
				op.effectDeadlineClosed = true
				if !op.view.EffectObserved && !op.view.ServerFailureKnown && !op.view.ChannelEnded {
					s.finishCastPressEffectLocked(op, "world_transfer_outcome_unconfirmed")
				}
			}
			continue
		}
		if !s.castPressBodyCurrentLocked(op) {
			op.receiptScopeClosed = true
			continue
		}
		// A late counted GO opens a separate aura window after the original
		// uncounted-effect deadline. Its pending lifecycle must end independently.
		if !op.auraUntil.IsZero() && !s.now().Before(op.auraUntil) && !op.view.EffectObserved && !op.view.ServerFailureKnown {
			switch op.view.Phase {
			case "waiting_buff_aura", "waiting_control_aura", "waiting_self_aura":
				s.finishCastPressEffectLocked(op, "outcome_unconfirmed_no_retry")
			}
		}
		switch op.view.Phase {
		case "outcome_unconfirmed_no_retry":
			op.effectDeadlineClosed = true
		}
		if !op.effectDeadlineClosed && !op.until.IsZero() && !s.now().Before(op.until) && !op.view.EffectObserved && !op.view.ServerFailureKnown && !op.view.ChannelEnded {
			op.effectDeadlineClosed = true
			// GO already proves execution; expiry of unrelated effect evidence does
			// not erase that positive fact or reopen a completed generic action.
			if !op.view.ServerCastGo || s.supportOp == op && s.state.CastPending {
				s.finishCastPressEffectLocked(op, "outcome_unconfirmed_no_retry")
			} else if strings.HasPrefix(op.view.Phase, "waiting_") {
				// A newer press already replaced this one, which is still
				// waiting for its effect evidence (an overheal leaves no heal
				// log). Its GO stays a positive fact; publish the end of the
				// window as a final phase, or Lua's ledger keeps the press
				// in flight for good (DMW 16 Dec: 256 such heals filled it).
				s.finishCastPressEffectLocked(op, "server_cast_go_effect_unverified")
			}
		}
	}
}

func (s *Service) confirmCastPressControlAuraLocked(op *supportAttempt) {
	if s.castPressAuraOpenLocked(op) && !op.effectAmbiguous && !op.view.CorrelationAmbiguous && op.view.ServerCastGo && op.controlAura.spell != 0 && (!op.controlAura.durationKnown || op.controlAura.remaining(s.now()) > 0) {
		op.view.EffectObserved = true
		s.finishCastPressEffectLocked(op, "confirmed_aura")
	}
}
func (s *Service) observeCastPressControlAuraLocked(guid uint64, updates []auraDelta, all bool) {
	if all {
		for _, op := range s.castPresses {
			if op.view.TargetGuid == guid && spellcatalog.Kind(op.view.Capability).BreaksOnDamage() {
				op.controlAura = observedBuffAura{}
			}
		}
	}
	for _, update := range updates {
		a := update.aura
		var matches []*supportAttempt
		for _, op := range s.castPresses {
			if !spellcatalog.Kind(op.view.Capability).BreaksOnDamage() || !s.castPressAuraOpenLocked(op) || op.view.ServerFailureKnown || op.view.EffectObserved || op.view.TargetGuid != guid {
				continue
			}
			if !all && update.slot == op.controlSlot {
				op.controlAura = observedBuffAura{}
			}
			if a.spell == op.view.SpellId && a.caster == s.selfGUID && a.negative && (!a.durationKnown || a.duration > 0) {
				matches = append(matches, op)
			}
		}
		if len(matches) > 1 {
			for _, op := range matches {
				op.effectAmbiguous = true
			}
			s.castPressAmbiguousResults++
		} else if len(matches) == 1 {
			op := matches[0]
			a.at = s.now()
			op.controlAura, op.controlSlot = a, update.slot
			s.confirmCastPressControlAuraLocked(op)
		}
	}
}
func (s *Service) confirmCastPressSelfAuraLocked(op *supportAttempt) {
	if s.castPressAuraOpenLocked(op) && !op.effectAmbiguous && !op.view.CorrelationAmbiguous && !op.view.ServerFailureKnown && op.view.ServerCastGo && op.selfAura.spell == op.view.SpellId && (!op.selfAura.durationKnown || op.selfAura.remaining(s.now()) > 0) {
		op.view.EffectObserved = true
		s.finishCastPressEffectLocked(op, "confirmed_aura")
		s.confirmStarterSelfCastLocked(op)
	}
}
func (s *Service) observeCastPressSelfAuraLocked(guid uint64, a observedBuffAura) {
	if !a.positive || a.caster != s.selfGUID || a.durationKnown && a.duration == 0 {
		return
	}
	var matches []*supportAttempt
	for _, op := range s.castPresses {
		if op.view.Capability == "stealth" && s.castPressAuraOpenLocked(op) && !op.view.ServerFailureKnown && !op.view.EffectObserved && op.view.TargetGuid == guid && op.view.SpellId == a.spell {
			matches = append(matches, op)
		}
	}
	if len(matches) > 1 {
		for _, op := range matches {
			op.effectAmbiguous = true
		}
		s.castPressAmbiguousResults++
	} else if len(matches) == 1 {
		op := matches[0]
		op.selfAura = a
		s.confirmCastPressSelfAuraLocked(op)
	}
}

// retireResurrectionBindingLocked ends the death binding when this press has
// resolved (a rejection or its confirmed offer) and no other press on the
// same death is still open; that other press's own later log still needs it.
func (s *Service) retireResurrectionBindingLocked(rejected *supportAttempt) {
	if rejected.view.Capability != "resurrect" || rejected.owner == 0 {
		return
	}
	for _, other := range s.castPresses {
		if other != rejected && other.view.Capability == "resurrect" && other.owner == rejected.owner && !other.view.ServerFailureKnown && !other.view.EffectObserved && other.view.Phase != "not_dispatched" {
			return
		}
	}
	delete(s.resurrectionBindings, rejected.owner)
}
