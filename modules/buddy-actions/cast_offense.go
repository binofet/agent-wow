package buddyactions

import (
	"context"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/channelstate"
	"github.com/agent-wow/agent-wow/pkg/spellcatalog"
	"math"
)

const offenseCapability = "offense"

// CastOffense executes one selected damage spell or instant weapon strike.
// It never selects a target/rank or starts/stops an attack controller.
func (s *Service) CastOffense(ctx context.Context, r *actionsv1.CastOffenseRequest) (*actionsv1.State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.typedSpellPressLocked(ctx, r.GetSessionId(), r.GetSelfGuid(), r.GetSpellId(), r.GetTargetGuid(), offenseCapability, func(op *supportAttempt) { s.state.AssistAttempts++ })
}

func (s *Service) offenseCustodyAvailableLocked() bool {
	return !s.closed && !s.clientControlLost && !s.clientControlRestoring &&
		!s.state.CastPending && !s.state.Moving && !s.state.Traveling && !s.state.MotionUnconfirmed &&
		!s.state.AutoAttackUnconfirmed && !s.state.AutoAttackRequested && !s.state.AutoAttacking &&
		s.autoTarget == 0 && !s.autoStopping && s.state.InteractionOwner == "" && !s.state.Practicing &&
		!s.fargodeep.active && !s.recovery.state.Active &&
		!s.now().Before(s.nextAssist) && !s.now().Before(s.nextHeal)
}

func observedOffenseCaster(self *worldv1.PlayerState) bool {
	return self != nil && self.ClassKnown && self.ClassId != 0 && self.MovementFlags&0xff == 0 &&
		self.UnitFlags&0x2000 == 0 && channelstate.Idle(self)
}

func (s *Service) offenseRankSupportedLocked(spell spellcatalog.Spell) bool {
	kind := spell.Capability().Kind
	return s.spellbookKnown && spell.ID != 0 && s.knownSpells[spell.ID] &&
		(kind == spellcatalog.Damage || instantWeaponStrike(spell)) &&
		spell.TargetMask&^uint32(2) == 0 && (instantWeaponStrike(spell) || !spell.Behind) && spell.Facing&^uint32(1) == 0
}

// offenseRankReadyLocked checks only the selected rank and current caster
// mechanics. The caller retains responsibility for custody and target gates.
func (s *Service) offenseRankReadyLocked(self *worldv1.PlayerState, spell spellcatalog.Spell) bool {
	return s.offenseRankSupportedLocked(spell) && self != nil && self.PowerKnown && int32(self.PowerType) == spell.Power &&
		!s.spellOnCooldownLocked(spell) && casterRequirementsObserved(spell, self) &&
		uint64(self.Power) >= s.offenseSpellCost(spell, self) && (!instantWeaponStrike(spell) ||
		s.strikeWeaponReady(self, spell) && (spell.Attrs[0]&0x20000 == 0 || s.stealthedLocked()))
}

func exactOffenseTarget(w *worldv1.SnapshotResponse, c *worldv1.CreatureState, target uint64, _ map[uint64]bool) bool {
	if c == nil || c.Guid != target || !c.Present || !c.MapKnown || c.MapId != w.Self.MapId ||
		!c.AliveKnown || !c.Alive || !c.HealthKnown || c.Health == 0 || c.MaxHealth == 0 || c.Health > c.MaxHealth ||
		!c.UnitFlagsKnown || c.UnitFlags&(0x2|0x80|0x100|0x10000|0x2000000|0x80000000) != 0 ||
		c.UnitFlags_2&1 != 0 || c.DynamicFlags&0x20 != 0 {
		return false
	}
	// Who to fight is the caller's policy. A dead former victim, an idle
	// creature, or a temporarily missing party feed does not make a legal
	// selected attack impossible. The realm still validates faction rules.
	return true
}

func offenseLineInRange(from, to position, spell spellcatalog.Spell) bool {
	d := distance(from, to)
	if !(d >= spell.MinHostile && d <= spell.MaxHostile) {
		return false
	}
	dx, dy := float64(to.x-from.x), float64(to.y-from.y)
	return spell.Facing == 0 || dx == 0 && dy == 0 ||
		math.Abs(math.Remainder(math.Atan2(dy, dx)-float64(from.o), 2*math.Pi)) <= math.Pi/2
}

func directOffenseLog(spell spellcatalog.Spell) bool {
	direct := 0
	for _, effect := range spell.Effects {
		if effect.A != 6 || effect.B != 0 || effect.Chain > 1 || effect.Radius != 0 || effect.Trigger != 0 {
			return false
		}
		if effect.Kind == 2 && effect.Aura == 0 && effect.PeriodMs == 0 {
			direct++
		}
	}
	return direct == 1
}

// The ordinary damage log lacks a cast count. An exact matching GO has
// already bound this single direct effect to its own current cast reservation.
func (s *Service) observeOffenseDamageLocked(target uint64, spell, damage uint32) {
	op := s.pendingExplicitCastLocked()
	if op == nil || op.view.Capability != offenseCapability || !op.view.ServerCastGo ||
		!op.effectLogEligible || op.view.TargetGuid != target || op.view.SpellId != spell {
		return
	}
	if damage == 0 {
		s.endExplicitCastLocked("server_cast_go_effect_unverified")
		return
	}
	op.view.EffectObserved = true
	s.endExplicitCastLocked("confirmed_effect")
	s.state.Reason = "server_damage_effect_confirmed"
}
