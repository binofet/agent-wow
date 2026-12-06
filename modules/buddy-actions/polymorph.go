package buddyactions

import (
	"context"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/spellcatalog"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Polymorph executes one exact caller-selected spell. Legacy intents and
// positioning enter the attached Lua policy through the host RPC adapter.
func (s *Service) Polymorph(ctx context.Context, r *actionsv1.PolymorphRequest) (*actionsv1.State, error) {
	return s.castCrowdControl(ctx, r.GetSessionId(), r.GetSpellId(), r.GetTargetGuid(), spellcatalog.Polymorph, 8, r.GetApproach(), r.GetCancel())
}

func (s *Service) Sap(ctx context.Context, r *actionsv1.SapRequest) (*actionsv1.State, error) {
	return s.castCrowdControl(ctx, r.GetSessionId(), r.GetSpellId(), r.GetTargetGuid(), spellcatalog.Sap, 4, r.GetApproach(), r.GetCancel())
}

func (s *Service) castCrowdControl(ctx context.Context, session string, rank uint32, target uint64, kind spellcatalog.Kind, class uint32, approach, cancel bool) (*actionsv1.State, error) {
	if approach || cancel {
		return nil, status.Error(codes.InvalidArgument, "a spell press does not encode movement or cancellation; use the explicit Lua movement/cancel command")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.typedSpellPressLocked(ctx, session, s.selfGUID, rank, target, string(kind), nil)
}

func (s *Service) crowdControlIdleLocked() bool {
	return !s.closed && !s.state.CastPending && !s.state.Moving && !s.state.MotionUnconfirmed &&
		!s.state.AutoAttacking && !s.state.AutoAttackRequested && !s.state.AutoAttackUnconfirmed && s.autoTarget == 0 && !s.autoStopping &&
		s.state.InteractionOwner == "" && !s.state.Practicing && !s.fargodeep.active && !s.state.Traveling && !s.recovery.state.Active &&
		!s.now().Before(s.nextHeal) && !s.now().Before(s.nextAssist)
}

func (s *Service) pendingCrowdControlLocked() *supportAttempt {
	op := s.supportOp
	if op != nil && spellcatalog.Kind(op.view.Capability).BreaksOnDamage() && op.view.Phase == "waiting_server" &&
		s.state.CastPending && s.pendingSpell == op.view.SpellId && s.pendingTarget == op.view.TargetGuid && s.castCount == op.count {
		return op
	}
	return nil
}

func (s *Service) finishCrowdControlLocked(phase string) {
	if op := s.pendingCrowdControlLocked(); op != nil {
		op.view.Phase = phase
		s.pendingSpell, s.pendingTarget, s.state.CastPending = 0, 0, false
	}
}

func (s *Service) expireCrowdControlLocked() {
	if op := s.pendingCrowdControlLocked(); op != nil && !s.now().Before(op.until) {
		phase := "outcome_unconfirmed_no_retry"
		if op.view.ServerCastGo {
			phase = "server_cast_go_effect_unverified"
		}
		s.finishCrowdControlLocked(phase)
	}
}

func (s *Service) confirmCrowdControlLocked() {
	if op := s.pendingCrowdControlLocked(); op != nil && op.view.ServerCastGo &&
		op.controlAura.spell != 0 && (!op.controlAura.durationKnown || op.controlAura.remaining(s.now()) > 0) {
		op.view.EffectObserved = true
		s.finishCrowdControlLocked("confirmed_aura")
	}
}

func (s *Service) crowdControlAuraLocked(guid uint64, updates []auraDelta, all bool) {
	op := s.pendingCrowdControlLocked()
	if op == nil || op.view.TargetGuid != guid {
		return
	}
	// A full snapshot can invalidate a candidate, but never prove a fresh
	// application. Only a delta after dispatch may create the candidate.
	if all {
		op.controlAura = observedBuffAura{}
		return
	}
	for _, update := range updates {
		a := update.aura
		if update.slot == op.controlSlot {
			op.controlAura = observedBuffAura{}
		}
		if a.spell == op.view.SpellId && a.caster == s.selfGUID && a.negative && (!a.durationKnown || a.duration > 0) {
			a.at = s.now()
			op.controlAura, op.controlSlot = a, update.slot
		}
	}
	s.confirmCrowdControlLocked()
}
