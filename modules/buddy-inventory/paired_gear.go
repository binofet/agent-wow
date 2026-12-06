package buddyinventory

import worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"

const (
	firstFingerSlot    = 10
	secondFingerSlot   = 11
	firstTrinketSlot   = 12
	secondTrinketSlot  = 13
	mainhandSlot       = 15
	offhandSlot        = 16
	rangedSlot         = 17
	dualWieldSkill     = 118
	shieldSkill        = 433
	uniqueEquippedFlag = 0x00080000
)

var otherPairedSlot = [19]uint32{
	firstFingerSlot: secondFingerSlot, secondFingerSlot: firstFingerSlot,
	firstTrinketSlot: secondTrinketSlot, secondTrinketSlot: firstTrinketSlot,
	mainhandSlot: offhandSlot, offhandSlot: mainhandSlot,
}

func (m itemMetadata) ordinaryRing() bool {
	return m.known && m.entry != 0 && m.class == 4 && m.subclass == 0 && m.inventoryType == 11 &&
		m.quality <= 4 && m.flags&^uniqueEquippedFlag == 0 && m.flags2 == 0 &&
		m.containerSlots == 0 && !m.hasSpell && m.bonding <= 2 && m.startQuest == 0 &&
		m.lockID == 0 && m.pageText == 0 && m.bagFamily == 0 && m.duration == 0 &&
		m.maxCount <= 1 && m.stackable == 1 && m.itemLimitCategory == 0 && m.itemSet == 0 &&
		m.scalingDistribution == 0 && m.scalingValue == 0 && !m.specialArmor
}

func (m itemMetadata) oneHandDagger() bool {
	return m.ordinaryMainhandWeapon() && m.subclass == 15 && m.inventoryType == 13
}

func (m itemMetadata) shield() bool {
	return m.class == 4 && m.subclass == 6 && m.inventoryType == 14
}

func knownOneHandedOrEmpty(main *worldv1.EquipmentSlotState, templates map[uint32]itemMetadata) bool {
	weapon := templates[main.Entry]
	return main.ItemGuid == 0 || main.MetadataKnown && weapon.known && weapon.class == 2 && (weapon.inventoryType == 13 || weapon.inventoryType == 21)
}

// A positively observed Titan's Grip permits compatible two-hand mainhands
// beside an offhand. Polearms, staves and fishing poles always exclude it.
func knownOffhandCompatibleMain(main *worldv1.EquipmentSlotState, templates map[uint32]itemMetadata, grip titanGrip) bool {
	if main == nil {
		return false
	}
	if main.ItemGuid == 0 {
		return main.SlotKnown
	}
	m := templates[main.Entry]
	return main.MetadataKnown && m.known && m.class == 2 && !alwaysStowsOffhand(m) && (m.inventoryType == 13 || m.inventoryType == 21 || m.inventoryType == 17 && grip == gripPresent)
}

// No ordering preference: enumerate legal physical destinations in slot order.
func gearDestinationSlots(w *worldv1.SnapshotResponse, m itemMetadata, equipment [19]*worldv1.EquipmentSlotState, templates map[uint32]itemMetadata) []uint32 {
	return gearDestinationSlotsWithGrip(w, m, equipment, templates, gripUnknown)
}
func gearDestinationSlotsWithGrip(w *worldv1.SnapshotResponse, m itemMetadata, equipment [19]*worldv1.EquipmentSlotState, templates map[uint32]itemMetadata, grip titanGrip) []uint32 {
	if !m.known || m.class == 2 && m.subclass >= uint32(len(weaponSkills)) || m.class == 4 && m.subclass > 10 {
		return nil
	}
	if m.class == 4 && m.subclass == 6 {
		if m.shield() {
			return []uint32{offhandSlot}
		}
		return nil
	}
	// Player::FindEquipSlot uses the queried inventory type. Quest items and
	// tradeskill items can also have wearable inventory types.
	switch m.inventoryType {
	case 2: // neck
		return []uint32{1}
	case 4: // shirt
		return []uint32{3}
	case 19: // tabard
		return []uint32{18}
	case 23: // held in off-hand
		return []uint32{offhandSlot}
	case 15, 25, 26: // ranged, thrown, ranged-right
		return []uint32{rangedSlot}
	case 28: // class-specific relic in the ranged slot
		relicClass := [...]uint32{0: 9, 7: 2, 8: 11, 9: 7, 10: 6} // miscellaneous, libram, idol, totem, sigil
		self := w.GetSelf()
		if m.class == 4 && self.GetClassKnown() && m.subclass < uint32(len(relicClass)) &&
			relicClass[m.subclass] != 0 && self.ClassId == relicClass[m.subclass] {
			return []uint32{rangedSlot}
		}
		return nil
	case 11:
		return []uint32{firstFingerSlot, secondFingerSlot}
	case 12:
		return []uint32{firstTrinketSlot, secondTrinketSlot}
	}
	if m.class == 2 {
		switch m.inventoryType {
		case 17: // Player::FindEquipSlot needs a real compatible mainhand for 2H offhand.
			skills, known := ownedSkills(w)
			main := equipment[mainhandSlot]
			if known && skills[dualWieldSkill] > 0 && grip == gripPresent && !alwaysStowsOffhand(m) && main != nil && main.ItemGuid != 0 && knownOffhandCompatibleMain(main, templates, grip) {
				return []uint32{mainhandSlot, offhandSlot}
			}
			return []uint32{mainhandSlot}
		case 21:
			return []uint32{mainhandSlot}
		case 13, 22: // one-handed or off hand only
			skills, _ := ownedSkills(w)
			off := equipment[offhandSlot]
			old := templates[off.Entry]
			observedOffhandWeapon := off.MetadataKnown && old.known && old.class == 2 && (old.inventoryType == 13 || old.inventoryType == 22)
			if m.subclass != 6 && m.subclass != 20 && knownOffhandCompatibleMain(equipment[mainhandSlot], templates, grip) && (skills[dualWieldSkill] != 0 || observedOffhandWeapon) {
				if m.inventoryType == 22 {
					return []uint32{offhandSlot}
				}
				return []uint32{mainhandSlot, offhandSlot}
			}
			if m.inventoryType == 13 {
				return []uint32{mainhandSlot}
			}
		}
	}
	if m.class == 4 && m.subclass >= 1 && m.subclass <= 4 {
		if slot, ok := armorSlot(m); ok {
			return []uint32{slot}
		}
	}
	return nil
}
