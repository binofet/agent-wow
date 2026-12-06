package buddyactions

import (
	"context"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/spellcatalog"
)

func (s *Service) starterNamedOffenseAvailableLocked(w *worldv1.SnapshotResponse, target *worldv1.CreatureState) bool {
	return s.starterSpells.uncertainStrike == nil && !s.closed && !s.clientControlLost && !s.clientControlRestoring &&
		safeSelfCombat(w, s.selfGUID) == "" && !s.state.CastPending && !s.state.Moving && !s.state.Traveling &&
		!s.state.MotionUnconfirmed && !s.autoStopping && !s.state.AutoAttackUnconfirmed && s.state.InteractionOwner == "" &&
		!s.recovery.state.Active && !s.now().Before(s.nextAssist) && !s.now().Before(s.nextHeal) &&
		s.failedAssistTarget != target.GetGuid() && !s.targetProtection.blocks(target.GetGuid(), s.now()) &&
		exactOffenseTarget(w, target, target.GetGuid(), nil)
}

func (s *Service) practiceCasterMechanicsLocked(w *worldv1.SnapshotResponse, target *worldv1.CreatureState, point position, rank spellcatalog.Spell) bool {
	self := w.GetSelf()
	return s.starterNamedOffenseAvailableLocked(w, target) &&
		observedOffenseCaster(self) && rank.Capability().Kind == spellcatalog.Damage &&
		s.offenseRankReadyLocked(self, rank) && offenseLineInRange(s.pos, point, rank)
}

// Northshire's already selected wolf and verified approach remain mission
// authority. The existing shared Lua policy supplies the only spell choice.
func (s *Service) starterPracticeCasterLocked(ctx context.Context, w *worldv1.SnapshotResponse, target *worldv1.CreatureState, point position) bool {
	// This binding identifies the still-owned task, not gameplay readiness.
	// A real owner stop or expiry during Lua evaluation cancels that task's
	// command; changes in mana, cooldown, pose, or cast state do not.
	binding := s.practiceLifecycleBindingLocked(w)
	selected := s.starterSpellDecisionLocked(ctx, w, target, point)
	if !s.starterTaskCommandCurrentLocked(ctx, binding) {
		return false
	}
	if !selected.valid {
		s.state.Reason = s.starterSpells.failure()
		return false
	}
	if selected.kind == "cast_self" {
		return s.castStarterSelfLocked(ctx, w, target.GetGuid(), selected)
	}
	if selected.kind != "cast" {
		s.state.Reason = "Lua selected waiting"
		return false
	}
	return s.writeStarterNamedOffenseLocked(ctx, selected.spell, target.GetGuid())
}
