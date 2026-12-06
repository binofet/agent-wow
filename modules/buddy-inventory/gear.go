package buddyinventory

import (
	"context"
	"encoding/binary"

	inventoryv1 "github.com/agent-wow/agent-wow/modules/buddy-inventory/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// These armor inventory types each have a single destination.
func armorSlot(m itemMetadata) (uint32, bool) {
	switch m.inventoryType {
	case 1:
		return 0, true
	case 3:
		return 2, true
	case 5, 20:
		return 4, true
	case 6:
		return 5, true
	case 7:
		return 6, true
	case 8:
		return 7, true
	case 9:
		return 8, true
	case 10:
		return 9, true
	case 16:
		return 14, true
	}
	return 0, false
}
func (m itemMetadata) ordinaryArmor() bool {
	_, slot := armorSlot(m)
	return m.known && slot && m.class == 4 && m.subclass >= 1 && m.subclass <= 4 && m.quality <= 4 &&
		m.flags == 0 && m.flags2 == 0 && m.containerSlots == 0 && !m.hasSpell && m.bonding <= 2 &&
		m.startQuest == 0 && m.lockID == 0 && m.pageText == 0 && m.bagFamily == 0 && m.duration == 0 &&
		m.maxCount == 0 && m.stackable == 1 && m.itemLimitCategory == 0 && m.itemSet == 0 &&
		m.scalingDistribution == 0 && m.scalingValue == 0 && !m.specialArmor
}

func equipmentView(v view) ([19]*worldv1.EquipmentSlotState, bool) {
	var out [19]*worldv1.EquipmentSlotState
	w := v.w
	if w == nil || !w.SelfEquipmentKnown || w.SelfEquipmentRevision == 0 || len(w.SelfEquipment) != len(out) {
		return out, false
	}
	guids := map[uint64]bool{}
	for _, i := range v.slots {
		if i.ItemGuid != 0 {
			guids[i.ItemGuid] = true
		}
	}
	for _, b := range v.bags {
		if b != nil && b.ContainerGuid != 0 {
			guids[b.ContainerGuid] = true
		}
	}
	for _, i := range w.SelfEquipment {
		if i == nil || i.Slot >= uint32(len(out)) || out[i.Slot] != nil || !i.SlotKnown {
			return out, false
		}
		if i.ItemGuid == 0 {
			if i.Entry != 0 || i.StackCount != 0 || i.MetadataKnown {
				return out, false
			}
		} else {
			if !itemGUID(i.ItemGuid) || guids[i.ItemGuid] || i.MetadataKnown && (i.Entry == 0 || i.StackCount != 1) {
				return out, false
			}
			guids[i.ItemGuid] = true
		}
		out[i.Slot] = i
	}
	return out, true
}

func (s *Service) equipmentStateLocked(v view) {
	s.state.EquipmentKnown = false
	s.state.Equipment = nil
	if _, known := equipmentView(v); known {
		s.state.EquipmentKnown = true
		s.state.EquipmentRevision = v.w.SelfEquipmentRevision
		s.state.Equipment = v.w.SelfEquipment
	}
}

// Validate all128 private slots before using a proficiency. Public player
// observations and a partial list cannot establish that an armor skill exists.
func ownedSkills(w *worldv1.SnapshotResponse) (map[uint32]uint32, bool) {
	if w == nil || !w.SelfSkillsKnown || w.SelfSkillsRevision == 0 || len(w.SelfSkills) != 128 {
		return nil, false
	}
	out := map[uint32]uint32{}
	var seen [128]bool
	for _, k := range w.SelfSkills {
		if k == nil || k.Slot >= 128 || seen[k.Slot] || k.SkillId > 65535 || k.Value > k.MaxValue || k.MaxValue > 65535 {
			return nil, false
		}
		seen[k.Slot] = true
		if k.SkillId == 0 {
			if k.Value != 0 || k.MaxValue != 0 {
				return nil, false
			}
			continue
		}
		if _, exists := out[k.SkillId]; exists {
			return nil, false
		}
		out[k.SkillId] = k.Value // Ignore transient bonuses for a conservative proficiency gate.
	}
	return out, true
}

func armorUsability(w *worldv1.SnapshotResponse, m itemMetadata) string {
	if !m.ordinaryArmor() {
		return "only_ordinary_single_slot_armor_supported"
	}
	// SharedDefines.h / Item::GetSkill: cloth415, leather414, mail413, plate293.
	return gearUsability(w, m, [5]uint32{0, 415, 414, 413, 293}[m.subclass])
}

func gearUsability(w *worldv1.SnapshotResponse, m itemMetadata, proficiency uint32) string {
	return gearUsabilityWithLevel(w, m, proficiency, true)
}
func gearUsabilityWithLevel(w *worldv1.SnapshotResponse, m itemMetadata, proficiency uint32, checkLevel bool) string {
	p := w.GetSelf()
	if p == nil || !p.ClassKnown || p.ClassId == 0 || p.ClassId > 11 || !p.RaceKnown || p.RaceId == 0 || p.RaceId > 11 || !p.LevelKnown || p.Level == 0 {
		return "actual_class_race_level_required"
	}
	if m.allowableClass&(uint32(1)<<(p.ClassId-1)) == 0 || m.allowableRace&(uint32(1)<<(p.RaceId-1)) == 0 {
		return "item_class_or_race_restricted"
	}
	if checkLevel && p.Level < m.requiredLevel {
		return "item_required_level_not_met"
	}
	if m.requiredSpell != 0 || m.requiredHonorRank != 0 || m.requiredCityRank != 0 || m.requiredReputationFaction != 0 || m.requiredReputationRank != 0 {
		return "unverified_special_item_requirement"
	}
	if proficiency == 0 && m.requiredSkill == 0 {
		return ""
	}
	skills, ok := ownedSkills(w)
	if !ok {
		return "complete_own_skill_baseline_required"
	}
	if proficiency != 0 && skills[proficiency] == 0 {
		if m.class == 2 {
			return "actual_weapon_proficiency_required"
		}
		return "actual_armor_proficiency_required"
	}
	if m.requiredSkill != 0 && (skills[m.requiredSkill] == 0 || skills[m.requiredSkill] < m.requiredSkillRank) {
		return "item_required_skill_not_met"
	}
	return ""
}

// gearFactsLocked reports every supported physical destination independently.
// Lua owns which eligible destination to prefer and whether it is an upgrade.
func (s *Service) gearFactsLocked(i *worldv1.BackpackSlot) *inventoryv1.GearItemFacts {
	out := &inventoryv1.GearItemFacts{EnhancementDetails: cloneEnhancementDetails(i.EnhancementDetails), EnhancementsKnown: i.EnhancementsKnown, HasEnhancements: i.HasEnhancements,
		DurabilityKnown: i.DurabilityKnown, Durability: i.Durability, MaxDurability: i.MaxDurability}
	equipment, known := equipmentView(s.view)
	if !known {
		return out
	}
	m := s.metadata[i.Entry]
	out.Placements = gearPlacements(s.view.w, m, equipment, s.metadata, s.titanGrip, i)
	for _, slot := range gearDestinationSlotsWithGrip(s.view.w, m, equipment, s.metadata, s.titanGrip) {
		row := &inventoryv1.GearDestination{EquipmentSlot: slot, ExpectedEquippedItemGuid: equipment[slot].ItemGuid}
		row.BlockedReason = s.exactGearDestinationLocked(i, slot, equipment, 0)
		row.Eligible = row.BlockedReason == ""
		out.Destinations = append(out.Destinations, row)
	}
	return out
}

func (s *Service) exactGearDestinationLocked(i *worldv1.BackpackSlot, slot uint32, equipment [19]*worldv1.EquipmentSlotState, expectedOffhand uint64) string {
	m := s.metadata[i.Entry]
	if !i.MetadataKnown || !m.known {
		return "complete_owned_item_metadata_pending"
	}
	allowed := false
	for _, candidate := range gearDestinationSlotsWithGrip(s.view.w, m, equipment, s.metadata, s.titanGrip) {
		allowed = allowed || candidate == slot
	}
	if !allowed {
		return "item_does_not_fit_requested_equipment_slot"
	}
	proficiency := m.weaponProficiency()
	if m.shield() {
		proficiency = shieldSkill
		if !knownOffhandCompatibleMain(equipment[mainhandSlot], s.metadata, s.titanGrip) {
			return "shield_requires_known_empty_or_one_handed_mainhand"
		}
	} else if m.class == 4 && m.subclass >= 1 && m.subclass <= 4 {
		proficiency = [5]uint32{0, 415, 414, 413, 293}[m.subclass]
	}
	if m.inventoryType == 23 && !knownOffhandCompatibleMain(equipment[mainhandSlot], s.metadata, s.titanGrip) {
		return "held_item_requires_known_empty_or_one_handed_mainhand"
	}
	if reason := gearUsability(s.view.w, m, proficiency); reason != "" {
		return reason
	}
	stow := false
	if slot == mainhandSlot && equipment[offhandSlot].ItemGuid != 0 && changesHandConfiguration(m, s.metadata[equipment[slot].Entry]) {
		var reason string
		stow, reason = offhandPlan(s.view.w, m, equipment[offhandSlot], s.titanGrip, s.metadata)
		if reason != "" {
			return reason
		}
		if stow && expectedOffhand != equipment[offhandSlot].ItemGuid {
			return "two_hand_weapon_requires_exact_offhand_binding"
		}
	}
	if !stow && expectedOffhand != 0 {
		return "offhand_stow_not_applicable_to_current_equipment"
	}
	return gearSlotBlockReason(s.view.w, m, equipment, slot, s.metadata, i)
}

func gearSlotBlockReason(w *worldv1.SnapshotResponse, m itemMetadata, equipment [19]*worldv1.EquipmentSlotState, slot uint32, templates map[uint32]itemMetadata, source *worldv1.BackpackSlot) string {
	current := equipment[slot]
	if otherSlot := otherPairedSlot[slot]; otherSlot != 0 && (m.flags&uniqueEquippedFlag != 0 || m.maxCount == 1) {
		// SwapItem replaces the destination. Only the other slot stays equipped.
		other := equipment[otherSlot]
		if other.ItemGuid != 0 && (!other.MetadataKnown || other.Entry == m.entry) {
			return "unique_item_conflicts_with_paired_slot"
		}
		if m.maxCount == 1 && current.ItemGuid != 0 && current.Entry == m.entry {
			return "multiple_copies_of_unique_owned_item"
		}
	}
	if current.ItemGuid != 0 && (!current.MetadataKnown || current.StackCount != 1) {
		return "displaced_owned_item_metadata_required"
	}
	if current.ItemGuid != 0 && !templates[current.Entry].known {
		return "displaced_item_template_pending"
	}
	return gearSourceBagReason(w, m, source, current, templates)
}

// ItemPackets::AutoEquipItemSlot carries a raw item GUID followed by one slot.
// ItemHandler routes it through Player::SwapItem, returning displaced armor to
// the exact vacated source slot. A bound second displacement is reconciled
// against the actual offhand location returned by the server.
func equipGearPacket(g uint64, slot uint32) []byte {
	if !itemGUID(g) || slot >= 19 { // EQUIPMENT_SLOT_END. Equipped bags have a separate operation.
		return nil
	}
	return append(binary.LittleEndian.AppendUint64(nil, g), byte(slot))
}
func (s *Service) EquipGear(ctx context.Context, r *inventoryv1.EquipGearRequest) (*inventoryv1.State, error) {
	if r == nil || r.Source == nil || r.ExpectedEquipmentRevision == 0 || len(equipGearPacket(r.Source.ItemGuid, r.EquipmentSlot)) != 9 {
		return nil, status.Error(codes.InvalidArgument, "exact_owned_gear_and_equipment_binding_required")
	}
	return s.submit(ctx, "equip_gear", r.RequestId, r.SessionId, r.ExpectedRevision, r.ExpectedInventoryRevision, r, &inventoryv1.Operation{Source: proto.Clone(r.Source).(*inventoryv1.ItemRef), EquipmentSlot: r.EquipmentSlot, BaselineEquipmentRevision: r.ExpectedEquipmentRevision, DisplacedItemGuid: r.ExpectedEquippedItemGuid, DisplacedOffhandItemGuid: r.ExpectedOffhandItemGuid})
}

func exactEquipmentVector(expected, actual view) bool {
	a, ok := equipmentView(expected)
	if !ok {
		return false
	}
	b, ok := equipmentView(actual)
	if !ok {
		return false
	}
	for i, e := range a {
		v := b[i]
		if e.ItemGuid != v.ItemGuid || e.MetadataKnown && (!v.MetadataKnown || e.Entry != v.Entry || e.StackCount != v.StackCount) {
			return false
		}
	}
	return true
}

func expectedGearAfter(before view, r *inventoryv1.Operation) (view, error) {
	w := proto.Clone(before.w).(*worldv1.SnapshotResponse)
	v, err := validateWorld(w, w.Self.Guid)
	if err != nil {
		return v, err
	}
	equipment, ok := equipmentView(v)
	if !ok || r.EquipmentSlot >= 19 {
		return v, fail("baseline_equipment_missing")
	}
	source, ok := v.source(r.Source)
	if !ok {
		return v, fail("baseline_source_missing")
	}
	destination := equipment[r.EquipmentSlot]
	if destination.ItemGuid != r.DisplacedItemGuid || destination.ItemGuid != 0 && (!destination.MetadataKnown || destination.StackCount != 1) {
		return v, fail("baseline_displaced_item_changed")
	}
	saved := proto.Clone(source).(*worldv1.BackpackSlot)
	source.ItemGuid, source.Entry, source.StackCount, source.MetadataKnown = destination.ItemGuid, destination.Entry, destination.StackCount, destination.MetadataKnown
	source.DurabilityKnown, source.Durability, source.MaxDurability = destination.DurabilityKnown, destination.Durability, destination.MaxDurability
	source.EnhancementsKnown, source.HasEnhancements = destination.EnhancementsKnown, destination.HasEnhancements
	source.EnhancementDetails = cloneEnhancementDetails(destination.EnhancementDetails)
	destination.ItemGuid, destination.Entry, destination.StackCount, destination.MetadataKnown = saved.ItemGuid, saved.Entry, saved.StackCount, saved.MetadataKnown
	destination.DurabilityKnown, destination.Durability, destination.MaxDurability = saved.DurabilityKnown, saved.Durability, saved.MaxDurability
	destination.EnhancementsKnown, destination.HasEnhancements = saved.EnhancementsKnown, saved.HasEnhancements
	destination.EnhancementDetails = cloneEnhancementDetails(saved.EnhancementDetails)
	if r.DisplacedOffhandItemGuid != 0 {
		off := equipment[offhandSlot]
		if off.ItemGuid != r.DisplacedOffhandItemGuid || !off.MetadataKnown {
			return v, fail("baseline_offhand_changed")
		}
		off.Reset()
		off.Slot, off.SlotKnown = offhandSlot, true
	}
	out, err := validateWorld(w, w.Self.Guid)
	if err != nil {
		return out, err
	}
	if _, known := equipmentView(out); !known {
		return out, fail("expected_equipment_vector_invalid")
	}
	return out, nil
}

func cloneEnhancementDetails(v *worldv1.ItemEnhancementState) *worldv1.ItemEnhancementState {
	if v == nil {
		return nil
	}
	return proto.Clone(v).(*worldv1.ItemEnhancementState)
}
