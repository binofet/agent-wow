package buddyinventory

import (
	"encoding/binary"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"testing"
)

func placementWorld(t *testing.T) (*worldv1.SnapshotResponse, [19]*worldv1.EquipmentSlotState, map[uint32]itemMetadata) {
	t.Helper()
	s, f := fixtureGear(t, false)
	w := f.w
	for i := range w.SelfEquipment {
		w.SelfEquipment[i] = &worldv1.EquipmentSlotState{Slot: uint32(i), SlotKnown: true}
	}
	for i := range w.SelfSkills {
		w.SelfSkills[i] = &worldv1.SkillState{Slot: uint32(i)}
	}
	for i, skill := range []uint32{173, 118, 415, 433, 136, 228} {
		w.SelfSkills[i].SkillId = skill
		w.SelfSkills[i].Value = 1
		w.SelfSkills[i].MaxValue = 300
	}
	eq, known := equipmentView(view{w: w})
	if !known {
		t.Fatal("complete fixture equipment required")
	}
	return w, eq, s.metadata
}
func TestGenericGearPlacementsCoverEveryWornSlotWithoutOwningAnOffer(t *testing.T) {
	for _, c := range []struct {
		name            string
		class, sub, inv uint32
		slots           []uint32
	}{
		{"head", 4, 1, 1, []uint32{0}}, {"neck", 4, 0, 2, []uint32{1}}, {"shoulder", 4, 1, 3, []uint32{2}},
		{"shirt", 4, 0, 4, []uint32{3}}, {"chest", 4, 1, 5, []uint32{4}}, {"robe", 4, 1, 20, []uint32{4}},
		{"waist", 4, 1, 6, []uint32{5}}, {"legs", 4, 1, 7, []uint32{6}}, {"feet", 4, 1, 8, []uint32{7}},
		{"wrist", 4, 1, 9, []uint32{8}}, {"hands", 4, 1, 10, []uint32{9}}, {"ring", 4, 0, 11, []uint32{10, 11}},
		{"trinket", 4, 0, 12, []uint32{12, 13}}, {"cloak", 4, 1, 16, []uint32{14}},
		{"main", 2, 15, 21, []uint32{15}}, {"onehand", 2, 15, 13, []uint32{15, 16}},
		{"offhand", 2, 15, 22, []uint32{16}}, {"held", 4, 0, 23, []uint32{16}}, {"shield", 4, 6, 14, []uint32{16}},
		{"wand", 2, 19, 26, []uint32{17}}, {"relic", 4, 0, 28, []uint32{17}}, {"tabard", 4, 0, 19, []uint32{18}},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, eq, templates := placementWorld(t)
			w.Self.ClassId = 9
			m := itemMetadata{known: true, entry: 50120, class: c.class, subclass: c.sub, inventoryType: c.inv, allowableClass: ^uint32(0), allowableRace: ^uint32(0), stackable: 1}
			rows := gearPlacements(w, m, eq, templates, gripUnknown, nil)
			if len(rows) != len(c.slots) {
				t.Fatal("missing physical slots", rows)
			}
			for i, p := range rows {
				if p.EquipmentSlot != c.slots[i] || !p.MechanicalExecutable || p.IncumbentItemGuid != 0 || len(p.Displaced) != 0 {
					t.Fatal("unexpected hypothetical placement", p)
				}
			}
		})
	}
}
func TestGenericGearPlacementsRetainDisplacementAndMechanicalReasons(t *testing.T) {
	w, eq, templates := placementWorld(t)
	oldMain, oldOff := uint32(51001), uint32(51002)
	templates[oldMain] = itemMetadata{known: true, class: 2, inventoryType: 13}
	templates[oldOff] = itemMetadata{known: true, class: 2, inventoryType: 22}
	eq[15].ItemGuid, eq[15].Entry, eq[15].MetadataKnown, eq[15].StackCount = oldPantsGUID, oldMain, true, 1
	eq[16].ItemGuid, eq[16].Entry, eq[16].MetadataKnown, eq[16].StackCount = otherHandGUID, oldOff, true, 1
	m := itemMetadata{known: true, entry: 50121, class: 2, subclass: 10, inventoryType: 17, allowableClass: ^uint32(0), allowableRace: ^uint32(0)}
	p := gearPlacements(w, m, eq, templates, gripUnknown, nil)[0]
	if !p.MechanicalExecutable || p.BlockedReason != "" || len(p.Displaced) != 2 || p.Displaced[0].ItemGuid != oldPantsGUID || p.Displaced[1].ItemGuid != otherHandGUID {
		t.Fatal("two displaced items were hidden", p)
	}
	m.requiredLevel = w.Self.Level + 3
	p = gearPlacements(w, m, eq, templates, gripUnknown, nil)[0]
	if p.BlockedReason != "item_required_level_not_met" || !p.ProficiencyKnown || p.RequiredProficiency != 136 || len(p.Displaced) != 2 {
		t.Fatal("future level facts inferred eligible or lost", p)
	}
	m = itemMetadata{known: true, entry: 50122, class: 4, inventoryType: 11, flags: uniqueEquippedFlag, allowableClass: ^uint32(0), allowableRace: ^uint32(0)}
	eq[11].ItemGuid, eq[11].Entry, eq[11].MetadataKnown, eq[11].StackCount = otherHandGUID, m.entry, true, 1
	p = gearPlacements(w, m, eq, templates, gripUnknown, nil)[0]
	if p.MechanicalExecutable || p.BlockedReason != "unique_item_conflicts_with_paired_slot" {
		t.Fatal("unique pair conflict lost", p)
	}
}
func TestGenericBagPlacementsDescribeActualContainersWithoutReplacingThem(t *testing.T) {
	w, eq, templates := placementWorld(t)
	m := itemMetadata{known: true, entry: 50123, class: 1, inventoryType: 18, containerSlots: 20, stackable: 1, allowableClass: ^uint32(0), allowableRace: ^uint32(0)}
	rows := gearPlacements(w, m, eq, templates, gripUnknown, nil)
	if len(rows) != 4 {
		t.Fatal(rows)
	}
	for i, p := range rows {
		old := w.InventoryBags[i+1]
		if p.EquipmentSlot != uint32(19+i) || p.IncumbentItemGuid != old.ContainerGuid {
			t.Fatal("bag identity lost", p)
		}
		if old.ContainerGuid != 0 && (!p.MechanicalExecutable || p.BlockedReason != "" || len(p.Displaced) != 1) {
			t.Fatal("occupied bag silently replaced", p)
		}
	}
	w.InventoryKnown = false
	for _, p := range gearPlacements(w, m, eq, templates, gripUnknown, nil) {
		if p.MechanicalExecutable || p.BlockedReason != "complete_current_bag_layout_required" {
			t.Fatal("unknown bag contents admitted", p)
		}
	}
}
func TestCompleteGearQueryPropertiesRetainHiddenNonzeroTerms(t *testing.T) {
	raw := weaponMetadataFrame(50124, 19, 26, 1, 3, 1600)
	at := 16 + len("Fixture") + 4
	for _, i := range []int{11, 12, 13, 14, 15, 16, 17, 18} {
		binary.LittleEndian.PutUint32(raw[at+i*4:], uint32(i+1))
	}
	tail := len(raw) - 29*4
	for _, i := range []int{7, 8, 9, 10, 12, 13, 14, 16, 18, 20, 22, 23, 26, 27} {
		binary.LittleEndian.PutUint32(raw[tail+i*4:], uint32(i+1))
	}
	m, e := parseItemMetadata(raw)
	if e != nil {
		t.Fatal(e)
	}
	p := gearTemplate(m).QueryProperties
	if !p.Known || p.RequiredSpell != 14 || p.MaxCount != 19 || p.BlockValue != 10 || p.ItemSet != 11 || p.Area != 13 || p.Map != 14 || p.BagFamily != 15 || p.ItemLimitCategory != 28 || len(p.SocketColors) != 3 || p.SocketColors[0] != 17 || p.SocketBonus != 23 || p.GemProperties != 24 || len(p.PrefixWords) != 22 || len(p.TrailingWords) != 29 {
		t.Fatal("full query property projection lost facts", p)
	}
	if gearTemplate(m).ComparisonPropertiesKnown {
		t.Fatal("descriptive terms were mistaken for valued properties")
	}
	p.SocketColors[0] = 0
	if gearTemplate(m).QueryProperties.SocketColors[0] != 17 {
		t.Fatal("returned property aliases parser")
	}
}

func TestRollJoinedPlacementFactsRefuseLoadoutChangeDuringQuery(t *testing.T) {
	const entry = uint32(50125)
	s, f, _ := newRollTest(t)
	f.afterSend = func(packet *modv1.SendPacketRequest) {
		if packet.Opcode == opcode.CMSGItemQuerySingle {
			rollTestPacket(t, s, opcode.SMSGItemQuerySingleResponse, rollMetadataWire(entry))
			f.w.SelfEquipmentRevision++
		}
	}
	rollTestPacket(t, s, opcode.SMSGLootStartRoll, rollTestOffer(rollTestGUID, entry, 0, 0, 60000, 15))
	out := readRollTest(t, s)
	if out.Reason != "gear_placement_observation_changed" || len(out.Metadata) != 0 || len(out.GearTemplates) != 0 || len(out.GearPlacements) != 0 || out.InventoryKnown {
		t.Fatal("query fact joined to stale loadout", out)
	}
}

func TestRollJoinedPlacementFactsMarkChangedOfferViewUnavailable(t *testing.T) {
	const entry = uint32(50126)
	s, f, _ := newRollTest(t)
	f.afterSend = func(packet *modv1.SendPacketRequest) {
		if packet.Opcode == opcode.CMSGItemQuerySingle {
			rollTestPacket(t, s, opcode.SMSGItemQuerySingleResponse, rollMetadataWire(entry))
			rollTestPacket(t, s, opcode.SMSGLootStartRoll, rollTestOffer(rollTestGUID+1, entry, 1, 0, 60000, 15))
		}
	}
	rollTestPacket(t, s, opcode.SMSGLootStartRoll, rollTestOffer(rollTestGUID, entry, 0, 0, 60000, 15))
	out := readRollTest(t, s)
	if out.Reason != "gear_placement_observation_changed" || len(out.Metadata) != 0 || out.EquipmentKnown || len(out.GearTemplates) != 0 {
		t.Fatal("changed offer view appeared healthy legacy data", out)
	}
}
