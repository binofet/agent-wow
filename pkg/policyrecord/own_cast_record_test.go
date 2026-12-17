package policyrecord

import (
	"testing"
)

// The body's own cast and global cooldown, carried into recorded rows exactly
// as the tick's observation reported them. Absent stays absent (nil); a
// recorded zero is a real observed zero, never an invented one.

// selfCastingRaw returns the encounter fixture with the body's own cast facts
// in the shape the runtime's observation converter emits: uint32 as float64,
// uint64 as a string, unpopulated presence fields omitted.
func selfCastingRaw(t *testing.T, mutate func(self map[string]any, spells map[string]any)) map[string]any {
	t.Helper()
	raw := encounterFixture()
	players := raw["players"].(map[string]any)
	self := players["5"].(map[string]any)
	spells := raw["spells"].(map[string]any)
	if mutate != nil {
		mutate(self, spells)
	}
	return raw
}

func TestSelfCastingAndGCDRecordedFromObservation(t *testing.T) {
	raw := selfCastingRaw(t, func(self map[string]any, spells map[string]any) {
		self["casting"] = map[string]any{"spellId": float64(10916), "remainingMs": float64(1200), "targetGuid": "3"}
		self["gcdRemainingMs"] = float64(1500)
		spells["133"].(map[string]any)["cooldownRemainingMs"] = float64(240000)
	})
	obs, _ := NewEncounter(DefaultUnitSlots).Observe(1, 0, raw)
	if obs.Self.Casting == nil || obs.Self.Casting.Spell != 10916 ||
		obs.Self.Casting.RemainingMs == nil || *obs.Self.Casting.RemainingMs != 1200 ||
		obs.Self.Casting.Target == nil {
		t.Fatalf("the body's own cast was not recorded: %+v", obs.Self.Casting)
	}
	if obs.Self.GCDMs == nil || *obs.Self.GCDMs != 1500 {
		t.Fatalf("the body's GCD was not recorded: %v", obs.Self.GCDMs)
	}
	var spell *Spell
	for i := range obs.Spells {
		if obs.Spells[i].ID == 133 {
			spell = &obs.Spells[i]
		}
	}
	if spell == nil || spell.RemainingMs == nil || *spell.RemainingMs != 240000 {
		t.Fatalf("the spell cooldown was not recorded: %+v", spell)
	}

	// Absent stays absent: no casting, no GCD, no cooldown.
	obs, _ = NewEncounter(DefaultUnitSlots).Observe(1, 0, encounterFixture())
	if obs.Self.Casting != nil {
		t.Fatalf("an absent cast was recorded: %+v", obs.Self.Casting)
	}
	if obs.Self.GCDMs != nil {
		t.Fatalf("an absent GCD was recorded: %v", obs.Self.GCDMs)
	}
	for i := range obs.Spells {
		if obs.Spells[i].ID == 133 && obs.Spells[i].RemainingMs != nil {
			t.Fatalf("an absent spell cooldown was recorded: %v", *obs.Spells[i].RemainingMs)
		}
	}

	// A recorded zero is a real observed zero.
	raw = selfCastingRaw(t, func(self map[string]any, _ map[string]any) {
		self["gcdRemainingMs"] = float64(0)
	})
	obs, _ = NewEncounter(DefaultUnitSlots).Observe(1, 0, raw)
	if obs.Self.GCDMs == nil || *obs.Self.GCDMs != 0 {
		t.Fatalf("an observed zero GCD was not recorded: %v", obs.Self.GCDMs)
	}

	// A channel cast carries no remaining time.
	raw = selfCastingRaw(t, func(self map[string]any, _ map[string]any) {
		self["casting"] = map[string]any{"spellId": float64(12051), "targetGuid": "3"}
	})
	obs, _ = NewEncounter(DefaultUnitSlots).Observe(1, 0, raw)
	if obs.Self.Casting == nil || obs.Self.Casting.Spell != 12051 || obs.Self.Casting.RemainingMs != nil {
		t.Fatalf("a channel cast was not recorded correctly: %+v", obs.Self.Casting)
	}

	// protojson emits uint32 as a string; the recorded value is the same.
	raw = selfCastingRaw(t, func(self map[string]any, _ map[string]any) {
		self["casting"] = map[string]any{"spellId": "10916", "remainingMs": "1200", "targetGuid": "3"}
		self["gcdRemainingMs"] = "1500"
	})
	obs, _ = NewEncounter(DefaultUnitSlots).Observe(1, 0, raw)
	if obs.Self.Casting == nil || obs.Self.Casting.Spell != 10916 ||
		obs.Self.Casting.RemainingMs == nil || *obs.Self.Casting.RemainingMs != 1200 {
		t.Fatalf("a string-shaped cast was not recorded: %+v", obs.Self.Casting)
	}
	if obs.Self.GCDMs == nil || *obs.Self.GCDMs != 1500 {
		t.Fatalf("a string-shaped GCD was not recorded: %v", obs.Self.GCDMs)
	}
}

// TestRecordedEpisodeWithOwnCastValidates writes an episode whose rows carry
// the body's own cast facts and checks that policyrecord.Validate accepts it
// and counts the new fields as covered.
func TestRecordedEpisodeWithOwnCastValidates(t *testing.T) {
	root := t.TempDir()
	r, err := Open(Options{Root: root, Raw: true, Block: true}, "5")
	if err != nil {
		t.Fatal(err)
	}
	r.Begin(header("owncast"))
	r.Write(SlotRecord{T: "slot", Table: "unit", Op: "assign", Slot: 0, GUID: "5"})
	r.Write(SlotRecord{T: "slot", Table: "unit", Op: "assign", Slot: 1, GUID: "3"})

	raw := selfCastingRaw(t, func(self map[string]any, spells map[string]any) {
		self["casting"] = map[string]any{"spellId": float64(10916), "remainingMs": float64(1200), "targetGuid": "3"}
		self["gcdRemainingMs"] = float64(1500)
		spells["133"].(map[string]any)["cooldownRemainingMs"] = float64(240000)
	})
	obs, slots := NewEncounter(DefaultUnitSlots).Observe(1, 0, raw)
	for _, slot := range slots {
		r.Write(slot)
	}
	rec1 := row(1)
	rec1.Obs = obs
	r.Write(rec1)
	// A second tick with the facts absent: absent stays absent in the record.
	obs2, _ := NewEncounter(DefaultUnitSlots).Observe(2, 250, encounterFixture())
	rec2 := row(2)
	rec2.Obs = obs2
	r.Write(rec2)
	r.Close("test")

	report, err := Validate(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Problems) != 0 {
		t.Fatalf("validate problems: %v", report.Problems)
	}
	if report.Rows != 2 || report.Ends["test"] != 1 {
		t.Fatalf("report rows=%d ends=%v", report.Rows, report.Ends)
	}
	// The first row carried the facts; the second did not. Coverage counts
	// rows where each field was known.
	if report.Coverage["self.casting"] != 1 {
		t.Fatalf("self.casting coverage = %d, want 1", report.Coverage["self.casting"])
	}
	if report.Coverage["self.gcd_remaining_ms"] != 1 {
		t.Fatalf("self.gcd_remaining_ms coverage = %d, want 1", report.Coverage["self.gcd_remaining_ms"])
	}
}

func TestSelfCastingTargetOnlyInHostilePlayersKeepsSlot(t *testing.T) {
	raw := selfCastingRaw(t, func(self, _ map[string]any) {
		self["casting"] = map[string]any{"spellId": float64(133), "targetGuid": "201"}
	})
	hostiles := map[string]any{"201": map[string]any{"guid": "201", "present": true, "healthKnown": true, "health": float64(500)}}
	raw["hostilePlayers"] = hostiles
	e := NewEncounter(DefaultUnitSlots)
	previous := -1
	for tick := uint64(1); tick <= 2; tick++ {
		o, _ := e.Observe(tick, int64(tick)*100, raw)
		slot, ok := e.Units.Lookup(201)
		if !ok || o.Self.Casting == nil || o.Self.Casting.Target == nil || *o.Self.Casting.Target != slot || slot == 0 || previous != -1 && slot != previous {
			t.Fatalf("lost hostile cast target at tick %d: slot=%d, cast=%+v", tick, slot, o.Self.Casting)
		}
		found := 0
		for _, u := range o.Units {
			if u.Slot == slot {
				found++
				if u.Kind != "player" || u.Hostile == nil || !*u.Hostile || u.HP == nil || *u.HP != 500 {
					t.Fatal("missing hostile player attributes", u)
				}
			}
		}
		if found != 1 {
			t.Fatalf("found %d units for the target", found)
		}
		previous = slot
		hostiles["105"] = map[string]any{"guid": "105", "present": true}
	}
}
