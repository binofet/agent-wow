package buddyactions

import (
	"context"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/spellcatalog"
	"math"
)

const starterWeaponSelection = "weapon_strike"

// These are checks on one exact selected rank, never an ability comparison.
// Named tasks retain their own authority instead of borrowing ordinary combat's
// custody (which deliberately excludes both Practice and Fargodeep).
func (s *Service) starterWeaponMechanicsLocked(w *worldv1.SnapshotResponse, target *worldv1.CreatureState, point position, rank spellcatalog.Spell) bool {
	self := w.GetSelf()
	return s.starterNamedOffenseAvailableLocked(w, target) && observedWeaponCaster(self) &&
		instantWeaponStrike(rank) && s.offenseRankReadyLocked(self, rank) && s.strikeTargetReady(target.GetGuid(), rank) &&
		offenseLineInRange(s.pos, point, rank) && (!rank.Behind || behindEnemy(s.pos, point))
}

// Practice has no party prerequisite. Recheck its existing solo mission
// authority after policy/STOP/facing callbacks, including the witnessed fight
// that it is already finishing after its quest or level goal changes.
func (s *Service) practiceWeaponAuthorityLocked(ctx context.Context, targetGUID uint64) (*worldv1.SnapshotResponse, *worldv1.CreatureState, position, bool) {
	return s.practiceOffenseAuthorityLocked(ctx, targetGUID, "melee")
}

func (s *Service) practiceOffenseAuthorityLocked(ctx context.Context, targetGUID uint64, requiredCombat string) (*worldv1.SnapshotResponse, *worldv1.CreatureState, position, bool) {
	until := s.practiceUntil
	current := func() bool {
		return ctx.Err() == nil && s.state.Practicing && s.practicePullStarted && targetGUID == s.practiceTarget &&
			s.practiceUntil == until && s.now().Before(until) && !s.closed && !s.clientControlLost && !s.clientControlRestoring &&
			s.state.InteractionOwner == "" && !s.state.MotionUnconfirmed && !s.recovery.state.Active
	}
	return s.practiceTaskObservationsLocked(ctx, targetGUID, current, requiredCombat)
}

func (s *Service) practiceTaskObservationsLocked(ctx context.Context, targetGUID uint64, current func() bool, requiredCombat string) (*worldv1.SnapshotResponse, *worldv1.CreatureState, position, bool) {
	if !current() {
		return nil, nil, position{}, false
	}
	before, revision, mapID := s.pos, s.positionRevision, s.posMap
	w, err := s.snapshot(ctx, targetGUID)
	if err != nil || !current() || safePracticeCharacter(w, s.selfGUID) != "" || !s.refreshPositionLocked(w) ||
		s.positionRevision != revision || s.posMap != mapID || distance(before, s.pos) > .05 {
		return nil, nil, position{}, false
	}
	self, target := w.Self, practiceTargetObservation(w, targetGUID)
	point, known, _ := creaturePosition(target)
	if !self.ClassKnown || !self.LevelKnown || !self.HealthKnown || !self.PowerKnown ||
		!northshire(playerPosition(self)) || !northshire(s.pos) || !known || !northshire(point) ||
		!self.SpeedsKnown || math.Abs(float64(self.RunSpeed)-7) > .01 ||
		!practiceCreatureAvailable(target, self.MapId) || !exactOffenseTarget(w, target, targetGUID, nil) || len(w.NearbyCreatures) > 32 ||
		target.AttackVictimKnown && target.AttackVictimGuid != s.selfGUID || target.DynamicFlags&4 != 0 && target.DynamicFlags&8 == 0 ||
		s.failedAssistTarget == targetGUID {
		return nil, nil, position{}, false
	}
	profile := s.practiceClassProfileLocked(ctx, w)
	if !profile.Available || profile.Scenario != "northshire" || self.PowerType != profile.PowerType || requiredCombat != "" && profile.Combat != requiredCombat {
		return nil, nil, position{}, false
	}
	if profile.Combat == "melee" {
		if !self.BaseAttackTimeKnown || !self.CombatReachKnown || !target.CombatReachKnown ||
			!s.state.KnownAutoAttack || !s.weaponReady(self) || self.UnitFlags&(0x20000|0x200000) != 0 {
			return nil, nil, position{}, false
		}
	} else if self.UnitFlags&0x2000 != 0 {
		return nil, nil, position{}, false
	}
	// The same accepted lifecycle owns goal continuation before movement and
	// offense. Rechecking legality must not reinstall a compiled quest/XP rule.
	lifecycle, fresh, valid := s.practiceLifecycleDecisionLocked(ctx, w, "tick")
	if !valid || !current() || lifecycle.kind != "continue" || lifecycle.target != targetGUID {
		return nil, nil, position{}, false
	}
	w = fresh
	target = practiceTargetObservation(w, targetGUID)
	point, known, _ = creaturePosition(target)
	if !known {
		return nil, nil, position{}, false
	}
	return w, target, point, current()
}

func (s *Service) castStarterWeaponLocked(ctx context.Context, rank spellcatalog.Spell, target uint64) bool {
	return s.writeStarterNamedOffenseLocked(ctx, rank, target)
}

// Execute one exact rank after the caller's final policy and native admission.
// Both named attack paths borrow this same bounded receipt and uncertainty hold.
func (s *Service) writeStarterNamedOffenseLocked(ctx context.Context, rank spellcatalog.Spell, target uint64) bool {
	var entered *supportAttempt
	out, err := s.typedSpellPressLocked(ctx, s.sessionID, s.selfGUID, rank.ID, target, offenseCapability, func(op *supportAttempt) { entered = op; op.owner = target; s.state.AssistAttempts++ })
	s.rememberStarterPressLocked(entered)
	return err == nil && out != nil
}
