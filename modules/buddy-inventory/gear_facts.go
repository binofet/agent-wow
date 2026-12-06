package buddyinventory

import (
	inventoryv1 "github.com/agent-wow/agent-wow/modules/buddy-inventory/api"
	"github.com/agent-wow/agent-wow/pkg/spellcatalog"
	"strconv"
)

func (s *Service) gearContextLocked() *inventoryv1.GearContext {
	out := &inventoryv1.GearContext{Templates: map[string]*inventoryv1.GearTemplate{}}
	if !s.known {
		return out
	}
	out.SkillsKnown, out.SkillsRevision = s.view.w.SelfSkillsKnown, s.view.w.SelfSkillsRevision
	if _, known := ownedSkills(s.view.w); known {
		out.SkillsComplete = true
		for _, row := range s.view.w.SelfSkills {
			if row.SkillId != 0 {
				out.Skills = append(out.Skills, row)
			}
		}
	}
	self := s.view.w.GetSelf()
	out.ClassKnown, out.ClassId = self.GetClassKnown(), self.GetClassId()
	out.RaceKnown, out.RaceId = self.GetRaceKnown(), self.GetRaceId()
	out.LevelKnown, out.Level = self.GetLevelKnown(), self.GetLevel()
	// Only currently owned carried/equipped templates are part of this view.
	add := func(entry uint32) {
		if m := s.metadata[entry]; m.known {
			out.Templates[strconv.FormatUint(uint64(entry), 10)] = gearTemplate(m)
		}
	}

	for _, item := range s.view.slots {
		if item.ItemGuid != 0 && item.MetadataKnown {
			add(item.Entry)
		}
	}
	for _, bag := range s.view.w.InventoryBags {
		if bag != nil && bag.ContainerGuid != 0 && bag.MetadataKnown {
			add(bag.Entry)
		}
	}
	if equipment, known := equipmentView(s.view); known {
		for _, item := range equipment {
			if item.ItemGuid != 0 && item.MetadataKnown {
				add(item.Entry)
			}
		}
	}
	out.References = gearReferences(s.view.w, out.Templates, nil)
	return out
}

func gearTemplate(m itemMetadata) *inventoryv1.GearTemplate {
	row := &inventoryv1.GearTemplate{ItemId: m.entry, Available: m.known, Name: m.name, ItemClass: m.class, Subclass: m.subclass,
		InventoryType: m.inventoryType, Quality: m.quality, Armor: m.armor, DelayMs: m.delay,
		Resistances: append([]uint32(nil), m.resistances[:]...), ArmorComparisonKnown: !m.specialArmor,
		Flags: m.flags, Flags2: m.flags2, HasSpell: m.hasSpell, ScalingDistribution: m.scalingDistribution, ScalingValue: m.scalingValue, RequiredLevel: m.requiredLevel}
	if m.known {
		row.QueryProperties = &inventoryv1.GearQueryProperties{Known: true, AllowableClass: m.allowableClass, AllowableRace: m.allowableRace, ItemLevel: m.prefixWords[9], RequiredSkill: m.requiredSkill, RequiredSkillRank: m.requiredSkillRank, RequiredSpell: m.requiredSpell, RequiredHonorRank: m.requiredHonorRank, RequiredCityRank: m.requiredCityRank, RequiredReputationFaction: m.requiredReputationFaction, RequiredReputationRank: m.requiredReputationRank, MaxCount: m.maxCount, Stackable: m.stackable, ContainerSlots: m.containerSlots, Bonding: m.bonding, ItemSet: m.itemSet, ItemLimitCategory: m.itemLimitCategory, SocketColors: append([]uint32(nil), m.socketColors[:]...), SocketBonus: m.socketBonus, GemProperties: m.gemProperties, BlockValue: m.tailWords[9], Area: m.tailWords[12], Map: m.tailWords[13], BagFamily: m.bagFamily, Duration: m.duration, StartQuest: m.startQuest, LockId: m.lockID, PrefixWords: append([]uint32(nil), m.prefixWords[:]...), TrailingWords: append([]uint32(nil), m.tailWords[:]...)}
	}
	row.RangeModifier, row.AmmoType = m.rangeModifier, m.ammoType
	row.ComparisonPropertiesKnown = m.known && m.comparisonKnown
	row.WeaponComparisonKnown = m.known && m.class == 2 && m.comparisonKnown
	row.ItemSpellsKnown = m.known
	if m.known {
		for slot, observed := range m.spells {
			itemSpell := &inventoryv1.GearItemSpell{Slot: uint32(slot), SpellId: observed.id, Trigger: observed.trigger, Charges: observed.charges, CooldownMs: observed.cooldown, Category: observed.category, CategoryCooldownMs: observed.categoryCooldown}
			if definition, known := spellcatalog.Default().Lookup(observed.id); observed.id != 0 && known {
				itemSpell.ClientDefinitionKnown, itemSpell.ClientBuild = true, 12340
				itemSpell.DurationIndex, itemSpell.Stances, itemSpell.StancesNot, itemSpell.TargetMask, itemSpell.Focus = definition.DurationIndex, definition.Stances, definition.StancesNot, definition.TargetMask, definition.Focus
				itemSpell.Conditions = append([]uint32(nil), definition.Conditions[:]...)
				itemSpell.Attributes = append([]uint32(nil), definition.Attrs[:]...)
				for _, effect := range definition.Effects {
					itemSpell.Effects = append(itemSpell.Effects, &inventoryv1.GearSpellEffect{Kind: effect.Kind, Aura: effect.Aura, Points: effect.Points, Dice: effect.Dice, MiscValue: effect.Misc, PerLevel: effect.PerLevel, TargetA: effect.A, TargetB: effect.B, TriggerSpell: effect.Trigger, PeriodMs: effect.PeriodMs, Chain: effect.Chain, RadiusIndex: effect.Radius, ItemType: effect.ItemType})
				}
			}
			row.ItemSpells = append(row.ItemSpells, itemSpell)
		}
	}
	if m.statCount > uint32(len(m.stats)) {
		row.Available = false
		return row
	}
	for _, stat := range m.stats[:m.statCount] {
		row.Stats = append(row.Stats, &inventoryv1.GearStat{Type: stat.kind, Value: stat.value})
	}
	for _, damage := range m.damages {
		row.Damages = append(row.Damages, &inventoryv1.GearDamage{Minimum: damage.minimum, Maximum: damage.maximum, School: damage.school})
	}
	return row
}
