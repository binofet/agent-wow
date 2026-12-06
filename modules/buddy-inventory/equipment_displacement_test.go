package buddyinventory

import (
	"context"
	"encoding/binary"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	inventoryv1 "github.com/agent-wow/agent-wow/modules/buddy-inventory/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

const wornBagGUID = uint64(0x4000000000003050)

type refusedEquipmentSend struct{ *fakeInventory }

func (f refusedEquipmentSend) SendPacket(ctx context.Context, r *modv1.SendPacketRequest, opts ...grpc.CallOption) (*emptypb.Empty, error) {
	if r.Opcode == opcode.CMSGAutoequipItemSlot {
		return nil, modcb.PacketNotDispatchedError("retired writer")
	}
	return f.fakeInventory.SendPacket(ctx, r, opts...)
}

func TestNeverDispatchedSwapCannotClaimAnotherWritersMatchingInventory(t *testing.T) {
	s, f, r := filledBagFixture(t)
	s.session = refusedEquipmentSend{f}
	if _, err := s.Equip(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	op := waitInventory(t, s).Operation
	if op.Status != "BLOCKED" || op.TransportWritten || len(f.packets) != 0 {
		t.Fatal(op, f.packets)
	}
	f.mu.Lock()
	publishBagSwap(f.w, r.Source, 20)
	f.mu.Unlock()
	fresh := stateInventory(t, s).Operation
	if fresh.Status != "BLOCKED" || fresh.InventoryConfirmed || fresh.EquipmentConfirmed {
		t.Fatal("another writer's matching vector credited to unwritten operation", fresh)
	}
}

func carriedSlot(bag, slot uint32, guid uint64, entry, count uint32) *worldv1.BackpackSlot {
	return &worldv1.BackpackSlot{Bag: bag, Slot: slot, ItemGuid: guid, Entry: entry, StackCount: count, MetadataKnown: guid != 0}
}

func TestGearFromSpecializedBagProjectsAndExecutesTheSameSwap(t *testing.T) {
	const family = uint32(128) // engineering supplies
	for _, tc := range []struct {
		name                       string
		candidate, displaced       uint32
		bagKnown, destinationEmpty bool
		wantReason                 string
	}{
		{"both items fit", family, family, true, false, ""},
		{"empty equipment", family, 0, true, true, ""},
		{"displaced item cannot return", family, 0, true, false, "displaced_item_cannot_return_to_source_bag"},
		{"candidate family conflicts", 32, family, true, false, "owned_item_source_bag_family_incompatible"},
		{"source container metadata missing", family, family, false, false, "owned_item_source_bag_family_unverified"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := fixtureGear(t, !tc.destinationEmpty)
			bag := f.w.InventoryBags[1]
			bag.ContainerGuid, bag.Entry, bag.MetadataKnown, bag.SlotCount = wornBagGUID, 50200, true, 1
			source := f.w.InventoryBags[0].Slots[2]
			f.w.InventoryBags[0].Slots[2] = carriedSlot(0, 2, 0, 0, 0)
			source.Bag, source.Slot = 1, 0
			bag.Slots = []*worldv1.BackpackSlot{source}
			s.metadata[bag.Entry] = itemMetadata{known: tc.bagKnown, entry: bag.Entry, class: 1, subclass: 4, inventoryType: 18, containerSlots: 1}
			s.queried[bag.Entry] = true
			in, old := s.metadata[source.Entry], s.metadata[47]
			in.bagFamily, old.bagFamily = tc.candidate, tc.displaced
			s.metadata[source.Entry], s.metadata[47] = in, old
			st := stateInventory(t, s)
			var facts *inventoryv1.GearItemFacts
			for _, row := range st.Items {
				if row.Item.ItemGuid == source.ItemGuid {
					facts = row.GearFacts
				}
			}
			if len(facts.GetPlacements()) != 1 || len(facts.GetDestinations()) != 1 {
				t.Fatal("expected one placement and its legacy destination", facts)
			}
			p, dest := facts.Placements[0], facts.Destinations[0]
			if p.MechanicalExecutable != (tc.wantReason == "") || dest.Eligible != p.MechanicalExecutable || p.BlockedReason != tc.wantReason || dest.BlockedReason != tc.wantReason {
				t.Fatal("owned placement disagrees with physical destination", p, dest)
			}
			// An incoming loot offer has no owned source bag yet.
			eq, _ := equipmentView(s.view)
			if hypothetical := gearPlacements(f.w, in, eq, s.metadata, gripUnknown, nil)[0]; !hypothetical.MechanicalExecutable {
				t.Fatal("unowned offer inherited a carried item's family constraint", hypothetical)
			}
			r := &inventoryv1.EquipGearRequest{SessionId: "body", RequestId: "equip-special-source", Source: ref(source), EquipmentSlot: 6,
				ExpectedRevision: st.Revision, ExpectedInventoryRevision: st.InventoryRevision, ExpectedEquipmentRevision: st.EquipmentRevision, ExpectedEquippedItemGuid: st.Equipment[6].ItemGuid}
			f.afterSend = func(*modv1.SendPacketRequest) {
				f.mu.Lock()
				defer f.mu.Unlock()
				previous := f.w.SelfEquipment[6]
				bag.Slots[0] = carriedSlot(1, 0, previous.ItemGuid, previous.Entry, previous.StackCount)
				f.w.SelfEquipment[6] = &worldv1.EquipmentSlotState{Slot: 6, SlotKnown: true, ItemGuid: source.ItemGuid, Entry: source.Entry, StackCount: 1, MetadataKnown: true}
				f.w.InventoryRevision++
				f.w.SelfEquipmentRevision++
			}
			if _, err := s.EquipGear(context.Background(), r); err != nil {
				t.Fatal(err)
			}
			after := waitInventory(t, s)
			op := after.Operation
			if tc.wantReason != "" {
				if op.Status != "BLOCKED" || op.Reason != tc.wantReason || op.TransportAttempted || len(f.packets) != 0 {
					t.Fatal("unavailable placement dispatched", op, f.packets)
				}
				return
			}
			if op.Status != "CONFIRMED" || !op.InventoryConfirmed || !op.EquipmentConfirmed || !op.LeaseReleased || len(f.packets) != 1 || f.packets[0].Opcode != opcode.CMSGAutoequipItemSlot ||
				after.Equipment[6].ItemGuid != source.ItemGuid || after.InventoryBags[1].Slots[0].ItemGuid != r.ExpectedEquippedItemGuid {
				t.Fatal("swap did not conserve the worn and carried items", op, after.InventoryBags[1])
			}
		})
	}
}

func filledBagFixture(t *testing.T) (*Service, *fakeInventory, *inventoryv1.EquipRequest) {
	t.Helper()
	s, f := fixtureInventory()
	old := &worldv1.InventoryBag{Bag: 1, ContainerGuid: wornBagGUID, Entry: 4498, MetadataKnown: true, SlotCount: 6, SlotKnown: true, ContentsKnown: true}
	for i := uint32(0); i < 6; i++ {
		old.Slots = append(old.Slots, carriedSlot(1, i, 0, 0, 0))
	}
	old.Slots[2] = carriedSlot(1, 2, wornBagGUID+1, 765, 12)
	old.Slots[5] = carriedSlot(1, 5, wornBagGUID+2, 2447, 4)
	f.w.InventoryBags[1] = old
	base := s.metadata[41599]
	base.entry, base.containerSlots = 4498, 6
	s.metadata[4498], s.queried[4498] = base, true
	for _, id := range []uint32{765, 2447} {
		s.metadata[id], s.queried[id] = itemMetadata{known: true, entry: id, class: 7, bagFamily: 32}, true
	}
	r := equipRequest(t, s)
	r.ExpectedContainerGuid = wornBagGUID
	return s, f, r
}

// Simulate a new World snapshot, independently of the actuator's prediction.
// Wrath packs the previous slots 2 and 5 into 0 and 1 on the new bag.
func publishBagSwap(w *worldv1.SnapshotResponse, source *inventoryv1.ItemRef, size uint32) {
	bag := w.InventoryBags[1]
	w.InventoryBags[source.Bag].Slots[source.Slot] = carriedSlot(source.Bag, source.Slot, bag.ContainerGuid, bag.Entry, 1)
	bag.ContainerGuid, bag.Entry, bag.SlotCount = source.ItemGuid, source.Entry, size
	bag.Slots = nil
	for i := uint32(0); i < size; i++ {
		bag.Slots = append(bag.Slots, carriedSlot(1, i, 0, 0, 0))
	}
	bag.Slots[0] = carriedSlot(1, 0, wornBagGUID+1, 765, 12)
	bag.Slots[1] = carriedSlot(1, 1, wornBagGUID+2, 2447, 4)
	w.InventoryRevision++
}

func TestFilledBagEquipConservesCompactedContentsAndOldBagInOneWrite(t *testing.T) {
	s, f, r := filledBagFixture(t)
	m := s.metadata[r.Source.Entry]
	m.subclass = 2 // an herb bag, with two actual herb-family stacks
	s.metadata[r.Source.Entry] = m
	r.ExpectedRevision = stateInventory(t, s).Revision
	f.afterSend = func(*modv1.SendPacketRequest) {
		f.mu.Lock()
		defer f.mu.Unlock()
		publishBagSwap(f.w, r.Source, 20)
	}
	if _, err := s.Equip(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	st := waitInventory(t, s)
	op := st.Operation
	if op.Status != "CONFIRMED" || !op.LeaseReleased || !op.InventoryConfirmed || !op.EquipmentConfirmed || op.DisplacedItemGuid != wornBagGUID || op.ObservedInventoryRevision <= op.BaselineInventoryRevision {
		t.Fatal("incomplete bag receipt", op)
	}
	if st.InventoryBags[0].Slots[1].ItemGuid != wornBagGUID || st.InventoryBags[1].Slots[0].StackCount != 12 || st.InventoryBags[1].Slots[1].ItemGuid != wornBagGUID+2 || st.InventoryBags[1].ContainerGuid != bagGUID {
		t.Fatal("wrong conserved bag contents", st.InventoryBags)
	}
	if _, err := s.Equip(context.Background(), r); err != nil || len(f.packets) != 1 || f.packets[0].Opcode != opcode.CMSGAutoequipItemSlot || binary.LittleEndian.Uint64(f.packets[0].Payload) != bagGUID || f.packets[0].Payload[8] != 19 {
		t.Fatal("wrong packet or repeat", f.packets, err)
	}
}

func TestFilledBagEquipRejectsChangedSourceSelfNestingAndUnknownFamily(t *testing.T) {
	for _, test := range []string{"duplicate request destination", "final changed destination", "nested source", "family", "unknown family", "capacity", "second quiver"} {
		t.Run(test, func(t *testing.T) {
			s, f, r := filledBagFixture(t)
			m := s.metadata[r.Source.Entry]
			switch test {
			case "duplicate request destination":
				r.ExpectedContainerGuid++
			case "final changed destination":
				f.afterRenew = func() { f.mu.Lock(); f.w.InventoryBags[1].ContainerGuid += 7; f.mu.Unlock() }
			case "nested source":
				f.w.InventoryBags[0].Slots[1] = carriedSlot(0, 1, 0, 0, 0)
				f.w.InventoryBags[1].Slots[4] = carriedSlot(1, 4, r.Source.ItemGuid, r.Source.Entry, 1)
				r.Source.Bag, r.Source.Slot = 1, 4
			case "family":
				m.subclass = 1 // soul bag cannot receive herbs
			case "unknown family":
				m.subclass = 2
				delete(s.metadata, 765)
			case "capacity":
				m.containerSlots = 1
			case "second quiver":
				m.class, m.subclass = 11, 2
				b := &worldv1.InventoryBag{Bag: 2, SlotKnown: true, ContentsKnown: true, ContainerGuid: wornBagGUID + 20, Entry: 7371, SlotCount: 1, MetadataKnown: true, Slots: []*worldv1.BackpackSlot{carriedSlot(2, 0, 0, 0, 0)}}
				f.w.InventoryBags[2] = b
				s.metadata[7371], s.queried[7371] = itemMetadata{entry: 7371, class: 11, subclass: 3, inventoryType: 18, known: true, containerSlots: 1}, true
			}
			s.metadata[r.Source.Entry] = m
			r.ExpectedRevision = stateInventory(t, s).Revision
			if _, err := s.Equip(context.Background(), r); err != nil {
				t.Fatal(err)
			}
			st := waitInventory(t, s)
			if st.Operation.Status != "BLOCKED" || st.Operation.TransportAttempted || len(f.packets) != 0 {
				t.Fatal("unsafe bag write", st.Operation, f.packets)
			}
		})
	}
}

func TestFilledBagIncompleteOrUncertainResultCannotReplay(t *testing.T) {
	for _, why := range []string{"missing old bag", "changed count", "unrelated loss"} {
		t.Run(why, func(t *testing.T) {
			s, f, r := filledBagFixture(t)
			f.sendError = true
			f.afterSend = func(*modv1.SendPacketRequest) {
				f.mu.Lock()
				publishBagSwap(f.w, r.Source, 20)
				switch why {
				case "missing old bag":
					f.w.InventoryBags[0].Slots[1] = carriedSlot(0, 1, 0, 0, 0)
				case "changed count":
					f.w.InventoryBags[1].Slots[1].StackCount--
				case "unrelated loss":
					f.w.InventoryBags[0].Slots[0] = carriedSlot(0, 0, 0, 0, 0)
				}
				f.mu.Unlock()
				s.mu.Lock()
				s.last.cancel()
				s.mu.Unlock()
			}
			if _, err := s.Equip(context.Background(), r); err != nil {
				t.Fatal(err)
			}
			op := waitInventory(t, s).Operation
			same, err := s.Equip(context.Background(), r)
			if err != nil || same.Operation.RequestId != op.RequestId || op.Status != "OUTCOME_UNCONFIRMED" || op.InventoryConfirmed || op.TransportWritten || !op.LeaseReleased || len(f.packets) != 1 {
				t.Fatal("partial effect escaped original custody", op, err)
			}
		})
	}
}

func TestBagPlacementsRequireActualFamiliesForEveryStack(t *testing.T) {
	for _, tc := range []struct{ class, sub, family uint32 }{
		{1, 0, 0}, {1, 1, 4}, {1, 2, 32}, {1, 3, 64}, {1, 4, 128}, {1, 5, 512},
		{1, 6, 1024}, {1, 7, 8}, {1, 8, 16}, {11, 2, 1}, {11, 3, 2},
	} {
		s, f, r := filledBagFixture(t)
		next := s.metadata[r.Source.Entry]
		next.class, next.subclass = tc.class, tc.sub
		for _, id := range []uint32{765, 2447} {
			item := s.metadata[id]
			item.bagFamily = tc.family
			s.metadata[id] = item
		}
		s.metadata[r.Source.Entry] = next
		var eq [19]*worldv1.EquipmentSlotState
		ps := gearPlacements(f.w, next, eq, s.metadata, gripUnknown, nil)
		if len(ps) != 4 || !ps[0].MechanicalExecutable || ps[0].Displaced[0].ItemGuid != wornBagGUID {
			t.Fatalf("valid bag class %d subclass %d unavailable: %v", tc.class, tc.sub, ps)
		}
		if tc.family == 0 {
			continue
		}
		last := s.metadata[2447]
		last.bagFamily = tc.family ^ 0xfff
		s.metadata[2447] = last
		v, err := validateWorld(f.w, s.selfGUID)
		if err != nil {
			t.Fatal(err)
		}
		if got := bagPlacementReason(v, next, 1, nil, s.metadata); got != "bag_content_family_incompatible" {
			t.Fatalf("mismatching second stack admitted: %v, %s", tc, got)
		}
	}
}

func compoundFixture(t *testing.T) (*Service, *fakeInventory, *inventoryv1.EquipGearRequest) {
	t.Helper()
	s, f, r := fixtureWeapon(t, true)
	// One-handed main and an offhand item before the staff is equipped.
	m := s.metadata[r.Source.Entry]
	m.entry, m.inventoryType, m.subclass = 2092, 13, 15
	s.metadata[2092], s.queried[2092] = m, true
	f.w.SelfEquipment[15].Entry = 2092
	f.w.SelfEquipment[16] = &worldv1.EquipmentSlotState{Slot: 16, SlotKnown: true, ItemGuid: otherHandGUID, Entry: 51100, StackCount: 1, MetadataKnown: true}
	s.metadata[51100], s.queried[51100] = itemMetadata{known: true, entry: 51100, class: 4, inventoryType: 23}, true
	r.ExpectedOffhandItemGuid, r.RequireConservativeUpgrade = otherHandGUID, false
	r.ExpectedRevision = stateInventory(t, s).Revision
	return s, f, r
}

func publishStaffSwap(w *worldv1.SnapshotResponse, r *inventoryv1.EquipGearRequest, free uint32) {
	main, off := w.SelfEquipment[15], w.SelfEquipment[16]
	w.InventoryBags[0].Slots[r.Source.Slot] = carriedSlot(0, r.Source.Slot, main.ItemGuid, main.Entry, main.StackCount)
	w.InventoryBags[0].Slots[free] = carriedSlot(0, free, off.ItemGuid, off.Entry, 1)
	w.SelfEquipment[15] = &worldv1.EquipmentSlotState{Slot: 15, SlotKnown: true, ItemGuid: r.Source.ItemGuid, Entry: r.Source.Entry, StackCount: 1, MetadataKnown: true}
	w.SelfEquipment[16] = &worldv1.EquipmentSlotState{Slot: 16, SlotKnown: true}
	w.InventoryRevision++
	w.SelfEquipmentRevision++
}

func TestTwoHandEquipConservesBothDisplacementsWithOnePacket(t *testing.T) {
	for _, emptyMain := range []bool{false, true} {
		s, f, r := compoundFixture(t)
		free := uint32(9) // actual server-chosen location, not the first empty slot
		if emptyMain {
			free = r.Source.Slot
			f.w.SelfEquipment[15] = &worldv1.EquipmentSlotState{Slot: 15, SlotKnown: true}
			r.ExpectedEquippedItemGuid = 0
			r.ExpectedRevision = stateInventory(t, s).Revision
		}
		f.afterSend = func(*modv1.SendPacketRequest) {
			f.mu.Lock()
			defer f.mu.Unlock()
			publishStaffSwap(f.w, r, free)
		}
		if _, err := s.EquipGear(context.Background(), r); err != nil {
			t.Fatal(err)
		}
		st := waitInventory(t, s)
		op := st.Operation
		if op.Status != "CONFIRMED" || !op.LeaseReleased || !op.EquipmentConfirmed || !op.InventoryConfirmed || op.ObservedEquipmentRevision <= op.BaselineEquipmentRevision || op.ObservedInventoryRevision <= op.BaselineInventoryRevision ||
			op.StowedOffhand.GetItemGuid() != otherHandGUID || op.StowedOffhand.Slot != free || op.DisplacedItemGuid != r.ExpectedEquippedItemGuid || op.DisplacedOffhandItemGuid != otherHandGUID {
			t.Fatal("missing exact compound receipt", op)
		}
		if !emptyMain && st.InventoryBags[0].Slots[r.Source.Slot].ItemGuid != oldPantsGUID || st.Equipment[15].ItemGuid != r.Source.ItemGuid || st.Equipment[16].ItemGuid != 0 {
			t.Fatal("wrong equipped and stowed result")
		}
		if _, err := s.EquipGear(context.Background(), r); err != nil || len(f.packets) != 1 || f.packets[0].Opcode != opcode.CMSGAutoequipItemSlot || f.packets[0].Payload[8] != 15 {
			t.Fatal("compound request replayed", err, f.packets)
		}
	}
}

func TestTwoHandStowRequiresBindingSpaceAndCompleteReceipt(t *testing.T) {
	for _, mode := range []string{"no binding", "wrong offhand", "full", "new offhand after lease", "missing offhand", "unrelated overwrite", "stale equipment", "retained offhand"} {
		t.Run(mode, func(t *testing.T) {
			s, f, r := compoundFixture(t)
			blocked := true
			switch mode {
			case "no binding":
				r.ExpectedOffhandItemGuid = 0
			case "wrong offhand":
				r.ExpectedOffhandItemGuid++
			case "full":
				for i, v := range f.w.InventoryBags[0].Slots {
					if v.ItemGuid == 0 {
						f.w.InventoryBags[0].Slots[i] = carriedSlot(0, uint32(i), wornBagGUID+uint64(i), 4865, 1)
					}
				}
			case "new offhand after lease":
				f.afterRenew = func() { f.mu.Lock(); f.w.SelfEquipment[16].ItemGuid++; f.mu.Unlock() }
			default:
				blocked = false
				f.sendError = true
				f.afterSend = func(*modv1.SendPacketRequest) {
					f.mu.Lock()
					old := proto.Clone(f.w.SelfEquipment[16]).(*worldv1.EquipmentSlotState)
					publishStaffSwap(f.w, r, 9)
					switch mode {
					case "missing offhand":
						f.w.InventoryBags[0].Slots[9] = carriedSlot(0, 9, 0, 0, 0)
					case "unrelated overwrite":
						f.w.InventoryBags[0].Slots[0].StackCount++
					case "stale equipment":
						f.w.SelfEquipmentRevision--
					case "retained offhand":
						f.w.SelfEquipment[16] = old
						f.w.InventoryBags[0].Slots[9] = carriedSlot(0, 9, 0, 0, 0)
					}
					f.mu.Unlock()
					s.mu.Lock()
					s.last.cancel()
					s.mu.Unlock()
				}
			}
			r.ExpectedRevision = stateInventory(t, s).Revision
			if _, err := s.EquipGear(context.Background(), r); err != nil {
				t.Fatal(err)
			}
			op := waitInventory(t, s).Operation
			if blocked {
				if op.Status != "BLOCKED" || op.TransportAttempted || len(f.packets) != 0 {
					t.Fatal(op, f.packets)
				}
			} else {
				same, err := s.EquipGear(context.Background(), r)
				if err != nil || same.Operation.RequestId != r.RequestId || op.Status != "OUTCOME_UNCONFIRMED" || op.StowedOffhand != nil || op.TransportWritten || len(f.packets) != 1 {
					t.Fatal(op, err, f.packets)
				}
			}
		})
	}
}

func TestTwoHandPlacementDistinguishesTitansGripFromForcedStow(t *testing.T) {
	s, f, r := compoundFixture(t)
	m := s.metadata[r.Source.Entry]
	m.subclass = 8 // two-handed sword can retain the offhand with Titan's Grip
	f.w.SelfSkills[0].SkillId = 55
	v, _ := validateWorld(f.w, s.selfGUID)
	eq, _ := equipmentView(v)
	book := &actionsv1.SpellToolkitState{SessionId: "body", SelfGuid: s.selfGUID, SpellbookKnown: true, SpellbookRevision: 9, Spells: []*actionsv1.KnownSpell{{SpellId: 46917}}}
	for _, tc := range []struct {
		grip    titanGrip
		count   int
		allowed bool
	}{{gripUnknown, 1, false}, {gripAbsent, 2, true}, {observedTitanGrip(book, "body", s.selfGUID), 1, true}} {
		p := gearPlacements(f.w, m, eq, s.metadata, tc.grip, nil)[0]
		if len(p.Displaced) != tc.count || p.MechanicalExecutable != tc.allowed {
			t.Fatal(tc, p)
		}
	}
	if observedTitanGrip(book, "foreign", s.selfGUID) != gripUnknown || observedTitanGrip(book, "body", 123) != gripUnknown {
		t.Fatal("foreign talent evidence accepted")
	}
	// A legal retained offhand must also remain usable when replacing the
	// current two-hander with a one-handed weapon.
	oldMain := s.metadata[eq[mainhandSlot].Entry]
	oldMain.inventoryType, oldMain.subclass = 17, 8
	s.metadata[eq[mainhandSlot].Entry] = oldMain
	m.inventoryType, m.subclass = 21, 7
	f.w.SelfSkills[0].SkillId = 43
	p := gearPlacements(f.w, m, eq, s.metadata, gripPresent, nil)[0]
	if !p.MechanicalExecutable || len(p.Displaced) != 1 {
		t.Fatal("replacing a Titan's Grip mainhand unexpectedly blocked or stowed offhand", p)
	}
}

func TestCompoundSwapVisitAndUncorrelatedErrorKeepOriginalCustody(t *testing.T) {
	for _, change := range []string{"before write", "after write", "unsequenced inventory error"} {
		t.Run(change, func(t *testing.T) {
			s, f, r := compoundFixture(t)
			f.w.VisitRevision = 7
			r.ExpectedRevision = stateInventory(t, s).Revision
			if change == "before write" {
				f.afterRenew = func() { f.mu.Lock(); f.w.VisitRevision++; f.mu.Unlock() }
			} else {
				f.afterSend = func(*modv1.SendPacketRequest) {
					if change == "after write" {
						s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGTransferPending})
						f.mu.Lock()
						f.w.VisitRevision++
						publishStaffSwap(f.w, r, 9)
						f.mu.Unlock()
					} else {
						payload := binary.LittleEndian.AppendUint64([]byte{2}, r.Source.ItemGuid)
						payload = binary.LittleEndian.AppendUint64(payload, r.ExpectedEquippedItemGuid)
						s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGInventoryChangeFailure, Payload: append(payload, 0)})
						s.mu.Lock()
						s.last.cancel()
						s.mu.Unlock()
					}
				}
			}
			if _, err := s.EquipGear(context.Background(), r); err != nil {
				t.Fatal(err)
			}
			op := waitInventory(t, s).Operation
			if change == "before write" {
				if op.Status != "BLOCKED" || op.TransportAttempted || len(f.packets) != 0 {
					t.Fatal(op)
				}
				return
			}
			if op.Status != "OUTCOME_UNCONFIRMED" || !op.LeaseReleased || op.StowedOffhand != nil || len(f.packets) != 1 || (change == "unsequenced inventory error" && !op.ServerErrorObserved) {
				t.Fatal(op, f.packets)
			}
			next := proto.Clone(r).(*inventoryv1.EquipGearRequest)
			next.RequestId = "new-request"
			next.ExpectedRevision = stateInventory(t, s).Revision
			if _, err := s.EquipGear(context.Background(), next); err == nil || len(f.packets) != 1 {
				t.Fatal("uncertain original allowed a new mutation", err)
			}
		})
	}
}
