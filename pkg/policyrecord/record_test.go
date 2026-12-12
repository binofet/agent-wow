package policyrecord

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUnitSlotsAreStableAndReusedOnlyAfterAbsence(t *testing.T) {
	u := NewUnitSlots(4)
	for i, guid := range []uint64{10, 11, 12} {
		if slot, ok := u.Assign(1, guid, 0); !ok || slot != i {
			t.Fatalf("guid %d got slot %d %v", guid, slot, ok)
		}
	}
	if slot, _ := u.Assign(2, 11, 1000); slot != 1 {
		t.Fatal("a seen unit changed slot")
	}
	u.Assign(3, 13, 2000)
	if _, ok := u.Assign(3, 14, 2000); ok {
		t.Fatal("a full table assigned a slot")
	}
	// 10 is the body; 11 was refreshed at 1000, 12 last seen at 0.
	u.Sweep(4, SlotReleaseMs)
	if _, held := u.Lookup(12); held {
		t.Fatal("an absent unit kept its slot")
	}
	if _, held := u.Lookup(11); !held {
		t.Fatal("a recently seen unit lost its slot")
	}
	if _, held := u.Lookup(10); !held {
		t.Fatal("the body lost slot 0")
	}
	if slot, ok := u.Assign(5, 14, SlotReleaseMs); !ok || slot != 2 {
		t.Fatalf("freed slot not reused lowest-first: %d %v", slot, ok)
	}
	log := u.Drain()
	if len(log) != 6 || log[4].Op != "release" || log[4].GUID != "12" || log[5].Slot != 2 || len(u.Drain()) != 0 {
		t.Fatalf("slot log %+v", log)
	}
	s := NewSpellSlots()
	s.AssignSorted(0, []uint32{300, 100, 200})
	if slot := s.Assign(9, 50); slot != 3 {
		t.Fatal("a later spell did not take the next slot")
	}
	if slot, _ := s.Lookup(100); slot != 0 {
		t.Fatal("initial spells are not in ascending ID order")
	}
}

func encounterFixture() map[string]any {
	var raw map[string]any
	err := json.Unmarshal([]byte(`{
 "sessionId":"s","selfGuid":"5","visitId":"3","mapId":429,"spellbookKnown":true,"nearbyCreaturesComplete":true,
 "groundEffectsSupported":true,"groundEffectsOverflow":false,
 "navigation":{"ownerGuid":"3"},
 "party":{"group":{"members":[{"guid":"5","self":true},{"guid":"3"},{"guid":"4"}]},
          "raidTargets":{"complete":true,"marks":[{"icon":8,"targetGuid":"17379391032182243329"}]},
          "messages":[{"senderGuid":"3","sequence":"12","fields":["pull","now"]}]},
 "players":{
  "5":{"guid":"5","present":true,"healthKnown":true,"health":0,"maxHealth":2000,"powerKnown":true,"powerType":0,"power":1500,"maxPower":3000,
       "positionKnown":true,"x":100,"y":200,"z":10,"orientation":1.5,"positionAgeKnown":true,"positionAgeMs":"40",
       "classKnown":true,"classId":8,"levelKnown":true,"level":55,"movementKnown":true,"moving":true,"combatKnown":true,"inCombat":true,
       "aliveKnown":true,"alive":false,"selectedTargetGuid":"17379391032182243329","comboKnown":false,"comboPoints":0},
  "3":{"guid":"3","present":true,"healthKnown":true,"health":900,"maxHealth":1000,"positionKnown":true,"x":103,"y":204,"z":10,
       "selectedTargetGuid":"17379391032182243329","powerKnown":false,"power":0},
  "4":{"guid":"4","present":false,"healthKnown":false,"health":0,"positionKnown":false,"x":0,"y":0,"z":0}},
 "targets":{
  "a":{"guid":"17379391032182243329","entry":11492,"present":true,"healthKnown":true,"health":500,"maxHealth":5000,"aliveKnown":true,"alive":true,
       "positionKnown":true,"x":100,"y":230,"z":10,"attackable":true,"factionTemplateHostileToSelf":true,"movementFlags":0,
       "attackObservation":{"victimKnown":true,"victimGuid":"3","ageMs":"120","targetKnown":true,"targetGuid":"3"},
       "activeCast":{"spellId":22128,"remainingMs":800,"targetGuid":"3"},
       "visibleAuras":{"complete":true,"slots":[{"spellId":118,"casterGuid":"5","remainingMs":9000,"positive":false,"negative":true}]}},
  "b":{"guid":"17379391032182243330","entry":11480,"present":false,"positionKnown":false}},
 "support":{"playerAuras":[{"targetGuid":"5","complete":true,"auras":[{"spellId":1459,"casterGuid":"5","positive":true,"durationKnown":true,"remainingMs":60000,"auraTypes":[29]}]}],
            "controlRecovery":{"fleeingKnown":true,"fleeing":false}},
 "spells":{"133":{"known":true,"ready":true,"available":true,"metadataKnown":true,"castTimeMs":3000,"cost":"400","powerType":0,"minRange":0,"maxRange":35,"cooldownMs":0,"globalCooldownMs":1500,"capability":"offense"},
           "118":{"known":true,"ready":false,"metadataKnown":false},
           "999":{"known":false}},
 "groundEffects":[{"guid":"1","casterGuid":"17379391032182243329","spellId":22940,"radiusYards":8,"x":100,"y":206,"z":10}]}`), &raw)
	if err != nil {
		panic(err)
	}
	return raw
}

func encode(t *testing.T, v any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err = json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// Every canonical field comes from the documented path of the encounter
// observation, and a value the body could not see is absent, never zero.
func TestEncounterObservationMapsToCanonicalSchema(t *testing.T) {
	e := NewEncounter(0)
	observation, slots := e.Observe(7, 1750, encounterFixture())
	o := encode(t, observation)
	self := o["self"].(map[string]any)
	// Observed zeros stay: dead with 0 health. Unknown combo points vanish.
	if self["hp"] != float64(0) || self["alive"] != false || self["power"] != float64(1500) || self["target"] != float64(3) ||
		self["combo_points"] != nil || self["casting"] != nil || self["gcd_remaining_ms"] != nil || self["fleeing"] != false ||
		len(self["auras"].([]any)) != 1 || self["moving"] != true {
		t.Fatalf("self %v", self)
	}
	units := o["units"].([]any)
	if len(units) != 3 {
		t.Fatalf("units %v", units)
	}
	owner, absent, creature := units[0].(map[string]any), units[1].(map[string]any), units[2].(map[string]any)
	if owner["slot"] != float64(1) || owner["is_owner"] != true || owner["kind"] != "party" || owner["dist"] != float64(5) ||
		owner["power"] != nil || owner["target"] != float64(3) {
		t.Fatalf("owner %v", owner)
	}
	// A party member the body cannot see keeps its slot with nothing known.
	if absent["slot"] != float64(2) || absent["hp"] != nil || absent["pos"] != nil || absent["rel"] != nil {
		t.Fatalf("absent party member %v", absent)
	}
	cast := creature["casting"].(map[string]any)
	aura := creature["auras"].([]any)[0].(map[string]any)
	if creature["slot"] != float64(3) || creature["entry"] != float64(11492) || creature["dist"] != float64(30) || creature["attacking"] != float64(1) ||
		creature["mark"] != float64(8) || creature["hostile"] != true || cast["spell"] != float64(22128) || cast["target"] != float64(1) ||
		aura["caster"] != float64(0) || aura["positive"] != false || creature["moving"] != false {
		t.Fatalf("creature %v", creature)
	}
	spells := o["spells"].([]any)
	fireball := spells[1].(map[string]any)
	if len(spells) != 2 || spells[0].(map[string]any)["id"] != float64(118) || spells[0].(map[string]any)["cast_ms"] != nil ||
		fireball["slot"] != float64(1) || fireball["range_max"] != float64(35) || fireball["cooldown_remaining_ms"] != nil {
		t.Fatalf("spells %v", spells)
	}
	zone := o["zones"].([]any)[0].(map[string]any)
	known := o["known"].(map[string]any)
	party := o["orders"].(map[string]any)["party"].(map[string]any)
	if zone["radius"] != float64(8) || zone["caster"] != float64(3) || known["units_complete"] != true || known["spellbook"] != "full" ||
		known["zones"] != true || known["marks_complete"] != true || known["viewpoint"] != "self" || party["from"] != float64(1) {
		t.Fatalf("zone %v known %v orders %v", zone, known, party)
	}
	if len(slots) != 6 || slots[0].Slot != 0 || slots[0].GUID != "5" || slots[1].GUID != "3" || slots[4].Table != "spell" || slots[4].ID != 118 {
		t.Fatalf("slot records %+v", slots)
	}
}

func TestLuaActionsMapToButtonTargetAndMove(t *testing.T) {
	e := NewEncounter(0)
	observation, _ := e.Observe(1, 0, encounterFixture())
	action := func(text string) map[string]any {
		var raw map[string]any
		if err := json.Unmarshal([]byte(text), &raw); err != nil {
			t.Fatal(err)
		}
		canonical, _ := e.Action(1, raw, observation.Self.Pos)
		return encode(t, canonical)
	}
	get := func(m map[string]any, path ...string) any {
		var v any = m
		for _, key := range path {
			v, _ = v.(map[string]any)[key]
		}
		return v
	}
	for _, c := range []struct {
		lua  string
		path []string
		want any
	}{
		{`{"capability":"offense","spellId":133,"targetGuid":"17379391032182243329"}`, []string{"button", "kind"}, "spell"},
		{`{"capability":"offense","spellId":133,"targetGuid":"17379391032182243329"}`, []string{"button", "slot"}, float64(1)},
		{`{"capability":"offense","spellId":133,"targetGuid":"17379391032182243329"}`, []string{"target", "slot"}, float64(3)},
		{`{"capability":"heal","spellId":2061,"targetGuid":"5"}`, []string{"target", "kind"}, "self"},
		{`{"capability":"heal","spellId":2061,"targetGuid":"5"}`, []string{"button", "slot"}, float64(2)}, // first use takes the next spell slot
		{`{"capability":"cast_self","spellId":1459}`, []string{"target", "kind"}, "self"},
		{`{"capability":"cast_spell","spellId":10,"targets":{"mask":64,"destination":{"x":100,"y":210,"z":10}}}`, []string{"target", "kind"}, "ground"},
		{`{"capability":"melee_start","targetGuid":"17379391032182243329"}`, []string{"button", "kind"}, "attack"},
		{`{"capability":"melee_stop"}`, []string{"button", "kind"}, "stop_attack"},
		{`{"capability":"cancel_spell","spellId":133}`, []string{"button", "kind"}, "cancel"},
		{`{"capability":"select_target","targetGuid":"3"}`, []string{"target", "slot"}, float64(1)},
		{`{"capability":"select_target","targetGuid":"3"}`, []string{"button", "kind"}, "none"},
		{`{"capability":"approach_target","targetGuid":"17379391032182243329","rangeYards":28,"requireLos":true}`, []string{"move", "intent", "kind"}, "to_unit"},
		{`{"capability":"approach_target","targetGuid":"17379391032182243329","rangeYards":28,"requireLos":true}`, []string{"move", "intent", "range"}, float64(28)},
		{`{"capability":"approach_target","stop":true}`, []string{"move", "intent", "kind"}, "hold"},
		{`{"capability":"stop_movement"}`, []string{"move", "intent", "kind"}, "hold"},
		{`{"capability":"move_body","bearingRadians":0.5,"durationMs":400,"landing":"backpedal"}`, []string{"move", "intent", "back"}, true},
		{`{"capability":"loot_open"}`, []string{"button", "aux"}, "loot_open"},
		{`{"capability":"loot_open"}`, []string{"move", "intent", "kind"}, "keep"},
	} {
		if got := get(action(c.lua), c.path...); got != c.want {
			t.Errorf("%s: %v = %v, want %v", c.lua, c.path, got, c.want)
		}
	}
	ground := action(`{"capability":"cast_spell","spellId":10,"targets":{"destination":{"x":100,"y":210,"z":10}}}`)
	if rel := get(ground, "target", "rel").([]any); rel[1] != float64(10) {
		t.Fatalf("ground point is not relative to the body: %v", rel)
	}
	none, _ := e.Action(1, nil, nil)
	if none.Button.Kind != "none" || none.Target.Kind != "keep" || none.Move.Intent.Kind != "keep" {
		t.Fatalf("no action %+v", none)
	}
}

func TestOutcomeStatusAndReason(t *testing.T) {
	for raw, want := range map[string]string{"transport_accepted": "sent", "settled_unverified": "sent", "confirmed": "accepted",
		"failed": "failed", "unknown": "unknown", "not_dispatched": "not_sent", "reserved": ""} {
		if got := CanonicalStatus(raw); got != want {
			t.Errorf("%s -> %s, want %s", raw, got, want)
		}
	}
	reason := OutcomeReason(map[string]any{"server_failure_known": true, "server_failure": float64(40), "phase": "server_rejected_no_replay", "spell_id": 5})
	if reason["server_failure"] != float64(40) || reason["phase"] != "server_rejected_no_replay" || len(reason) != 2 {
		t.Fatalf("reason %v", reason)
	}
	if OutcomeReason(map[string]any{"server_failure": float64(40)}) != nil {
		t.Fatal("an unknown server failure was reported")
	}
}

func header(episode string) Header {
	return Header{Episode: episode, BodyGUID: "5", Game: GameWotLK, TickMs: 250, Source: "lua:test", Producer: "test"}
}

func row(tick uint64) *Row {
	return &Row{T: "row", Tick: tick, TMs: int64(tick) * 250, Source: "lua:test",
		Obs: &Observation{Tick: tick, Units: []Unit{}, Spells: []Spell{}, Zones: []Zone{}, Known: Known{Spellbook: "none", Viewpoint: "self"}},
		Act: Action{Button: Button{Kind: "none"}, Target: Target{Kind: "keep"}}}
}

// Segments roll at the size limit, each one stands alone (header, restated
// slots, a complete first observation), and deltas read back complete.
func TestSegmentsRollAndReadBackWithDeltasExpanded(t *testing.T) {
	root := t.TempDir()
	r, err := Open(Options{Root: root, Raw: true, Block: true, SegmentBytes: 6 << 10}, "5")
	if err != nil {
		t.Fatal(err)
	}
	r.Begin(header("ep"))
	r.Write(SlotRecord{T: "slot", Table: "unit", Op: "assign", Slot: 0, GUID: "5"})
	r.Write(SlotRecord{T: "slot", Table: "unit", Op: "assign", Slot: 1, GUID: "9"})
	r.Write(SlotRecord{T: "slot", Tick: 3, Table: "unit", Op: "release", Slot: 1, GUID: "9"})
	r.Write(SlotRecord{T: "slot", Table: "spell", Op: "assign", Slot: 0, ID: 133})
	static := strings.Repeat("x", 300)
	for tick := uint64(1); tick <= 400; tick++ {
		// Incompressible changing part, so segments really fill.
		noise := fmt.Sprintf("%x", tick*2654435761*tick)
		body := fmt.Sprintf(`{"kind":"encounter_observation","sequence":"%d","clock":{"monotonicMs":%d},"value":{"visitId":"3","spells":{"133":"%s"},"tick":%d,"noise":"%s"}}`,
			tick, tick*250, static, tick, strings.Repeat(noise, 6))
		r.Write(RawEvent{Kind: "encounter_observation", Seq: tick, Body: []byte(body)})
		r.Write(row(tick))
	}
	r.Close("test")
	dir := filepath.Join(root, "5", "ep")
	segments, _ := filepath.Glob(filepath.Join(dir, "seg-*.ndjson.gz"))
	if len(segments) < 3 {
		t.Fatalf("expected several segments, got %d", len(segments))
	}
	rows, events, lastSegment := 0, 0, -1
	var firstOfSegment []string
	if _, err := ReadEpisode(dir, func(segment int, record map[string]any) error {
		if segment != lastSegment {
			lastSegment = segment
			firstOfSegment = append(firstOfSegment, fmt.Sprint(record["t"], record["segment"]))
		}
		switch record["t"] {
		case "row":
			rows++
		case "event":
			events++
			value := record["value"].(map[string]any)
			if value["spells"].(map[string]any)["133"] != static || value["visitId"] != "3" || record["delta_unresolved"] != nil {
				t.Fatalf("event %v not expanded: %v", record["seq"], value)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if rows != 400 || events != 400 || firstOfSegment[1] != "header1" {
		t.Fatalf("rows %d events %d segment starts %v", rows, events, firstOfSegment)
	}
	// A later segment alone still validates: its slots are restated.
	alone := t.TempDir()
	data, _ := os.ReadFile(segments[1])
	os.MkdirAll(filepath.Join(alone, "ep"), 0o700)
	os.WriteFile(filepath.Join(alone, "ep", "seg-000000.ndjson.gz"), data, 0o600)
	var slots []string
	ReadEpisode(filepath.Join(alone, "ep"), func(_ int, record map[string]any) error {
		if record["t"] == "slot" {
			slots = append(slots, fmt.Sprint(record["table"], record["slot"], record["op"]))
		}
		return nil
	})
	if strings.Join(slots, ",") != "unit0assign,spell0assign" {
		t.Fatalf("restated slots %v", slots)
	}
	report, err := Validate(root)
	if err != nil || len(report.Problems) != 0 || report.Rows != 400 || report.Ends["test"] != 1 {
		t.Fatalf("report %+v err %v", report, err)
	}
}

func TestByteBudgetStopsRecordingWithoutDeletingData(t *testing.T) {
	root := t.TempDir()
	r, err := Open(Options{Root: root, Block: true, MaxBytes: 4 << 10, SegmentBytes: 1 << 10}, "5")
	if err != nil {
		t.Fatal(err)
	}
	r.Begin(header("ep"))
	written := 0
	for tick := uint64(1); tick <= 5000 && !r.Stopped(); tick++ {
		record := row(tick)
		record.State = json.RawMessage(fmt.Sprintf(`"%x%x"`, tick*2654435761, tick*40503))
		if r.Write(record) {
			written++
		}
	}
	r.Close("test")
	if !r.Stopped() || written == 5000 {
		t.Fatal("the budget did not stop recording")
	}
	used, _ := dirBytes(filepath.Join(root, "5"))
	// The open episode may overrun by a quarter, never more.
	if used > 4<<10+1<<10+2<<10 {
		t.Fatalf("budget 4 KiB, used %d", used)
	}
	report, err := Validate(root)
	if err != nil || report.Ends["budget"] != 1 || report.Rows == 0 || len(report.Problems) != 0 {
		t.Fatalf("report %+v err %v", report, err)
	}
	// A new recorder on the same body directory honours what is already used.
	again, err := Open(Options{Root: root, Block: true, MaxBytes: 4 << 10}, "5")
	if err != nil {
		t.Fatal(err)
	}
	again.Begin(header("ep2"))
	again.Write(row(1))
	again.Close("test")
	if !again.Stopped() {
		t.Fatal("a second recorder ignored the used budget")
	}
	if _, err := os.Stat(filepath.Join(root, "5", "ep2", "seg-000000.ndjson.gz")); err == nil {
		t.Fatal("a segment was created beyond the budget")
	}
}

// A live producer never waits for the disk: a full queue drops the record and
// the loss is written as a gap.
func TestFullQueueDropsAndRecordsAGap(t *testing.T) {
	root := t.TempDir()
	r, err := Open(Options{Root: root, Queue: 1}, "5")
	if err != nil {
		t.Fatal(err)
	}
	r.Begin(header("ep"))
	dropped := 0
	for tick := uint64(1); tick <= 20000; tick++ {
		if !r.Write(row(tick)) {
			dropped++
		}
	}
	r.Close("test")
	report, err := Validate(root)
	if err != nil {
		t.Fatal(err)
	}
	if dropped == 0 {
		t.Skip("the writer kept up; nothing was dropped")
	}
	if report.Gaps == 0 || report.Dropped == 0 || report.Rows+report.Dropped < 19000 || len(report.Problems) != 0 {
		t.Fatalf("dropped %d report rows %d gaps %d dropped %d problems %v", dropped, report.Rows, report.Gaps, report.Dropped, report.Problems)
	}
}

func TestValidateReportsMisalignment(t *testing.T) {
	root := t.TempDir()
	r, _ := Open(Options{Root: root, Block: true}, "5")
	r.Begin(header("ep"))
	bad := row(1)
	bad.Obs.Units = []Unit{{Slot: 4}}
	bad.Act.Button = Button{Kind: "spell", Slot: ptr(9), ID: 133}
	r.Write(bad)
	r.Write(Outcome{T: "outcome", Tick: 2, ActionID: "77", Status: "accepted"})
	r.Write(row(1))
	r.Close("test")
	report, err := Validate(root)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Join(report.Problems, "\n")
	for _, want := range []string{"unassigned unit slot 4", "unassigned spell slot 9", "action 77 has no row", "tick 1 does not follow 1"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing problem %q in:\n%s", want, text)
		}
	}
}

// With DropOldest the oldest whole episodes make room and recording goes on;
// the episode being written is never touched.
func TestDropOldestDeletesWholeEpisodesOnly(t *testing.T) {
	root := t.TempDir()
	r, err := Open(Options{Root: root, Block: true, MaxBytes: 24 << 10, SegmentBytes: 2 << 10, DropOldest: true}, "5")
	if err != nil {
		t.Fatal(err)
	}
	for episode := 0; episode < 8; episode++ {
		r.Begin(header(fmt.Sprintf("ep%d", episode)))
		for tick := uint64(1); tick <= 150; tick++ {
			record := row(tick)
			record.State = json.RawMessage(fmt.Sprintf(`"%x%x%d"`, tick*2654435761, tick*40503, episode))
			r.Write(record)
		}
		r.Write(Signal{T: "signal", Tick: 150, Kind: "death"})
	}
	r.Close("test")
	entries, _ := os.ReadDir(filepath.Join(root, "5"))
	used, _ := dirBytes(filepath.Join(root, "5"))
	if len(entries) >= 8 || len(entries) == 0 || used > 30<<10 {
		t.Fatalf("episodes kept %d, bytes %d", len(entries), used)
	}
	if _, err := os.Stat(filepath.Join(root, "5", "ep7", "seg-000000.ndjson.gz")); err != nil {
		t.Fatal("the newest episode is missing")
	}
	if _, err := os.Stat(filepath.Join(root, "5", "ep0")); err == nil {
		t.Fatal("the oldest episode was kept")
	}
	// Every kept episode is whole and carries its result summary.
	report, err := Validate(root)
	if err != nil || len(report.Problems) != 0 || report.Truncated != 0 || report.Rows != uint64(150*len(entries)) || report.Signals["death"] != uint64(len(entries)) {
		t.Fatalf("report %+v err %v", report, err)
	}
}
