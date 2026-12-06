package buddyinventory

import (
	"encoding/binary"
	"encoding/json"
	"math"
	"testing"

	inventoryv1 "github.com/agent-wow/agent-wow/modules/buddy-inventory/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/spellcatalog"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func TestGearTemplateRetainsObservedItemSpellsAndClientDefinitions(t *testing.T) {
	raw := metadataFixture(50099, 2, 3, 26, 0)
	// Five exact 24-byte item-query spell records after rangeModifier.
	at := 16 + len("Fixture") + 4 + 88 + 8 + 24 + 28 + 12
	ids := []uint32{0, 133, 1243, math.MaxUint32, 0}
	triggers := []uint32{0, 0, 1, 2, 5}
	for i, id := range ids {
		values := []uint32{id, triggers[i], math.MaxUint32, 1234, 77, math.MaxUint32}
		for j, v := range values {
			binary.LittleEndian.PutUint32(raw[at+i*24+j*4:], v)
		}
	}
	m, err := parseItemMetadata(raw)
	if err != nil {
		t.Fatal(err)
	}
	view := gearTemplate(m)
	encoded, err := protojson.MarshalOptions{EmitDefaultValues: true}.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	var object map[string]any
	if err = json.Unmarshal(encoded, &object); err != nil {
		t.Fatal(err)
	}
	if object["itemSpellsKnown"] != true {
		t.Fatal("complete item-query spell slots were lost")
	}
	rows, ok := object["itemSpells"].([]any)
	if !ok || len(rows) != 5 {
		t.Fatal("all five slots, including empty ones, required", object)
	}
	for i, row := range rows {
		r := row.(map[string]any)
		if r["slot"] != float64(i) || r["spellId"] != float64(ids[i]) || r["trigger"] != float64(triggers[i]) || r["charges"] != float64(-1) || r["cooldownMs"] != float64(1234) || r["category"] != float64(77) || r["categoryCooldownMs"] != float64(-1) {
			t.Fatal("query facts changed", r)
		}
		definition, known := spellcatalog.Default().Lookup(ids[i])
		known = known && ids[i] != 0
		if r["clientDefinitionKnown"] != known {
			t.Fatal("missing definition inferred", r)
		}
		effects := r["effects"].([]any)
		if !known {
			if len(effects) != 0 || r["clientBuild"] != float64(0) {
				t.Fatal("unknown/empty slot acquired a client definition", r)
			}
			continue
		}
		if r["clientBuild"] != float64(12340) || len(effects) != len(definition.Effects) {
			t.Fatal("client provenance/effect count lost", r)
		}
		for j, e := range definition.Effects {
			got := effects[j].(map[string]any)
			for name, want := range map[string]float64{"kind": float64(e.Kind), "aura": float64(e.Aura), "points": float64(e.Points), "dice": float64(e.Dice), "miscValue": float64(e.Misc), "perLevel": e.PerLevel, "targetA": float64(e.A), "targetB": float64(e.B), "triggerSpell": float64(e.Trigger)} {
				if got[name] != want {
					t.Fatalf("definition %s changed: %v != %v", name, got[name], want)
				}
			}
		}
	}
	if m.onUseSpells[1] != 133 || m.onUseSpells[2] != 0 || m.onUseSpells[3] != 0 {
		t.Fatal("new observation changed old on-use classification")
	}
	var roundTrip inventoryv1.GearTemplate
	if err = protojson.Unmarshal(encoded, &roundTrip); err != nil || !proto.Equal(view, &roundTrip) {
		t.Fatal("reflected JSON did not round trip", err)
	}
	for n := 0; n < len(raw); n++ {
		partial, _ := parseItemMetadata(raw[:n])
		p, _ := protojson.Marshal(gearTemplate(partial))
		var v map[string]any
		json.Unmarshal(p, &v)
		if v["itemSpellsKnown"] == true {
			t.Fatalf("partial query claimed complete spell facts at %d", n)
		}
	}
}

func TestRollGearTemplatesUseOnlyCurrentSolicitedCompleteQueryFacts(t *testing.T) {
	const entry = uint32(99071)
	s, f, _ := newRollTest(t)
	wire := rollMetadataWire(entry)
	// The observed ranged modifier is a finite mechanical fact, not a ban on comparison.
	rangeAt := 16 + len("Fixture") + 4 + 88 + 16 + 8 + 24 + 28 + 8
	binary.LittleEndian.PutUint32(wire[rangeAt:], math.Float32bits(1.25))
	f.afterSend = func(packet *modv1.SendPacketRequest) {
		if packet.Opcode == opcode.CMSGItemQuerySingle {
			rollTestPacket(t, s, opcode.SMSGItemQuerySingleResponse, wire)
		}
	}
	rollTestPacket(t, s, opcode.SMSGLootStartRoll, rollTestOffer(rollTestGUID, entry, 0, 0, 60000, 15))
	state := readRollTest(t, s)
	got := state.GearTemplates["99071"]
	if got == nil || !got.Available || !got.ItemSpellsKnown || got.RangeModifier != 1.25 || len(got.ItemSpells) != 5 || got.ItemSpells[0].SpellId != 868 || got.ItemSpells[0].Trigger != 2 {
		t.Fatal("current offered query facts absent", state)
	}
	got.ItemSpells[0].SpellId = 1
	again := readRollTest(t, s).GearTemplates["99071"]
	if again == nil || again.ItemSpells[0].SpellId != 868 {
		t.Fatal("returned view mutated cache", again)
	}
	s.mu.Lock()
	s.metadata[99072] = s.metadata[entry]
	s.queried[99072] = true
	s.mu.Unlock()
	if readRollTest(t, s).GearTemplates["99072"] != nil {
		t.Fatal("unrelated cached template leaked into offer view")
	}
	// A valid new World visit during query invalidates this view's joined facts.
	other, peer, _ := newRollTest(t)
	peer.afterSend = func(packet *modv1.SendPacketRequest) {
		if packet.Opcode == opcode.CMSGItemQuerySingle {
			rollTestPacket(t, other, opcode.SMSGItemQuerySingleResponse, wire)
			rollTestPacket(t, other, opcode.SMSGNewWorld, make([]byte, 20))
		}
	}
	rollTestPacket(t, other, opcode.SMSGLootStartRoll, rollTestOffer(rollTestGUID, entry, 0, 0, 60000, 15))
	if view := readRollTest(t, other); len(view.GearTemplates) != 0 {
		t.Fatal("old query facts crossed visit", view)
	}
}

func TestGearWeaponCoverageAllowsRepresentedRangeButRefusesHiddenProperties(t *testing.T) {
	raw := weaponMetadataFrame(50098, 19, 26, 10, 20, 1600)
	at := 16 + len("Fixture") + 4
	rangeAt := at + 88 + 8 + 24 + 28 + 8
	binary.LittleEndian.PutUint32(raw[rangeAt:], math.Float32bits(1.5))
	binary.LittleEndian.PutUint32(raw[at+88+8+8:], 6) // observed magic damage school
	full, err := parseItemMetadata(raw)
	if err != nil || !gearTemplate(full).WeaponComparisonKnown || gearTemplate(full).RangeModifier != 1.5 {
		t.Fatal("represented range/damage rejected", full, err)
	}
	for name, mutate := range map[string]func([]byte){
		"set":     func(p []byte) { binary.LittleEndian.PutUint32(p[len(p)-29*4+10*4:], 1) },
		"area":    func(p []byte) { binary.LittleEndian.PutUint32(p[len(p)-29*4+12*4:], 1) },
		"unique":  func(p []byte) { binary.LittleEndian.PutUint32(p[at+18*4:], 1) },
		"scaling": func(p []byte) { binary.LittleEndian.PutUint32(p[at+88:], 1) },
	} {
		t.Run(name, func(t *testing.T) {
			p := append([]byte(nil), raw...)
			mutate(p)
			m, e := parseItemMetadata(p)
			if e != nil || gearTemplate(m).WeaponComparisonKnown {
				t.Fatal("unrepresented benefit claimed covered", m, e)
			}
		})
	}
}

func TestArmorComparisonCoverageRetainsHiddenPropertyBarriers(t *testing.T) {
	raw := metadataFixture(50101, 4, 3, 5, 0)
	at := 16 + len("Fixture") + 4
	binary.LittleEndian.PutUint32(raw[at+19*4:], 1)
	m, err := parseItemMetadata(raw)
	if err != nil || !gearTemplate(m).ComparisonPropertiesKnown || gearTemplate(m).WeaponComparisonKnown {
		t.Fatal("plain armor coverage missing or mislabeled weapon", m, err)
	}
	for _, index := range []int{10, 12, 13, 27} {
		p := append([]byte(nil), raw...)
		binary.LittleEndian.PutUint32(p[len(p)-29*4+index*4:], 1)
		hidden, e := parseItemMetadata(p)
		if e != nil || gearTemplate(hidden).ComparisonPropertiesKnown {
			t.Fatal("hidden armor property claimed covered", index, hidden, e)
		}
	}
	partial, _ := parseItemMetadata(raw[:len(raw)-1])
	if gearTemplate(partial).ComparisonPropertiesKnown {
		t.Fatal("partial armor query claimed coverage")
	}
}
