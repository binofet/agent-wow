package buddyactions

import (
	"context"
	"encoding/binary"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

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
	if op.view.Capability == "stealth" && op.view.EffectObserved {
		op.view.Phase = "confirmed_aura"
		s.confirmStarterSelfCastLocked(op)
	}
	if op.cleanseAura != 0 {
		op.view.Phase = "waiting_cleanse_effect"
		s.holdCastPressEffectLocked(op)
		s.confirmCleanseAttemptLocked(op)
	}
	if op.creation != nil {
		op.view.Phase = "waiting_created_item"
		s.holdCastPressEffectLocked(op)
	}
	if op.view.Capability == "resurrect" && op.resurrectionEffect != 0 {
		op.view.Phase = "waiting_resurrection_effect"
		if !castGoListsHit(p[off+8:], op.owner) {
			op.view.Phase = "server_cast_go_without_patient_hit"
		}
		if op.view.Phase == "waiting_resurrection_effect" {
			s.holdCastPressEffectLocked(op)
		}
	}
	if (op.view.Capability == "heal" || op.view.Capability == "offense") && op.effectLogEligible {
		hits := off + 8
		if len(p) >= hits+10 && p[hits] == 1 && binary.LittleEndian.Uint64(p[hits+1:]) == op.view.TargetGuid && p[hits+9] == 0 {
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
	if b == nil || op.receiptScopeClosed || op.effectAmbiguous || op.view.ServerFailureKnown || !b.view.ServerCastGo || !b.view.AuraConfirmed || b.view.Phase == "confirmed" {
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
		if b != nil && !op.receiptScopeClosed && b.view.TargetGuid == guid && op.view.SpellId == a.spell && !op.view.ServerFailureKnown && !op.view.EffectObserved && op.view.Phase != "not_dispatched" && a.revision > b.baseline {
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
		if op.view.Capability == capability && op.view.SpellId == spell && effectTarget == target && !op.view.ServerFailureKnown && !op.effectLogConsumed && !op.receiptScopeClosed && !op.view.EffectObserved && op.view.Phase != "not_dispatched" {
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
		if !op.view.ServerCastGo || !op.effectLogEligible || op.view.CorrelationAmbiguous || !s.now().Before(op.until) {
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
			if op.view.ServerCastGo && op.effectLogEligible && !op.view.CorrelationAmbiguous && s.now().Before(op.until) {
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
		delete(s.resurrectionBindings, op.owner)
		s.finishCastPressEffectLocked(op, "confirmed_resurrection_offer_effect")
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
		if op.view.Capability == fearBreakCapability && !op.view.ServerFailureKnown && op.breakAuraRevision != 0 && !op.view.EffectObserved && op.view.Phase != "observed_control_clear_effect_unverified" && s.controlBreakRetiredLocked(op.breakAuraSlot, op.breakAura) {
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
func (s *Service) closeCastPressObservationsLocked(code uint32, p []byte) {
	boundary := code == opcode.SMSGTransferPending && (len(p) == 4 || len(p) == 12) || (code == opcode.SMSGNewWorld || code == opcode.SMSGLoginVerifyWorld) && validEncounterWorldEntry(p)
	for _, op := range s.castPresses {
		switch op.view.Phase {
		case "outcome_unconfirmed_no_retry", "world_transfer_outcome_unconfirmed", "map_changed_outcome_unconfirmed", "logout_outcome_unconfirmed", "target_lost_outcome_unconfirmed":
			op.receiptScopeClosed = true
		}
		if op.receiptScopeClosed || op.view.EffectObserved || op.view.ServerFailureKnown || op.view.ChannelEnded || op.until.IsZero() {
			continue
		}
		phase := ""
		if boundary {
			phase = "world_transfer_outcome_unconfirmed"
		} else if !s.now().Before(op.until) {
			phase = "outcome_unconfirmed_no_retry"
		}
		if phase != "" {
			op.receiptScopeClosed = true
			s.finishCastPressEffectLocked(op, phase)
		}
	}
}

func (s *Service) confirmCastPressControlAuraLocked(op *supportAttempt) {
	if !op.receiptScopeClosed && !op.effectAmbiguous && !op.view.CorrelationAmbiguous && op.view.ServerCastGo && op.controlAura.spell != 0 && (!op.controlAura.durationKnown || op.controlAura.remaining(s.now()) > 0) {
		op.view.EffectObserved = true
		s.finishCastPressEffectLocked(op, "confirmed_aura")
	}
}
func (s *Service) observeCastPressControlAuraLocked(guid uint64, updates []auraDelta, all bool) {
	for _, update := range updates {
		a := update.aura
		var matches []*supportAttempt
		for _, op := range s.castPresses {
			if !spellcatalog.Kind(op.view.Capability).BreaksOnDamage() || op.receiptScopeClosed || op.view.ServerFailureKnown || op.view.EffectObserved || op.view.TargetGuid != guid {
				continue
			}
			if all || update.slot == op.controlSlot {
				op.controlAura = observedBuffAura{}
			}
			if !all && a.spell == op.view.SpellId && a.caster == s.selfGUID && a.negative && (!a.durationKnown || a.duration > 0) {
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
