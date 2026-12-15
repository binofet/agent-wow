package buddyactions

import (
	"context"
	"encoding/binary"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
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

// Observed fear facts only. Lua selects any break, including an equipped
// item use from equippedUseItemsLocked.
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
	return out
}

// Every on-use spell of every observed equipped item, from the pinned item
// template. No item, spell or slot is preferred, and nothing is readied.
func (s *Service) equippedUseItemsLocked(w *worldv1.SnapshotResponse) []*actionsv1.EquippedUseItem {
	if !w.GetSelfEquipmentKnown() {
		return nil
	}
	if s.spellData == nil {
		s.spellData = spellcatalog.Default()
	}
	var out []*actionsv1.EquippedUseItem
	for _, item := range w.SelfEquipment {
		if item == nil || !item.GetSlotKnown() || !item.GetMetadataKnown() || item.GetItemGuid() == 0 || item.GetSlot() > 255 {
			continue
		}
		for _, spell := range gamecatalog.EquipmentUseSpells(item.GetEntry()) {
			r, _ := s.itemUseSpellLocked(item.GetEntry(), spell)
			out = append(out, &actionsv1.EquippedUseItem{Slot: item.Slot, ItemGuid: item.ItemGuid, Entry: item.Entry, SpellId: spell,
				CooldownMs: r.CooldownMs, CategoryCooldownMs: r.CategoryCooldownMs, Available: !s.spellOnCooldownLocked(r)})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		return a.Slot < b.Slot || a.Slot == b.Slot && a.SpellId < b.SpellId
	})
	return out
}

// Item-template cooldowns override DBC values, including the five-minute
// Insignia versus two-minute Medallion. Unknown overrides keep the DBC row.
func (s *Service) itemUseSpellLocked(entry, spell uint32) (spellcatalog.Spell, bool) {
	r, ok := s.spellData.Lookup(spell)
	if !ok {
		r = spellcatalog.Spell{ID: spell}
	}
	if spell != pvpBreakSpell {
		return r, ok
	}
	facts, known := gamecatalog.FearBreakItemCooldown(entry)
	if known && (facts.CooldownMs >= 0 || facts.CategoryCooldownMs >= 0) {
		r.Category = facts.Category
		r.CooldownMs = uint32(max(facts.CooldownMs, 0))
		r.CategoryCooldownMs = uint32(max(facts.CategoryCooldownMs, 0))
	}
	return r, ok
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
