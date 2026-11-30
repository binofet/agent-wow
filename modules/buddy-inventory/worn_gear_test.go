package buddyinventory

import (
	"context"
	"encoding/binary"
	"testing"

	inventoryv1 "github.com/agent-wow/agent-wow/modules/buddy-inventory/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func TestEquipPreviouslyOmittedWornSlots(t *testing.T) {
	for _, tc := range []struct {
		name                                         string
		entry, class, subclass, invType, slot, skill uint32
	}{
		{"Gem of Trapped Innocents", 23057, 4, 0, 2, 1, 0},
		{"Recruit's Shirt", 38, 4, 0, 4, 3, 0},
		{"Eye of the Dead in first trinket", 23047, 4, 0, 12, 12, 0},
		{"Scarab Brooch in second trinket", 21625, 4, 0, 12, 13, 0},
		{"Libram of Light", 23006, 4, 7, 28, 17, 0},
		{"Flawless Arcanite Rifle", 16007, 2, 3, 26, 17, 46},
		{"Guild Tabard", 5976, 4, 0, 19, 18, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := fixtureGear(t, false)
			f.w.Self.ClassId, f.w.Self.Level = 2, 60
			if tc.skill != 0 {
				f.w.Self.ClassId = 1
				f.w.SelfSkills[0].SkillId = tc.skill
			}
			carried := f.w.InventoryBags[0].Slots[2]
			carried.Entry = tc.entry
			m := itemMetadata{known: true, entry: tc.entry, class: tc.class, subclass: tc.subclass, inventoryType: tc.invType,
				requiredLevel: 1, allowableClass: ^uint32(0), allowableRace: ^uint32(0), stackable: 1}
			m.hasSpell = tc.invType == 12 || tc.invType == 28
			s.metadata[tc.entry], s.queried[tc.entry] = m, true
			if tc.slot == 13 {
				// This must replace only the selected trinket, returning it to the source bag slot.
				f.w.SelfEquipment[13] = &worldv1.EquipmentSlotState{Slot: 13, SlotKnown: true, ItemGuid: oldPantsGUID, Entry: 23047, StackCount: 1, MetadataKnown: true}
				old := m
				old.entry = 23047
				s.metadata[old.entry], s.queried[old.entry] = old, true
			}
			st := stateInventory(t, s)
			displaced := st.Equipment[tc.slot].ItemGuid
			var advertised bool
			for _, item := range st.Items {
				if item.Item.ItemGuid == carried.ItemGuid {
					for _, d := range item.GetGearFacts().GetDestinations() {
						advertised = advertised || d.Eligible && d.EquipmentSlot == tc.slot && d.ExpectedEquippedItemGuid == displaced
					}
				}
			}
			if !advertised {
				t.Fatalf("no eligible destination %d for %d", tc.slot, tc.entry)
			}
			q := &inventoryv1.EquipGearRequest{SessionId: st.SessionId, RequestId: "exact-worn-slot", Source: ref(carried),
				ExpectedRevision: st.Revision, ExpectedInventoryRevision: st.InventoryRevision, ExpectedEquipmentRevision: st.EquipmentRevision,
				EquipmentSlot: tc.slot, ExpectedEquippedItemGuid: displaced}
			gearProof(s, f)
			if _, err := s.EquipGear(context.Background(), q); err != nil {
				t.Fatal(err)
			}
			st = waitInventory(t, s)
			if st.Operation.Status != "CONFIRMED" || !st.Operation.EquipmentConfirmed || !st.Operation.InventoryConfirmed ||
				st.Equipment[tc.slot].ItemGuid != carried.ItemGuid || st.InventoryBags[0].Slots[2].ItemGuid != displaced {
				t.Fatal(st.Operation)
			}
			if len(f.packets) != 1 || f.packets[0].Opcode != opcode.CMSGAutoequipItemSlot || len(f.packets[0].Payload) != 9 ||
				binary.LittleEndian.Uint64(f.packets[0].Payload) != carried.ItemGuid || uint32(f.packets[0].Payload[8]) != tc.slot {
				t.Fatal("unexpected physical equip", f.packets)
			}
			if _, err := s.EquipGear(context.Background(), q); err != nil || len(f.packets) != 1 {
				t.Fatal("replayed equip", err, f.packets)
			}
		})
	}
}

func TestWornGearKeepsRelicClassWeaponSkillAndUniquePairChecks(t *testing.T) {
	for _, kind := range []string{"relic class changed", "ranged skill lost", "duplicate unique trinket"} {
		t.Run(kind, func(t *testing.T) {
			s, f := fixtureGear(t, false)
			carried := f.w.InventoryBags[0].Slots[2]
			m := itemMetadata{known: true, entry: carried.Entry, class: 4, allowableClass: ^uint32(0), allowableRace: ^uint32(0), stackable: 1}
			slot := uint32(17)
			switch kind {
			case "relic class changed":
				m.subclass, m.inventoryType, f.w.Self.ClassId = 7, 28, 2
				f.afterRenew = func() { f.mu.Lock(); defer f.mu.Unlock(); f.w.Self.ClassId = 5 }
			case "ranged skill lost":
				m.class, m.subclass, m.inventoryType, f.w.SelfSkills[0].SkillId = 2, 3, 26, 46
				f.afterRenew = func() { f.mu.Lock(); defer f.mu.Unlock(); f.w.SelfSkills[0].Value = 0 }
			case "duplicate unique trinket":
				m.inventoryType, m.flags, slot = 12, uniqueEquippedFlag, 13
				f.w.SelfEquipment[12] = &worldv1.EquipmentSlotState{Slot: 12, SlotKnown: true, ItemGuid: oldPantsGUID, Entry: carried.Entry, StackCount: 1, MetadataKnown: true}
			}
			s.metadata[m.entry] = m
			st := stateInventory(t, s)
			q := &inventoryv1.EquipGearRequest{SessionId: st.SessionId, RequestId: "worn-destination", Source: ref(carried), EquipmentSlot: slot,
				ExpectedRevision: st.Revision, ExpectedInventoryRevision: st.InventoryRevision, ExpectedEquipmentRevision: st.EquipmentRevision}
			if _, err := s.EquipGear(context.Background(), q); err != nil {
				t.Fatal(err)
			}
			st = waitInventory(t, s)
			if st.Operation.Status != "BLOCKED" || len(f.packets) != 0 || (kind != "duplicate unique trinket" && f.renewals != 1) {
				t.Fatal("ineligible gear reached writer or missed final check", st.Operation, f.packets, f.renewals)
			}
		})
	}
	if equipGearPacket(breechesGUID, 19) != nil || equipGearPacket(breechesGUID, 256) != nil {
		t.Fatal("bag or out-of-range destination encoded as a worn slot")
	}
}
