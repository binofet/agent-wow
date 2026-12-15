package world

import (
	"context"
	"fmt"
	"testing"
)

// patrolDecideStep runs decide() alone and feeds its memory forward.
func patrolDecideStep(t *testing.T, input map[string]any) (plan, memory map[string]any) {
	t.Helper()
	host := urgencyModule(t, "encounter-patrol.lua", "return module.decide(frame.input)")
	out, err := host.Decide(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	input["memory"] = out.Output["memory"]
	memory, _ = out.Output["memory"].(map[string]any)
	return out.Output["plan"].(map[string]any), memory
}

func decideTracks(memory map[string]any) map[string]any {
	tracks, _ := memory["tracks"].(map[string]any)
	return tracks
}

func decideFloors(memory map[string]any) map[string]any {
	floors, _ := memory["floors"].(map[string]any)
	return floors
}

func TestPatrolDecideUnseenTrackRetainedOnlyWithinWindow(t *testing.T) {
	in := patrolFacts()
	targets := in["observation"].(map[string]any)["targets"].(map[string]any)
	_, memory := patrolDecideStep(t, in)
	if row, ok := decideTracks(memory)["100"].(map[string]any); !ok || row["atMs"] != float64(1000) {
		t.Fatal("first track", memory)
	}
	delete(targets, "100")
	in["nowMs"], in["sequence"] = 31000, "2"
	_, memory = patrolDecideStep(t, in)
	row, ok := decideTracks(memory)["100"].(map[string]any)
	if !ok || row["continuous"] != false || row["revision"] != "1" || decideFloors(memory) != nil {
		t.Fatal("track unseen within the window was not kept whole", memory)
	}
	in["nowMs"], in["sequence"] = 31001, "3"
	_, memory = patrolDecideStep(t, in)
	if row, ok := decideTracks(memory)["100"]; ok {
		t.Fatal("track unseen past the window was kept", row)
	}
	floor, ok := decideFloors(memory)["100"].(map[string]any)
	if !ok || len(floor) != 6 || floor["revision"] != "1" || floor["atMs"] != float64(1000) ||
		floor["entry"] != float64(1) || floor["x"] != float64(-10) {
		t.Fatal("expired track did not keep a compact revision floor", memory)
	}
	// A floor stays a floor while the target remains unseen.
	in["nowMs"], in["sequence"] = 90000, "4"
	_, memory = patrolDecideStep(t, in)
	if _, ok := decideTracks(memory)["100"]; ok || decideFloors(memory)["100"] == nil {
		t.Fatal("floor was not carried forward", memory)
	}
}

func TestPatrolDecideUnseenTracksAndFloorsCapped(t *testing.T) {
	in := patrolFacts()
	targets := in["observation"].(map[string]any)["targets"].(map[string]any)
	base := patrolNPC(in)
	delete(targets, "100")
	for i := 0; i < 70; i++ {
		npc := map[string]any{}
		for k, v := range base {
			npc[k] = v
		}
		npc["trajectory"], npc["x"], npc["y"] = nil, float64(100+i), float64(i)
		npc["positionAgeMs"] = fmt.Sprint(i)
		targets[fmt.Sprint(1000+i)] = npc
	}
	in["nowMs"] = 2000
	if _, memory := patrolDecideStep(t, in); len(decideTracks(memory)) != 70 {
		t.Fatal("seen tracks", len(decideTracks(memory)))
	}
	for k := range targets {
		delete(targets, k)
	}
	in["nowMs"], in["sequence"] = 2100, "2"
	_, memory := patrolDecideStep(t, in)
	tracks, floors := decideTracks(memory), decideFloors(memory)
	// atMs = now - age: the six largest ages are the oldest samples.
	for i := 0; i < 70; i++ {
		id := fmt.Sprint(1000 + i)
		_, tracked := tracks[id]
		floor, floored := floors[id].(map[string]any)
		if tracked != (i < 64) || floored != (i >= 64) {
			t.Fatal("unseen cap did not demote the oldest tracks", i, tracked, floored)
		}
		if floored && (floor["revision"] != "1" || floor["atMs"] != float64(2000-i)) {
			t.Fatal("demoted floor lost its revision or sample time", floor)
		}
	}
	// Authored caps: four whole tracks, three floors, newest kept.
	spec := in["specification"].(map[string]any)
	spec["maxUnseenRows"], spec["maxRevisionFloors"] = 4, 3
	in["nowMs"], in["sequence"] = 2200, "3"
	_, memory = patrolDecideStep(t, in)
	tracks, floors = decideTracks(memory), decideFloors(memory)
	if len(tracks) != 4 || len(floors) != 3 {
		t.Fatal("authored caps", len(tracks), len(floors))
	}
	for i := 0; i < 7; i++ {
		id := fmt.Sprint(1000 + i)
		if _, ok := tracks[id]; ok != (i < 4) {
			t.Fatal("authored track cap kept the wrong row", i)
		}
		if _, ok := floors[id]; ok != (i >= 4) {
			t.Fatal("authored floor cap kept the wrong row", i)
		}
	}
}

func TestPatrolDecideRevisionFloorRejectsStalePoseAfterExpiry(t *testing.T) {
	const guid = "17379391154272862829"
	for _, keepFloor := range []bool{true, false} {
		in := patrolFacts()
		in["specification"].(map[string]any)["freshnessMs"] = 10000
		npc := patrolNPC(in)
		npc["x"], npc["entry"], npc["positionRevision"] = 5, 11459, "14"
		obs := in["observation"].(map[string]any)
		obs["targets"] = map[string]any{guid: npc}
		in["clearances"] = map[string]any{guid: 22}
		in["queue"] = []any{map[string]any{"targetGuid": guid, "encounterScope": "future_pull"}}
		in["nowMs"] = 327529
		patrolDecideStep(t, in)
		obs["targets"] = map[string]any{}
		in["nowMs"], in["sequence"] = 979397, "2"
		_, memory := patrolDecideStep(t, in)
		if _, ok := decideTracks(memory)[guid]; ok || decideFloors(memory)[guid] == nil {
			t.Fatal("expired track not reduced to a floor", memory)
		}
		if !keepFloor {
			// Control: the same pose with no floor is a fresh first sample.
			delete(memory, "floors")
		}
		// The cached revision-14 pose reappears looking fresh and moving.
		obs["targets"] = map[string]any{guid: npc}
		in["nowMs"], in["sequence"] = 979500, "3"
		plan, memory := patrolDecideStep(t, in)
		if !keepFloor {
			if plan["phase"] != "hold" {
				t.Fatal("control: a fresh moving first pose on the lane should hold", plan)
			}
			continue
		}
		if plan["phase"] != "no_observed_patrol_conflict" {
			t.Fatal("stale pose returned as new and vetoed the pull", plan)
		}
		row := decideTracks(memory)[guid].(map[string]any)
		if row["revision"] != "14" || row["atMs"] != float64(327529) || row["continuous"] != false ||
			row["exposed"] != false || row["moving"] != false {
			t.Fatal("floor did not hold the stale pose to its old sample", row)
		}
		if _, ok := decideFloors(memory)[guid]; ok {
			t.Fatal("observed target kept both a track and a floor", memory)
		}
	}
}
