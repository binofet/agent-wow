package policyrecord

import "testing"

func TestPeerCastingSlots(t *testing.T) {
	raw := encounterFixture()
	cast := map[string]any{"spellId": float64(133), "remainingMs": float64(0), "targetGuid": "5"}
	obj(obj(raw["players"])["3"])["casting"] = cast
	raw["hostilePlayers"] = map[string]any{"8": map[string]any{"guid": "8", "present": true, "casting": map[string]any{"spellId": float64(2050), "targetGuid": "3"}}}
	enc := NewEncounter(DefaultUnitSlots)
	o, _ := enc.Observe(1, 0, raw)
	var found int
	for _, u := range o.Units {
		if u.Kind == "creature" || u.Casting == nil {
			continue
		}
		found++
		if u.Casting.Target == nil {
			t.Fatal(u)
		}
		if u.Kind == "party" && (*u.Casting.Target != 0 || u.Casting.RemainingMs == nil || *u.Casting.RemainingMs != 0) {
			t.Fatal(u)
		}
		if u.Kind == "player" && (*u.Casting.Target != 1 || u.Casting.RemainingMs != nil) {
			t.Fatal(u)
		}
	}
	if found != 2 {
		t.Fatal(found)
	}
	delete(raw, "hostilePlayers")
	cast["targetGuid"] = "8"
	o, _ = enc.Observe(2, 250, raw)
	if o.Units[0].Casting.Target != nil {
		t.Fatal("stale target")
	}
}

func TestCombatBurstRollover(t *testing.T) {
	r := &Recorder{queue: make(chan any, 1)}
	events := make([]Combat, 4096)
	slot := 0
	for i := range events {
		events[i] = Combat{T: "combat", Kind: "heal", Sequence: uint64(i + 1), Source: &slot}
	}
	if !r.Write(events) || r.Begin(Header{VisitID: "2"}) {
		t.Fatal("saturated queue accepted new header")
	}
	if r.Write(events) || r.dropped.Load() != 4097 {
		t.Fatal("dropped records counted as one batch")
	}
	got := (<-r.queue).([]Combat)
	if len(got) != len(events) || *got[4095].Source != 0 || got[4095].Sequence != 4096 {
		t.Fatal("burst corruption")
	}
	if !r.Begin(Header{VisitID: "2"}) || (<-r.queue).(control).begin.VisitID != "2" {
		t.Fatal("failed to open next visit")
	}
}
