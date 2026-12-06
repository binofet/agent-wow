package buddyactions

import (
	"context"
	"encoding/binary"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/channelstate"
	"github.com/agent-wow/agent-wow/pkg/gamecatalog"
	"github.com/agent-wow/agent-wow/pkg/spellcatalog"
	"sort"
)

const (
	fearBreakCapability = "fear_break"
	fearAura            = 7
	fleeingUnitFlag     = 0x00800000
	pvpBreakSpell       = 42292
	humanBreakSpell     = 59752
)

func (s *Service) isObservedFearLocked(a observedBuffAura) bool {
	if a.spell == 0 || !a.negative || a.durationKnown && a.remaining(s.now()) == 0 {
		return false
	}
	if s.spellData == nil {
		s.spellData = spellcatalog.Default()
	}
	r, ok := s.spellData.Lookup(a.spell)
	if !ok {
		return false
	}
	for _, e := range r.Effects {
		if e.Kind == 6 && e.Aura == fearAura {
			return true
		}
	}
	return false
}

func fearBreakSpell(spell spellcatalog.Spell) bool {
	const purgesImmuneAuras = 0x8000
	if !spell.TimingKnown || spell.CastMs != 0 || spell.Cost != 0 || spell.CostPerLevel != 0 || spell.CostPercent != 0 || spell.PerSecond != 0 ||
		spell.Stances != 0 || spell.ItemClass != -1 || spell.Attrs[0]&0x40 != 0 || spell.Attrs[1]&purgesImmuneAuras == 0 {
		return false
	}
	for _, e := range spell.Effects {
		if e.Kind == 6 && e.A == 1 && e.B == 0 && e.Aura == 77 && (e.Misc == 5 || (spell.ID == humanBreakSpell || spell.ID == pvpBreakSpell) && e.Misc == 1) {
			return true
		}
	}
	return false
}

func observedFearBreakItem(item *worldv1.EquipmentSlotState) bool {
	return item != nil && (item.GetSlot() == 12 || item.GetSlot() == 13) && item.GetSlotKnown() && item.GetMetadataKnown() &&
		item.GetItemGuid()>>48 == 0x4000 && item.GetStackCount() == 1 && gamecatalog.TrinketHasUseSpell(item.GetEntry(), pvpBreakSpell)
}

// Instant self-targeted control breaks need no movement preparation, even
// while fear gives movement to the server. Other live casts/channels retain
// custody. Unknown movement is not falsely reconciled by a self cast.
func (s *Service) controlBreakCasterLocked(w *worldv1.SnapshotResponse) bool {
	self := w.GetSelf()
	return !s.closed && !s.bodyMoving && !s.state.CastPending &&
		self.GetGuid() == s.selfGUID && self.GetPresent() && self.GetAliveKnown() && self.GetAlive() &&
		self.GetHealthKnown() && self.GetHealth() > 0 && self.GetUnitFlagsKnown() && self.GetUnitFlags()&fleeingUnitFlag != 0 && channelstate.Idle(self)
}

// Unavailable/partial aura baselines cannot prove that an in-flight source's
// application ended. A real changed slot or newer complete cache can do so.
func (s *Service) controlBreakRetiredLocked(slot uint32, prior observedBuffAura) bool {
	set := s.buffAuras[s.selfGUID]
	if set == nil {
		return false
	}
	current := set.slots[slot]
	if current.spell != prior.spell || current.caster != prior.caster {
		return current.revision > prior.revision || set.complete && set.fullRevision > prior.revision
	}
	return current.durationKnown && current.remaining(s.now()) == 0
}

// Called on actual aura packets as well as reads, so a removal and a new
// same-caster application between policy samples do not retain stale custody.
func (s *Service) retireControlBreaksLocked() {
	for slot, prior := range s.controlBreakBindings {
		if s.controlBreakRetiredLocked(slot, prior) {
			delete(s.controlBreakBindings, slot)
		}
	}
	if op := s.supportOp; op != nil && op.view.Capability == fearBreakCapability && op.breakAuraRevision != 0 {
		if s.controlBreakRetiredLocked(op.breakAuraSlot, op.breakAura) {
			if s.pendingSpell == op.view.SpellId && s.castCount == op.count {
				s.state.CastPending = false
				s.pendingSpell, s.pendingTarget = 0, 0
			}
			if !op.view.EffectObserved {
				op.view.Phase = "observed_control_clear_effect_unverified"
			}
		}
	}
}

// Snapshot all actual options without choosing a spell, rank, trinket or aura.
func (s *Service) controlBreakObservationLocked(w *worldv1.SnapshotResponse) *actionsv1.ControlRecoveryObservation {
	out := &actionsv1.ControlRecoveryObservation{FleeingKnown: w.GetSelf().GetUnitFlagsKnown(), Fleeing: w.GetSelf().GetUnitFlags()&fleeingUnitFlag != 0}
	if set := s.buffAuras[s.selfGUID]; set != nil {
		for slot, a := range set.slots {
			if s.isObservedFearLocked(a) {
				out.FearAuras = append(out.FearAuras, &actionsv1.ObservedAura{Slot: uint32(slot), SpellId: a.spell, Revision: a.revision, Negative: true, MetadataKnown: true, DurationKnown: a.durationKnown, RemainingMs: a.remaining(s.now())})
			}
		}
	}
	s.retireControlBreaksLocked()
	for slot, prior := range s.controlBreakBindings {
		if set := s.buffAuras[s.selfGUID]; set != nil {
			current := set.slots[slot]
			if current.revision != 0 && current.spell == prior.spell && current.caster == prior.caster {
				out.AttemptedAuraRevisions = append(out.AttemptedAuraRevisions, current.revision)
			}
		}
	}
	sort.Slice(out.AttemptedAuraRevisions, func(i, j int) bool { return out.AttemptedAuraRevisions[i] < out.AttemptedAuraRevisions[j] })
	caster := len(out.FearAuras) > 0 && s.controlBreakCasterLocked(w)
	for _, r := range s.learnedContractsLocked() {
		if r.ID == pvpBreakSpell || !fearBreakSpell(r) {
			continue
		}
		out.Options = append(out.Options, &actionsv1.ControlBreakOption{SpellId: r.ID, Rank: r.Rank, CooldownMs: r.CooldownMs, CategoryCooldownMs: r.CategoryCooldownMs,
			Ready: caster && (r.GcdMs == 0 || !s.now().Before(s.nextHeal) && !s.now().Before(s.nextAssist)) && !s.spellOnCooldownLocked(r)})
	}
	if w.GetSelfEquipmentKnown() {
		for _, item := range w.SelfEquipment {
			if observedFearBreakItem(item) {
				r, known := s.controlBreakItemSpellLocked(item)
				if !known {
					continue
				}
				out.Options = append(out.Options, &actionsv1.ControlBreakOption{SpellId: pvpBreakSpell, ItemGuid: item.ItemGuid, ItemSlot: item.Slot, CooldownMs: r.CooldownMs, CategoryCooldownMs: r.CategoryCooldownMs,
					Ready: caster && !s.spellOnCooldownLocked(r)})
			}
		}
	}
	sort.Slice(out.Options, func(i, j int) bool {
		a, b := out.Options[i], out.Options[j]
		return a.SpellId < b.SpellId || a.SpellId == b.SpellId && a.ItemGuid < b.ItemGuid
	})
	return out
}

// Item-template cooldowns override DBC values, including the five-minute
// Insignia versus two-minute Medallion. No native source/rank choice is made.
func (s *Service) controlBreakItemSpellLocked(item *worldv1.EquipmentSlotState) (spellcatalog.Spell, bool) {
	r, ok := s.spellData.Lookup(pvpBreakSpell)
	facts, known := gamecatalog.FearBreakItemCooldown(item.Entry)
	if !ok || !known {
		return r, false
	}
	if facts.CooldownMs >= 0 || facts.CategoryCooldownMs >= 0 {
		r.Category = facts.Category
		r.CooldownMs = uint32(max(facts.CooldownMs, 0))
		r.CategoryCooldownMs = uint32(max(facts.CategoryCooldownMs, 0))
	}
	return r, true
}

// Public spell_linked_spell rows attach only these mechanical cooldown
// triggers. Their exact category/duration remains in the pinned spell catalog.
// https://github.com/azerothcore/azerothcore-wotlk/blob/master/data/sql/base/db_world/spell_linked_spell.sql
func controlBreakCooldownTrigger(id uint32) uint32 {
	switch id {
	case humanBreakSpell, pvpBreakSpell:
		return 72752
	case 7744:
		return 72757
	}
	return 0
}

// BreakControl writes only the caller-selected rank/equipped source against an
// exact observed fear application. Lua owns usefulness, ordering and retries.
func (s *Service) BreakControl(ctx context.Context, r *actionsv1.BreakControlRequest) (*actionsv1.State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	decorate := func(op *supportAttempt) {
		op.owner = s.selfGUID
		if r.GetAuraSlot() < 255 {
			if set := s.buffAuras[s.selfGUID]; set != nil {
				aura := set.slots[r.GetAuraSlot()]
				if aura.revision == r.GetAuraRevision() && aura.spell == r.GetAuraSpellId() {
					op.breakAuraRevision, op.breakAuraSlot, op.breakAura = aura.revision, r.GetAuraSlot(), aura
				}
			}
		}
	}
	if r.GetItemGuid() != 0 {
		request := &actionsv1.CastSpellRequest{SessionId: r.GetSessionId(), SelfGuid: r.GetSelfGuid(), SpellId: r.GetSpellId(), Targets: &actionsv1.SpellCastTargets{Mask: 2, ObjectGuid: r.GetSelfGuid()}}
		return s.castItemPressLocked(ctx, request, fearBreakCapability, r.GetItemGuid(), r.GetItemSlot(), decorate)
	}
	return s.typedSpellPressLocked(ctx, r.GetSessionId(), r.GetSelfGuid(), r.GetSpellId(), r.GetSelfGuid(), fearBreakCapability, decorate)
}

func fearBreakItemPacket(item *worldv1.EquipmentSlotState, count byte, spell uint32) []byte {
	p := make([]byte, 24)
	p[0], p[1], p[2] = 255, byte(item.Slot), count
	binary.LittleEndian.PutUint32(p[3:], spell)
	binary.LittleEndian.PutUint64(p[7:], item.ItemGuid)
	return p
}
