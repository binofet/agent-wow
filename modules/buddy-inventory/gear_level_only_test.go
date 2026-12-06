package buddyinventory

import (
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"testing"
)

func TestLevelOnlyPlacementRequiresEveryOtherCurrentMechanicalProof(t *testing.T) {
	for _, name := range []string{"current_actionable", "level_only", "unknown_offhand", "unknown_grip", "unknown_skills", "shield_against_twohand", "unique_pair", "unknown_source_bag"} {
		t.Run(name, func(t *testing.T) {
			w, eq, templates := placementWorld(t)
			m := itemMetadata{known: true, entry: 50201, class: 2, subclass: 10, inventoryType: 17, allowableClass: ^uint32(0), allowableRace: ^uint32(0), stackable: 1, requiredLevel: w.Self.Level + 3}
			grip := gripAbsent
			var source *worldv1.BackpackSlot
			switch name {
			case "current_actionable":
				m.requiredLevel = w.Self.Level
			case "unknown_offhand":
				eq[16].ItemGuid = otherHandGUID
				eq[16].Entry = 50202
			case "unknown_grip":
				m.subclass = 8
				w.SelfSkills[6] = &worldv1.SkillState{Slot: 6, SkillId: 55, Value: 1, MaxValue: 300}
				grip = gripUnknown
				eq[16].ItemGuid, eq[16].Entry, eq[16].MetadataKnown, eq[16].StackCount = otherHandGUID, 50202, true, 1
				templates[50202] = itemMetadata{known: true, class: 2, inventoryType: 13}
			case "unknown_skills":
				w.SelfSkillsKnown = false
			case "shield_against_twohand":
				m.class, m.subclass, m.inventoryType = 4, 6, 14
				eq[15].ItemGuid, eq[15].Entry, eq[15].MetadataKnown, eq[15].StackCount = oldPantsGUID, 50203, true, 1
				templates[50203] = itemMetadata{known: true, class: 2, inventoryType: 17}
			case "unique_pair":
				m.class, m.subclass, m.inventoryType, m.flags = 4, 0, 11, uniqueEquippedFlag
				eq[11].ItemGuid, eq[11].Entry, eq[11].MetadataKnown, eq[11].StackCount = otherHandGUID, m.entry, true, 1
			case "unknown_source_bag":
				source = &worldv1.BackpackSlot{Bag: 1, Slot: 0, Entry: m.entry, ItemGuid: breechesGUID, StackCount: 1, MetadataKnown: true}
			}
			before := w.Self.Level
			rows := gearPlacements(w, m, eq, templates, grip, source)
			if len(rows) == 0 {
				t.Fatal("placement disappeared")
			}
			p := rows[0]
			if name == "current_actionable" {
				if !p.MechanicalExecutable || p.LevelOnlyBlocker || p.BlockedReason != "" {
					t.Fatal("current admission changed", p)
				}
			} else {
				want := name == "level_only"
				if p.MechanicalExecutable || p.LevelOnlyBlocker != want {
					t.Fatal("level hid another current guard or valid future proof missing", p)
				}
			}
			if w.Self.Level != before {
				t.Fatal("projection mutated observed level")
			}
		})
	}
}
func TestBagLevelOnlyProofRetainsRequirementsAndUnknownLayout(t *testing.T) {
	for _, name := range []string{"level_only", "missing_skill", "unknown_layout", "unknown_level"} {
		t.Run(name, func(t *testing.T) {
			w, eq, templates := placementWorld(t)
			m := itemMetadata{known: true, entry: 50204, class: 1, inventoryType: 18, containerSlots: 20, stackable: 1, allowableClass: ^uint32(0), allowableRace: ^uint32(0), requiredLevel: w.Self.Level + 3}
			switch name {
			case "missing_skill":
				m.requiredSkill = 777
				m.requiredSkillRank = 1
			case "unknown_layout":
				w.InventoryKnown = false
			case "unknown_level":
				w.Self.LevelKnown = false
			}
			p := gearPlacements(w, m, eq, templates, gripUnknown, nil)[0]
			if p.MechanicalExecutable || p.LevelOnlyBlocker != (name == "level_only") {
				t.Fatal("bag level bypassed other facts", p)
			}
		})
	}
}
