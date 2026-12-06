package buddyinventory

import (
	"context"
	"maps"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	inventoryv1 "github.com/agent-wow/agent-wow/modules/buddy-inventory/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

// Wrath ItemCanGoIntoBag uses the container subclass to select the required
// bit in the *contents'*, not the container's, BagFamily. General bags accept
// every item. Quivers and ammo pouches are class 11 with inventory type BAG.
func containerFamily(m itemMetadata) (uint32, bool) {
	if !m.known || m.inventoryType != 18 || m.containerSlots == 0 || m.containerSlots > 36 {
		return 0, false
	}
	if m.class == 1 {
		families := [...]uint32{0, 4, 32, 64, 128, 512, 1024, 8, 16}
		if m.subclass < uint32(len(families)) {
			return families[m.subclass], true
		}
	}
	if m.class == 11 && (m.subclass == 2 || m.subclass == 3) {
		return 1 << (m.subclass - 2), true
	}
	return 0, false
}

func fitsContainer(item, bag itemMetadata) bool {
	mask, known := containerFamily(bag)
	return item.known && known && (mask == 0 || item.class != bag.class && item.bagFamily&mask != 0)
}

func canStoreInObservedBag(item itemMetadata, bag *worldv1.InventoryBag, templates map[uint32]itemMetadata) bool {
	if bag.Bag == 0 {
		return true
	}
	meta := templates[bag.Entry]
	return bag.ContainerGuid != 0 && meta.containerSlots == bag.SlotCount && fitsContainer(item, meta)
}

// For owned gear, SwapItem must return the incumbent to the incoming item's
// exact carried slot. Both items must fit that container.
func gearSourceBagReason(w *worldv1.SnapshotResponse, incoming itemMetadata, source *worldv1.BackpackSlot, current *worldv1.EquipmentSlotState, templates map[uint32]itemMetadata) string {
	if source == nil {
		return ""
	}
	if !source.MetadataKnown || source.Entry != incoming.entry || source.StackCount != 1 {
		return "exact_single_owned_item_in_supported_bag_required"
	}
	if source.Bag == 0 {
		return ""
	}
	for _, b := range w.GetInventoryBags() {
		if b.GetBag() != source.Bag {
			continue
		}
		bag := templates[b.Entry]
		if _, known := containerFamily(bag); !known || !b.MetadataKnown || b.ContainerGuid == 0 || bag.containerSlots != b.SlotCount || source.Slot >= b.SlotCount {
			return "owned_item_source_bag_family_unverified"
		}
		if !fitsContainer(incoming, bag) {
			return "owned_item_source_bag_family_incompatible"
		}
		if current.ItemGuid != 0 && !fitsContainer(templates[current.Entry], bag) {
			return "displaced_item_cannot_return_to_source_bag"
		}
		return ""
	}
	return "owned_item_source_bag_family_unverified"
}

func bagPlacementReason(v view, m itemMetadata, index uint32, source *worldv1.BackpackSlot, templates map[uint32]itemMetadata) string {
	return bagPlacementReasonWithLevel(v, m, index, source, templates, true)
}
func bagPlacementReasonWithLevel(v view, m itemMetadata, index uint32, source *worldv1.BackpackSlot, templates map[uint32]itemMetadata, checkLevel bool) string {
	if index == 0 || index >= uint32(len(v.bags)) || v.bags[index] == nil {
		return "complete_current_bag_layout_required"
	}
	if _, known := containerFamily(m); !known || m.stackable != 1 {
		return "known_equipable_container_template_required"
	}
	if reason := bagRequirementsWithLevel(v.w, m, checkLevel); reason != "" {
		return reason
	}
	old := v.bags[index]
	if source != nil {
		if source.StackCount != 1 || source.Entry != m.entry || source.Bag == index {
			return "bag_source_must_be_outside_the_destination"
		}
		if _, known := v.source(ref(source)); !known {
			return "exact_owned_bag_source_required"
		}
		if old.ContainerGuid != 0 && source.Bag != 0 {
			carrier := v.bags[source.Bag]
			carrierTemplate := templates[carrier.Entry]
			if !templates[old.Entry].known || !carrierTemplate.known || carrierTemplate.containerSlots != carrier.SlotCount {
				return "displaced_bag_source_family_unverified"
			}
			if !canStoreInObservedBag(templates[old.Entry], carrier, templates) {
				return "displaced_bag_cannot_return_to_source"
			}
		}
	}
	if m.class == 11 {
		for n, other := range v.bags {
			if uint32(n) != index && other.ContainerGuid != 0 {
				meta := templates[other.Entry]
				if !meta.known {
					return "other_equipped_container_template_pending"
				}
				if meta.class == 11 {
					return "another_quiver_or_ammo_pouch_equipped"
				}
			}
		}
	}
	if old.ContainerGuid == 0 {
		return ""
	}
	oldTemplate := templates[old.Entry]
	if _, known := containerFamily(oldTemplate); !known || oldTemplate.containerSlots != old.SlotCount {
		return "displaced_bag_template_or_capacity_unverified"
	}
	var count uint32
	for _, item := range old.Slots {
		if item.ItemGuid == 0 {
			continue
		}
		if !item.MetadataKnown || !templates[item.Entry].known {
			return "bag_content_item_template_pending"
		}
		if !fitsContainer(templates[item.Entry], m) {
			return "bag_content_family_incompatible"
		}
		count++
	}
	if count > m.containerSlots {
		return "insufficient_bag_capacity_for_existing_contents"
	}
	return ""
}

type titanGrip uint8

const (
	gripUnknown titanGrip = iota
	gripAbsent
	gripPresent
)

func hasOffhand(w *worldv1.SnapshotResponse) bool {
	for _, slot := range w.GetSelfEquipment() {
		if slot.GetSlot() == offhandSlot && slot.GetItemGuid() != 0 {
			return true
		}
	}
	return false
}

// Even an empty offhand can receive a two-hander; actual dual-wield and a
// current mainhand make the learned passive relevant to that observation.
func needsTitanGrip(w *worldv1.SnapshotResponse) bool {
	if hasOffhand(w) {
		return true
	}
	skills, known := ownedSkills(w)
	if !known || skills[dualWieldSkill] == 0 {
		return false
	}
	for _, slot := range w.GetSelfEquipment() {
		if slot.GetSlot() == mainhandSlot && slot.GetItemGuid() != 0 && slot.GetMetadataKnown() {
			return true
		}
	}
	return false
}

func (s *Service) readTitanGrip(ctx context.Context) titanGrip {
	book := &actionsv1.SpellToolkitState{}
	if s.invoke(ctx, "buddy-actions", "spell_toolkit", &emptypb.Empty{}, book) != nil {
		return gripUnknown
	}
	return observedTitanGrip(book, s.state.SessionId, s.selfGUID)
}

// The spell toolkit reports every received learned ID, including passives.
// Its initial or differently bound view cannot prove absence of Titan's Grip.
func observedTitanGrip(book *actionsv1.SpellToolkitState, sid string, self uint64) titanGrip {
	if book.GetSessionId() != sid || book.GetSelfGuid() != self || !book.GetSpellbookKnown() || book.GetSpellbookRevision() == 0 {
		return gripUnknown
	}
	for _, spell := range book.Spells {
		if spell.GetSpellId() == 46917 {
			return gripPresent
		}
	}
	return gripAbsent
}

func alwaysStowsOffhand(m itemMetadata) bool {
	return m.class == 2 && (m.subclass == 6 || m.subclass == 10 || m.subclass == 20)
}

func changesHandConfiguration(incoming, current itemMetadata) bool {
	return incoming.inventoryType == 17 || current.inventoryType == 17 || alwaysStowsOffhand(incoming)
}

// Player::AutoUnequipOffhandIfNeed forces polearms, staves and fishing poles
// even with Titan's Grip. A one-handed replacement can retain the same offhand.
func offhandPlan(w *worldv1.SnapshotResponse, m itemMetadata, off *worldv1.EquipmentSlotState, grip titanGrip, templates map[uint32]itemMetadata) (stow bool, reason string) {
	if off.GetItemGuid() == 0 {
		return false, ""
	}
	held := templates[off.Entry]
	if !off.MetadataKnown || off.StackCount != 1 || !held.known {
		return false, "offhand_item_metadata_required"
	}
	twoHanded := m.inventoryType == 17 || held.inventoryType == 17
	forced := alwaysStowsOffhand(m) || twoHanded && grip == gripAbsent
	if !forced && (held.inventoryType == 13 || held.inventoryType == 22) {
		skills, known := ownedSkills(w)
		if !known {
			return false, "current_dual_wield_proficiency_required"
		}
		forced = skills[dualWieldSkill] == 0
	}
	if !forced {
		if twoHanded && grip == gripUnknown {
			return false, "current_titans_grip_observation_required"
		}
		return false, ""
	}
	v, err := validateWorld(w, w.GetSelf().GetGuid())
	if err != nil {
		return true, "complete_offhand_storage_required"
	}
	if _, known := equipmentView(v); !known {
		return true, "complete_owned_hand_and_storage_view_required"
	}
	for _, bag := range v.bags {
		if !canStoreInObservedBag(held, bag, templates) {
			continue
		}
		for _, slot := range bag.Slots {
			if slot.ItemGuid == 0 {
				return true, ""
			}
		}
	}
	return true, "no_observed_compatible_free_offhand_slot"
}

// The server chooses the free stow position. Accept exactly one change to an
// otherwise empty carried slot in the predicted vector, and conserve every
// other item. Never advertise the location before both revisions confirm.
func stowedOffhand(op *operation, actual view, templates map[uint32]itemMetadata) (*inventoryv1.ItemRef, bool) {
	oldHands, ok := equipmentView(op.baseline)
	if !ok {
		return nil, false
	}
	off := oldHands[offhandSlot]
	for key, item := range actual.slots {
		if item.ItemGuid != op.receipt.DisplacedOffhandItemGuid {
			continue
		}
		empty := op.expected.slots[key]
		if empty == nil || empty.ItemGuid != 0 || !item.MetadataKnown || item.Entry != off.Entry || item.StackCount != off.StackCount {
			return nil, false
		}
		if !canStoreInObservedBag(templates[off.Entry], actual.bags[key.bag], templates) {
			return nil, false
		}
		expected := op.expected
		expected.slots = maps.Clone(expected.slots)
		expected.slots[key] = &worldv1.BackpackSlot{Bag: key.bag, Slot: key.slot, ItemGuid: off.ItemGuid, Entry: off.Entry, StackCount: off.StackCount, MetadataKnown: true}
		return ref(item), exactVector(expected, actual)
	}
	return nil, false
}

func replaceBag(v view, source, saved *worldv1.BackpackSlot, r *inventoryv1.Operation, next itemMetadata) error {
	n := r.EquipmentSlot - 18
	if _, known := containerFamily(next); !known || next.entry != saved.Entry || saved.StackCount != 1 || n < 1 || n > 4 || saved.Bag == n {
		return fail("exact_bag_and_destination_required")
	}
	old := v.bags[n]
	if old.ContainerGuid != r.DisplacedItemGuid {
		return fail("baseline_bag_destination_changed")
	}
	newSlots := make([]*worldv1.BackpackSlot, next.containerSlots)
	used := uint32(0)
	for slot := uint32(0); slot < old.SlotCount; slot++ {
		item := v.slots[slotKey{n, slot}]
		if item.ItemGuid != 0 {
			if !item.MetadataKnown || used >= next.containerSlots {
				return fail("bag_contents_do_not_fit")
			}
			moved := proto.Clone(item).(*worldv1.BackpackSlot)
			moved.Slot = used
			newSlots[used] = moved
			used++
		}
	}
	for i := used; i < next.containerSlots; i++ {
		newSlots[i] = &worldv1.BackpackSlot{Bag: n, Slot: i}
	}
	// The old bag, now empty, is stored at the vacated source position.
	if old.ContainerGuid != 0 {
		source.ItemGuid, source.Entry, source.StackCount, source.MetadataKnown = old.ContainerGuid, old.Entry, 1, true
	}
	old.ContainerGuid, old.Entry, old.MetadataKnown = saved.ItemGuid, saved.Entry, true
	old.SlotCount, old.Slots = next.containerSlots, newSlots
	return nil
}
