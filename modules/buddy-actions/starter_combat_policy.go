package buddyactions

// Named-task transport and exact native admission. Fargodeep spell selection
// reads the shared Lua selectors; ordinary encounter combat has its own writer.
import (
	"context"
	"encoding/binary"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/spellcatalog"
	"math"
	"time"
)

func (s *Service) starterAssistObservedTargetLocked(ctx context.Context, w *worldv1.SnapshotResponse, target *worldv1.CreatureState) bool {
	if target == nil {
		s.state.Reason = "Lua target identity unavailable"
		return false
	}
	point, _, _ := creaturePosition(target)
	selected := s.starterSpellDecisionLocked(ctx, w, target, point)
	if !s.starterFargodeepCommandCurrentLocked(ctx) {
		return false
	}
	if !selected.valid {
		s.state.Reason = s.starterSpells.failure()
		return false
	}
	switch selected.kind {
	case "cast":
		return s.castStarterOffenseLocked(ctx, selected.spell.ID, target.Guid, 0)
	case "cast_self":
		return s.castStarterSelfLocked(ctx, w, target.Guid, selected)
	case "melee":
		return s.starterRogueAssistLocked(ctx, w, target, point)
	default:
		s.state.Reason = "Lua selected waiting"
		return false
	}
}

func (s *Service) castStarterOffenseLocked(ctx context.Context, spell uint32, target uint64, throttle time.Duration) bool {
	var entered *supportAttempt
	out, err := s.typedSpellPressLocked(ctx, s.sessionID, s.selfGUID, spell, target, offenseCapability, func(op *supportAttempt) { entered = op; op.owner = target; s.state.AssistAttempts++ })
	s.rememberStarterPressLocked(entered)
	return err == nil && out != nil
}

func (s *Service) starterRogueAssistLocked(ctx context.Context, w *worldv1.SnapshotResponse, target *worldv1.CreatureState, targetPosition position) bool {
	if s.blockProtectedOffenseLocked(ctx, target.Guid) {
		return false
	}
	self := w.Self
	if !s.state.KnownAutoAttack {
		s.state.Reason = "auto_attack_not_in_known_spells"
		s.stopAutoAttackLocked(ctx)
		return false
	}
	if self.UnitFlags&(0x20000|0x200000) != 0 {
		s.state.Reason = "rogue_pacified_or_disarmed"
		s.stopAutoAttackLocked(ctx)
		return false
	}
	if !s.weaponReady(self) {
		s.stopAutoAttackLocked(ctx)
		s.requestWeaponLocked(ctx, self)
		s.state.Reason = "mainhand_weapon_not_verified"
		return false
	}
	if !self.BaseAttackTimeKnown || !self.CombatReachKnown || !target.CombatReachKnown {
		s.state.Reason = "melee_range_or_attack_time_unknown"
		s.stopAutoAttackLocked(ctx)
		return false
	}
	if s.autoStopping || s.state.AutoAttackUnconfirmed {
		s.state.Reason = "auto_attack_stop_waiting_for_server"
		return true
	}
	gameRange := math.Max(5, float64(self.CombatReach+target.CombatReach)+4.0/3.0)
	d := distance(s.pos, targetPosition)
	if d > gameRange-0.5 {
		if op := s.supportOp; op != nil && op.owner != 0 && op.view.TargetGuid == s.selfGUID && op.view.Capability == string(spellcatalog.Stealth) &&
			(op.view.Phase == "waiting_server" || s.now().Before(op.until) && op.view.ServerCastGo) {
			return true
		}
		decision := s.starterWeaponDecisionLocked(ctx, w, target, targetPosition)
		if !decision.valid || decision.kind == "wait" {
			s.state.Reason = s.starterSpells.failure()
			return true
		}
		if decision.kind == "cast_self" {
			return s.castStarterSelfLocked(ctx, w, target.Guid, decision)
		}
		if !s.stopAutoAttackLocked(ctx) {
			return true
		}
		return s.starterApproachMeleeLocked(ctx, w, targetPosition, d, math.Min(3.5, gameRange-0.75))
	}
	if !s.stopLocked(ctx) {
		s.state.Reason = "movement_stop_unconfirmed_assist_aborted"
		return true
	}
	if s.autoTarget != 0 && s.autoTarget != target.Guid {
		s.stopAutoAttackLocked(ctx)
		return true
	}
	if !s.faceEnemyLocked(ctx, targetPosition) {
		return true
	}
	if s.failedAssistTarget == target.Guid {
		s.state.Reason = "starter_target_failed_no_retry"
		s.stopAutoAttackLocked(ctx)
		return true
	}
	decision := s.starterWeaponDecisionLocked(ctx, w, target, targetPosition)
	if !s.starterFargodeepCommandCurrentLocked(ctx) {
		return false
	}
	if !decision.valid || decision.kind == "wait" {
		s.state.Reason = s.starterSpells.failure()
		return true
	}
	if decision.kind == "cast" && decision.spell.Attrs[0]&0x20000 != 0 {
		s.castStarterOffenseLocked(ctx, decision.spell.ID, target.Guid, time.Second)
		return true
	}
	if s.autoTarget == 0 {
		// A pure selection callback may have changed the solo mission facts.
		if s.state.Practicing {
			if _, _, _, valid := s.practiceWeaponAuthorityLocked(ctx, target.Guid); !valid {
				s.state.Reason = "starter_strike_mission_observations_changed"
				return false
			}
		}
		if s.blockProtectedOffenseLocked(ctx, target.Guid) {
			return false
		}
		s.autoTarget = target.Guid
		s.state.AutoAttackRequested = true
		if !s.sendLocked(ctx, opcode.CMSGAttackswing, binary.LittleEndian.AppendUint64(nil, target.Guid)) {
			s.state.AutoAttackUnconfirmed = true
			return true
		}
	}
	if s.state.CastPending || s.now().Before(s.nextAssist) || s.now().Before(s.nextHeal) {
		s.state.Reason = "rogue_auto_attack_gcd_wait"
		return true
	}
	if decision.kind == "cast" {
		s.castStarterOffenseLocked(ctx, decision.spell.ID, target.Guid, time.Second)
	} else {
		s.state.Reason = "rogue_auto_attack_only"
	}
	return true
}

// This is bounded assistance to an already hostile engaged target, never an
// autonomous pull or a general navigator. Normal server range checks still run.

func (s *Service) starterApproachMeleeLocked(ctx context.Context, w *worldv1.SnapshotResponse, target position, d, stopDistance float64) bool {
	{
		if d > 35 || math.Abs(float64(target.z-s.pos.z)) > 12 || observedRunSpeed(w.Self) == 0 {
			s.state.Reason = "rogue_target_outside_bounded_ground_approach"
			s.stopLocked(ctx)
			return false
		}
		if elapsed := s.now().Sub(s.lastStep); elapsed < 0 || elapsed > 600*time.Millisecond {
			s.stopLocked(ctx)
			s.state.Reason = "rogue_approach_tick_late"
			return true
		}
		// A separate verified route survives the ordinary formation-cache reset
		// after combat ticks. Failed navigation never falls through to a line.
		s.followNav, s.meleeNav = s.meleeNav, s.followNav
		defer func() { s.followNav, s.meleeNav = s.meleeNav, s.followNav }()
		if s.followFormationStepLocked(ctx, target, stopDistance) {
			s.state.Reason = "rogue_approaching_engaged_target_nav"
		}
		return true
	}
}

func (s *Service) starterSelfSpellAvailableLocked(w *worldv1.SnapshotResponse) bool {
	self := w.GetSelf()
	return s.starterSpells.uncertainStrike == nil && s.state.Practicing && !s.fargodeep.active &&
		safeSelfCombat(w, s.selfGUID) == "" && self.ClassKnown && self.UnitFlagsKnown &&
		self.UnitFlags&0x80000 == 0 && s.autoTarget == 0 && !s.state.CastPending &&
		!s.state.AutoAttackUnconfirmed && !s.stealthedLocked()
}

func (s *Service) starterSelfCastBodyCurrentLocked(op *supportAttempt) bool {
	b := op.starterBinding
	return b != nil && b.session == s.sessionID && b.self == s.selfGUID && op.view.TargetGuid == b.self &&
		b.visit == s.lastWorld.GetVisitRevision() && b.encounter == s.encounterVisit
}

func (s *Service) confirmStarterSelfCastLocked(op *supportAttempt) {
	if op != nil && op == s.starterSpells.uncertainStrike && op.view.Capability == string(spellcatalog.Stealth) &&
		op.view.ServerCastGo && op.view.EffectObserved && s.starterSelfCastBodyCurrentLocked(op) {
		op.view.Phase = "confirmed_aura"
		s.starterSpells.uncertainStrike = nil
	}
}

// Execute the exact self-targeted rank selected by the same accepted weapon
// policy. STOP and subsequent callbacks cannot retain an old task or choice.
func (s *Service) castStarterSelfLocked(ctx context.Context, w *worldv1.SnapshotResponse, target uint64, chosen starterSpellDecision) bool {
	capability := selfCastCapability
	if chosen.spell.Capability().Kind == spellcatalog.Stealth {
		capability = string(spellcatalog.Stealth)
	}
	var entered *supportAttempt
	out, err := s.typedSpellPressLocked(ctx, s.sessionID, s.selfGUID, chosen.spell.ID, s.selfGUID, capability, func(op *supportAttempt) {
		entered = op
		op.owner = target
		binding := s.practiceLifecycleBindingLocked(w)
		op.starterBinding = &binding
		op.view.VisitId = binding.visit
	})
	s.rememberStarterPressLocked(entered)
	return err == nil && out != nil
}
