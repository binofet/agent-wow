package buddyinventory

import (
	inventoryv1 "github.com/agent-wow/agent-wow/modules/buddy-inventory/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"google.golang.org/protobuf/proto"
)

// Hypothetical placement facts share the existing native slot/proficiency
// checks. An offered template is never turned into a synthetic carried item.
func gearPlacements(w *worldv1.SnapshotResponse, m itemMetadata, equipment [19]*worldv1.EquipmentSlotState, templates map[uint32]itemMetadata) []*inventoryv1.GearPlacement {
	if w == nil || !m.known {
		return nil
	}
	skills, skillsKnown := ownedSkills(w)
	proficiency := m.weaponProficiency()
	if m.shield() {
		proficiency = shieldSkill
	} else if m.class == 4 && m.subclass >= 1 && m.subclass <= 4 {
		proficiency = [5]uint32{0, 415, 414, 413, 293}[m.subclass]
	}
	var out []*inventoryv1.GearPlacement
	for _, slot := range gearDestinationSlots(w, m, equipment, templates) {
		old := equipment[slot]
		if old == nil {
			continue
		}
		p := &inventoryv1.GearPlacement{EquipmentSlot: slot, IncumbentItemGuid: old.ItemGuid, IncumbentEntry: old.Entry, RequiredProficiency: proficiency, ProficiencyKnown: proficiency == 0 && m.requiredSkill == 0 || skillsKnown, ObservedProficiency: skills[proficiency]}
		if old.ItemGuid != 0 {
			p.Displaced = append(p.Displaced, &inventoryv1.GearDisplacedItem{EquipmentSlot: slot, ItemGuid: old.ItemGuid, Entry: old.Entry})
		}
		if slot == mainhandSlot && m.inventoryType == 17 && equipment[offhandSlot].ItemGuid != 0 {
			off := equipment[offhandSlot]
			p.Displaced = append(p.Displaced, &inventoryv1.GearDisplacedItem{EquipmentSlot: offhandSlot, ItemGuid: off.ItemGuid, Entry: off.Entry})
		}
		p.BlockedReason = gearUsability(w, m, proficiency)
		if p.BlockedReason == "" && m.shield() && !knownOneHandedOrEmpty(equipment[mainhandSlot], templates) {
			p.BlockedReason = "shield_requires_known_empty_or_one_handed_mainhand"
		}
		if p.BlockedReason == "" && m.inventoryType == 23 && !knownOneHandedOrEmpty(equipment[mainhandSlot], templates) {
			p.BlockedReason = "held_item_requires_known_empty_or_one_handed_mainhand"
		}
		if p.BlockedReason == "" {
			p.BlockedReason = gearSlotBlockReason(m, nil, equipment, slot, templates[old.Entry])
		}
		p.MechanicalExecutable = p.BlockedReason == ""
		out = append(out, p)
	}
	if m.class == 1 && m.inventoryType == 18 {
		bags := map[uint32]*worldv1.InventoryBag{}
		for _, b := range w.InventoryBags {
			if b != nil {
				bags[b.Bag] = b
			}
		}
		for bag := uint32(1); bag <= 4; bag++ {
			p := &inventoryv1.GearPlacement{EquipmentSlot: bag + 18, ProficiencyKnown: true}
			old := bags[bag]
			if !w.InventoryKnown || w.InventoryRevision == 0 || old == nil || !old.SlotKnown || !old.ContentsKnown {
				p.BlockedReason = "complete_current_bag_layout_required"
			} else {
				p.IncumbentItemGuid, p.IncumbentEntry = old.ContainerGuid, old.Entry
				if old.ContainerGuid != 0 {
					p.Displaced = append(p.Displaced, &inventoryv1.GearDisplacedItem{EquipmentSlot: bag + 18, ItemGuid: old.ContainerGuid, Entry: old.Entry})
				}
				p.BlockedReason = bagUsability(w, m)
				if p.BlockedReason == "" && old.ContainerGuid != 0 {
					p.BlockedReason = "occupied_bag_replacement_requires_supported_operation"
				}
			}
			p.MechanicalExecutable = p.BlockedReason == ""
			out = append(out, p)
		}
	}
	return out
}

// Compare only the observed facts used for a placement. Read-time ages and
// unrelated combat counters cannot turn a stable loadout into a changed one.
func sameGearPlacementWorld(a, b *worldv1.SnapshotResponse) bool {
	if a == nil || b == nil || a.Self == nil || b.Self == nil || a.Self.Guid != b.Self.Guid || a.VisitRevision != b.VisitRevision || a.InventoryKnown != b.InventoryKnown || a.InventoryRevision != b.InventoryRevision || a.SelfEquipmentKnown != b.SelfEquipmentKnown || a.SelfEquipmentRevision != b.SelfEquipmentRevision || a.SelfSkillsKnown != b.SelfSkillsKnown || a.SelfSkillsRevision != b.SelfSkillsRevision {
		return false
	}
	x, y := a.Self, b.Self
	if x.ClassKnown != y.ClassKnown || x.ClassId != y.ClassId || x.RaceKnown != y.RaceKnown || x.RaceId != y.RaceId || x.LevelKnown != y.LevelKnown || x.Level != y.Level {
		return false
	}
	return proto.Equal(&worldv1.SnapshotResponse{SelfEquipment: a.SelfEquipment, SelfSkills: a.SelfSkills, InventoryBags: a.InventoryBags}, &worldv1.SnapshotResponse{SelfEquipment: b.SelfEquipment, SelfSkills: b.SelfSkills, InventoryBags: b.InventoryBags})
}
