package buddyinventory

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"os/exec"
	"strconv"
	"testing"

	inventoryv1 "github.com/agent-wow/agent-wow/modules/buddy-inventory/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/encoding/protojson"
)

// Both replies use synthetic item identities. The first has an on-equip
// damage/healing aura. The displaced wand instead lists Intellect and Spirit.
func wandQueryFixture(entry uint32, passive bool) []byte {
	const prefix = 16 + len("Fixture") + 4
	minimum, maximum, school := float32(44), float32(82), uint32(2)
	if passive {
		minimum, maximum, school = 65, 122, 6
	}
	wire := weaponMetadataFrame(entry, 19, 26, minimum, maximum, 1600)
	damage := prefix + 88 + 8
	if !passive {
		binary.LittleEndian.PutUint32(wire[prefix+21*4:], 2)
		var stats []byte
		for _, word := range []uint32{5, 6, 6, 3} {
			stats = binary.LittleEndian.AppendUint32(stats, word)
		}
		wire = append(wire[:prefix+88], append(stats, wire[prefix+88:]...)...)
		damage += len(stats)
	}
	binary.LittleEndian.PutUint32(wire[damage+8:], school)
	rangeModifier := damage + 24 + 28 + 8
	binary.LittleEndian.PutUint32(wire[rangeModifier:], math.Float32bits(100))
	if passive {
		spell := rangeModifier + 4
		binary.LittleEndian.PutUint32(wire[spell:], 9342)
		binary.LittleEndian.PutUint32(wire[spell+4:], 1)
		binary.LittleEndian.PutUint32(wire[spell+12:], math.MaxUint32)
		binary.LittleEndian.PutUint32(wire[spell+20:], math.MaxUint32)
	}
	return wire
}

func TestWandFullBundleNeedsAndEquipsTheSameUpgrade(t *testing.T) {
	const candidate, worn = 99075, 99076
	ctx := context.Background()
	s, f, _ := newRollTest(t)
	f.a.Position.MapId = f.w.Self.MapId
	f.w.Self.ClassId, f.w.Self.Level = 9, 55
	f.w.SelfSkills[0] = &worldv1.SkillState{Slot: 0, SkillId: 228, Value: 145, MaxValue: 275}
	f.w.SelfEquipment[6] = &worldv1.EquipmentSlotState{Slot: 6, SlotKnown: true}
	f.w.SelfEquipment[17] = &worldv1.EquipmentSlotState{Slot: 17, SlotKnown: true, ItemGuid: oldPantsGUID, Entry: worn, StackCount: 1, MetadataKnown: true, EnhancementsKnown: true, DurabilityKnown: true, Durability: 22, MaxDurability: 25}
	f.w.InventoryBags[0].Slots[1] = &worldv1.BackpackSlot{Slot: 1}
	f.w.InventoryBags[0].Slots[2] = &worldv1.BackpackSlot{Slot: 2}
	f.afterSend = func(packet *modv1.SendPacketRequest) {
		if packet.Opcode == opcode.CMSGItemQuerySingle {
			entry := binary.LittleEndian.Uint32(packet.Payload)
			if entry == candidate || entry == worn {
				rollTestPacket(t, s, opcode.SMSGItemQuerySingleResponse, wandQueryFixture(entry, entry == candidate))
			}
		}
	}
	rollTestPacket(t, s, opcode.SMSGLootStartRoll, rollTestOffer(rollTestGUID, candidate, 0, 0, 60000, 15))
	view := readRollTest(t, s)
	seen := map[uint32]bool{}
	for _, item := range view.Metadata {
		if item.ItemId != candidate && item.ItemId != worn {
			continue // The same response can include an unrelated carried item still awaiting its reply.
		}
		seen[item.ItemId] = true
		facts := view.GearTemplates[strconv.FormatUint(uint64(item.ItemId), 10)]
		if item.WeaponComparisonKnown || !facts.GetWeaponComparisonKnown() || facts.GetRangeModifier() != 100 {
			t.Fatal("represented range must remain distinct from legacy comparison coverage", item, facts)
		}
	}
	if !seen[candidate] || !seen[worn] {
		t.Fatal("both solicited wand replies required", view.Metadata)
	}
	bundle, err := exec.Command("python3", "-B", "../../dev/encounter-bundle").Output()
	if err != nil {
		t.Fatal(err)
	}
	host, err := behavior.NewSession(ctx, "body", string(bundle))
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	enqueue := func(kind string, value map[string]any) string {
		t.Helper()
		seq, err := host.Enqueue(behavior.Event{Kind: kind, Value: value})
		if err != nil {
			t.Fatal(err)
		}
		return strconv.FormatUint(seq, 10)
	}
	decide := func(kind, seq string) behavior.Decision {
		t.Helper()
		d, err := host.Decide(ctx, map[string]any{"kind": kind, "observationSequence": seq})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	roll := decide("loot_roll", enqueue("loot_roll_observation", gearTestValue(t, view)))
	action, _ := roll.Output["action"].(map[string]any)
	if action["choice"] != "need" || action["itemEntry"] != float64(candidate) {
		t.Fatal("default Warlock did not Need the observed upgrade", roll.Output)
	}
	comparison := roll.Output["lootRollAssessment"].(map[string]any)["comparison"].(map[string]any)
	if comparison["spellPowerGain"] != float64(13) || comparison["scoreGain"] != 51.0625 {
		t.Fatal("wrong canonical role valuation", comparison)
	}
	// Acquiring the item in a later inventory update runs the same comparison.
	f.w.InventoryRevision++
	f.w.InventoryBags[0].Slots[2] = &worldv1.BackpackSlot{Slot: 2, ItemGuid: breechesGUID, Entry: candidate, StackCount: 1, MetadataKnown: true, EnhancementsKnown: true, DurabilityKnown: true, Durability: 22, MaxDurability: 25}
	encounter := map[string]any{"sessionId": "body", "selfGuid": "6", "mapId": 389, "visitId": "1", "worldObservationRevision": "1", "hostOwned": true,
		"players": map[string]any{"6": map[string]any{"guid": "6", "present": true, "aliveKnown": true, "alive": true, "combatKnown": true, "inCombat": false, "movementKnown": true, "moving": false}}}
	observeGear := func() behavior.Decision {
		enqueue("inventory_observation", gearTestValue(t, stateInventory(t, s)))
		return decide("encounter", enqueue("encounter_observation", encounter))
	}
	incomplete := stateInventory(t, s)
	incomplete.GearContext.Templates[strconv.Itoa(candidate)].ItemSpellsKnown = false
	enqueue("inventory_observation", gearTestValue(t, incomplete))
	unresolved := decide("encounter", enqueue("encounter_observation", encounter))
	status := unresolved.Output["equipment"].(map[string]any)
	if unresolved.Output["action"] != nil || status["phase"] != "equipment_comparison_unresolved" ||
		status["assessment"].(map[string]any)["reason"] != "item_spell_slots_unknown" {
		t.Fatal("missing spell coverage reported as a definite gear choice", unresolved.Output)
	}
	equip := observeGear()
	action, _ = equip.Output["action"].(map[string]any)
	if action["capability"] != "equip_gear" || action["equipmentSlot"] != float64(17) {
		t.Fatal(equip.Output)
	}
	equipment := equip.Output["equipment"].(map[string]any)
	if equipment["comparison"].(map[string]any)["scoreGain"] != comparison["scoreGain"] {
		t.Fatal("Need and equipment valued the same item differently", comparison, equipment)
	}
	raw, err := json.Marshal(action)
	if err != nil {
		t.Fatal(err)
	}
	var request inventoryv1.EquipGearRequest
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(raw, &request); err != nil {
		t.Fatal(err)
	}
	gearProof(s, f)
	if _, err = s.EquipGear(ctx, &request); err != nil {
		t.Fatal(err)
	}
	after := waitInventory(t, s)
	writes := rollTestWrites(f)
	if after.Operation.Status != "CONFIRMED" || !after.Operation.EquipmentConfirmed || !after.Operation.InventoryConfirmed ||
		after.Equipment[17].ItemGuid != breechesGUID || after.InventoryBags[0].Slots[2].ItemGuid != oldPantsGUID ||
		len(writes) != 1 || writes[0].Opcode != opcode.CMSGAutoequipItemSlot || len(writes[0].Payload) != 9 ||
		binary.LittleEndian.Uint64(writes[0].Payload) != breechesGUID || writes[0].Payload[8] != 17 {
		t.Fatal(after.Operation, writes)
	}
	confirmed := observeGear()
	if confirmed.Output["equipment"].(map[string]any)["phase"] != "equipment_confirmed" {
		t.Fatal(confirmed.Output)
	}
	// A new inventory revision models a later ordinary scan with the old
	// wand carried. The completed swap must not induce a downgrade.
	f.w.InventoryRevision++
	back := observeGear()
	reverse := back.Output["equipment"].(map[string]any)
	if back.Output["action"] != nil || reverse["phase"] != "no_equipment_upgrade" {
		t.Fatal(back.Output)
	}
	assessment := reverse["assessment"].(map[string]any)
	gain := assessment["comparison"].(map[string]any)["scoreGain"].(float64)
	if assessment["itemEntry"] != float64(worn) || math.Abs(gain+51.0625) > 1e-8 {
		t.Fatal(assessment)
	}
}
