package world

import (
	"context"
	"testing"
)

func stalePatrolStep(t *testing.T, input map[string]any) map[string]any {
	t.Helper()
	host := urgencyModule(t, "encounter-patrol.lua", `local v={};for k,x in pairs(frame.input)do v[k]=x end
 v.memory=frame.input.motionMemory;local m=module.observe(v);v.memory=m;local mon=module.monitor(v)
 v.memory=frame.input.memory;local guidance=module.decide(v)
 return {memory=guidance.memory,motionMemory=m,plan=guidance.plan,monitor=mon}`)
	out, err := host.Decide(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	input["memory"], input["motionMemory"] = out.Output["memory"], out.Output["motionMemory"]
	return out.Output
}

func TestPatrolLiveTraceStaleMoverDoesNotVetoNewPull(t *testing.T) {
	// Retained patrol554-live-monitor-timeline.ndjson line7: entry11459,
	// GUID...62829, revision14, sample327529 at clock979397: age651868ms.
	// Raw flags/coordinates are not retained there. The moving hint, party and
	// lane geometry below are synthetic; even an ON-lane stale point cannot
	// establish current spatial relevance or a continuously approaching patrol.
	const guid = "17379391154272862829"
	for _, mode := range []string{"on-lane", "far", "missing", "unknown-faction", "unknown-life"} {
		x := 5
		if mode == "far" {
			x = 500
		}
		input := patrolFacts()
		spec := input["specification"].(map[string]any)
		spec["freshnessMs"] = 10000
		npc := patrolNPC(input)
		npc["x"], npc["entry"], npc["positionRevision"] = x, 11459, "14"
		input["observation"].(map[string]any)["targets"] = map[string]any{guid: npc}
		input["clearances"] = map[string]any{guid: 22}
		input["queue"] = []any{map[string]any{"targetGuid": guid, "encounterScope": "future_pull"}}
		input["nowMs"] = 327529
		stalePatrolStep(t, input)
		input["nowMs"], npc["positionAgeMs"] = 979397, "651868"
		switch mode {
		case "missing":
			input["observation"].(map[string]any)["targets"] = map[string]any{}
		case "unknown-faction":
			delete(npc, "factionTemplateHostileToSelf")
		case "unknown-life":
			delete(npc, "aliveKnown")
		}
		out := stalePatrolStep(t, input)
		mon := out["monitor"].(map[string]any)
		e, present := mon["entities"].(map[string]any)[guid].(map[string]any)
		if mode == "missing" {
			// Unseen far beyond the motion retention window: the gap row is
			// pruned, while the decide track below keeps its revision floor.
			_, kept := out["motionMemory"].(map[string]any)["entities"].(map[string]any)[guid]
			if present || kept {
				t.Fatal("long-unseen entity kept in motion memory", out)
			}
			e = map[string]any{}
		} else if !present || e["direction"] != "unknown" || e["referenceUsable"] != false || e["velocity"] != nil ||
			e["poseAgeMs"] != float64(651868) || e["positionRevision"] != "14" {
			t.Fatal("stale pose lost its honest identity/age", mode, out)
		}
		if mon["holdNewPull"] != false || e["predictionUnknown"] == true || out["plan"].(map[string]any)["phase"] != "no_observed_patrol_conflict" {
			t.Fatal("cached stale moving hint vetoed current pull", mode, out)
		}
		memory := out["memory"].(map[string]any)
		row, tracked := memory["tracks"].(map[string]any)[guid].(map[string]any)
		if mode == "missing" {
			// Unseen past the retention window: the full track is retired
			// and only its compact revision floor is kept.
			floors, _ := memory["floors"].(map[string]any)
			row, _ = floors[guid].(map[string]any)
			if tracked || row == nil || len(row) != 6 {
				t.Fatal("long-unseen track not reduced to its revision floor", memory)
			}
			row["continuous"] = false
		} else if !tracked {
			t.Fatal("observed stale target lost its track", mode, memory)
		}
		if row["revision"] != "14" || row["atMs"] != float64(327529) || row["continuous"] != false {
			t.Fatal("retired risk erased the revision floor or repaired its gap", row)
		}
	}
}

func TestPatrolFreshUnknownMoverIsRelevantOnlyNearWorkingArea(t *testing.T) {
	for _, near := range []bool{true, false} {
		input := patrolFacts()
		input["nowMs"] = 971388
		input["specification"].(map[string]any)["freshnessMs"] = 10000
		npc := patrolNPC(input)
		// Actual trace line3 entry/revision/source age, synthetic near/far X.
		npc["entry"], npc["positionRevision"], npc["positionAgeMs"] = 11458, "150", "513"
		npc["x"] = 500
		if near {
			npc["x"] = 5
		}
		out := stalePatrolStep(t, input)
		mon := out["monitor"].(map[string]any)
		e := mon["entities"].(map[string]any)["100"].(map[string]any)
		want := "no_observed_patrol_conflict"
		if near {
			want = "hold"
		}
		if mon["holdNewPull"] != near || out["plan"].(map[string]any)["phase"] != want ||
			e["direction"] != "unknown" || e["velocity"] != nil || e["referenceUsable"] != true {
			t.Fatal("fresh baseline relevance or uncertainty changed", near, out)
		}
	}
}

func TestPatrolStaleMoverAcrossRetreatPathIsNotCurrentGeometry(t *testing.T) {
	for _, stale := range []bool{true, false} {
		input := patrolFacts()
		obs := input["observation"].(map[string]any)
		obs["selfGuid"] = "3"
		spec := input["specification"].(map[string]any)
		spec["lookaheadMs"] = 2500
		spec["freshnessMs"] = 10000
		spec["tankAnchors"] = []any{map[string]any{"x": -8, "y": 0, "z": 0}}
		spec["clearedAreas"] = []any{map[string]any{"center": map[string]any{"x": -4, "y": 0, "z": 0}, "radiusYards": 12}}
		npc := patrolNPC(input)
		npc["x"], npc["trajectory"] = 20, nil
		motionStep(t, input)
		old := map[string]any{}
		for k, v := range npc {
			old[k] = v
		}
		old["entry"], old["x"], old["positionRevision"] = 11459, -4, "14"
		old["trajectory"] = map[string]any{"known": true}
		old["positionAgeMs"] = "0"
		if stale {
			old["positionAgeMs"] = "651868"
		}
		obs["targets"].(map[string]any)["200"] = old
		input["clearances"].(map[string]any)["200"] = 3
		input["nowMs"], input["sequence"] = 2000, "2"
		npc["x"], npc["positionRevision"] = 15, "2"
		out := motionStep(t, input)
		want := "hold"
		if stale {
			want = "reposition"
		}
		if out["spatial"].(map[string]any)["phase"] != want {
			t.Fatal("stale geometry blocked retreat or fresh unknown was ignored", stale, out)
		}
		if out["monitor"].(map[string]any)["entities"].(map[string]any)["200"].(map[string]any)["direction"] != "unknown" {
			t.Fatal("invented a heading for an unmeasured mover", out)
		}
	}
}
