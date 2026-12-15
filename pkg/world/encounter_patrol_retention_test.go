package world

import (
	"fmt"
	"testing"
)

func motionEntities(t *testing.T, out map[string]any) map[string]any {
	t.Helper()
	return out["memory"].(map[string]any)["entities"].(map[string]any)
}

func TestPatrolUnseenEntityRetainedOnlyWithinWindow(t *testing.T) {
	in := patrolFacts()
	targets := in["observation"].(map[string]any)["targets"].(map[string]any)
	npc := patrolNPC(in)
	npc["trajectory"] = nil
	if row := motionEntities(t, motionStep(t, in))["100"].(map[string]any); row["atMs"] != float64(1000) {
		t.Fatal("first pose", row)
	}
	delete(targets, "100")
	in["nowMs"], in["sequence"] = 20000, "2"
	row, ok := motionEntities(t, motionStep(t, in))["100"].(map[string]any)
	if !ok || row["reason"] != "entity_observation_gap" || row["unseenSinceMs"] != float64(20000) ||
		row["continuous"] != false || row["fresh"] != false {
		t.Fatal("recent unseen entity was not kept as a gap row", row)
	}
	in["nowMs"], in["sequence"] = 31000, "3"
	if _, ok := motionEntities(t, motionStep(t, in))["100"]; !ok {
		t.Fatal("entity dropped before the retention window from its last sample")
	}
	in["nowMs"], in["sequence"] = 31001, "4"
	if row, ok := motionEntities(t, motionStep(t, in))["100"]; ok {
		t.Fatal("entity unseen past the retention window was kept", row)
	}
}

func TestPatrolUnseenRowWithoutSampleTimeCountsFromFirstUnseen(t *testing.T) {
	in := patrolFacts()
	targets := in["observation"].(map[string]any)["targets"].(map[string]any)
	npc := patrolNPC(in)
	npc["trajectory"], npc["positionKnown"] = nil, false
	row := motionEntities(t, motionStep(t, in))["100"].(map[string]any)
	if row["reason"] != "pose_unavailable_or_stale" || row["atMs"] != nil {
		t.Fatal("expected an untimestamped seen gap row", row)
	}
	delete(targets, "100")
	in["nowMs"], in["sequence"] = 2000, "2"
	if row := motionEntities(t, motionStep(t, in))["100"].(map[string]any); row["unseenSinceMs"] != float64(2000) {
		t.Fatal("first unseen time not recorded", row)
	}
	in["nowMs"], in["sequence"] = 32000, "3"
	if row := motionEntities(t, motionStep(t, in))["100"].(map[string]any); row["unseenSinceMs"] != float64(2000) {
		t.Fatal("first unseen time moved or row dropped early", row)
	}
	in["nowMs"], in["sequence"] = 32001, "4"
	if row, ok := motionEntities(t, motionStep(t, in))["100"]; ok {
		t.Fatal("untimestamped unseen row outlived the window", row)
	}
}

func TestPatrolUnseenRowsCappedOldestFirst(t *testing.T) {
	in := patrolFacts()
	in["specification"].(map[string]any)["freshnessMs"] = 2500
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
	if n := len(motionEntities(t, motionStep(t, in))); n != 72 {
		t.Fatal("seen entities", n)
	}
	for k := range targets {
		delete(targets, k)
	}
	in["nowMs"], in["sequence"] = 2100, "2"
	entities := motionEntities(t, motionStep(t, in))
	unseen := 0
	for id, row := range entities {
		if row.(map[string]any)["reason"] == "entity_observation_gap" && id != "3" && id != "4" {
			unseen++
		}
	}
	if unseen != 64 {
		t.Fatal("unseen cap not applied", unseen)
	}
	// atMs = now - age: the six largest ages are the oldest samples.
	for i := 64; i < 70; i++ {
		if _, ok := entities[fmt.Sprint(1000+i)]; ok {
			t.Fatal("cap kept an older row", 1000+i)
		}
	}
	for i := 0; i < 64; i++ {
		if _, ok := entities[fmt.Sprint(1000+i)]; !ok {
			t.Fatal("cap dropped a newer row", 1000+i)
		}
	}
	// A smaller authored cap is honoured too.
	in["specification"].(map[string]any)["maxUnseenRows"] = 4
	in["nowMs"], in["sequence"] = 2200, "3"
	entities = motionEntities(t, motionStep(t, in))
	for i := 0; i < 70; i++ {
		_, ok := entities[fmt.Sprint(1000+i)]
		if ok != (i < 4) {
			t.Fatal("authored cap", i, ok)
		}
	}
}

func TestPatrolReturningEntityTrackedAsNewAfterDrop(t *testing.T) {
	in := patrolFacts()
	obs := in["observation"].(map[string]any)
	targets := obs["targets"].(map[string]any)
	npc := patrolNPC(in)
	npc["trajectory"], npc["x"] = nil, 20
	motionStep(t, in)
	in["nowMs"], in["sequence"] = 2000, "2"
	npc["x"], npc["positionRevision"] = 15, "2"
	out := motionStep(t, in)
	if row := motionEntities(t, out)["100"].(map[string]any); row["velocity"] == nil {
		t.Fatal("expected measured motion before leaving view", row)
	}
	delete(targets, "100")
	in["nowMs"], in["sequence"] = 40000, "3"
	if _, ok := motionEntities(t, motionStep(t, in))["100"]; ok {
		t.Fatal("expired patrol not dropped")
	}
	targets["100"] = npc
	in["nowMs"], in["sequence"] = 40100, "4"
	npc["x"], npc["positionRevision"] = 12, "3"
	out = motionStep(t, in)
	row := motionEntities(t, out)["100"].(map[string]any)
	if row["reason"] != "first_pose" || row["velocity"] != nil || row["previousRevision"] != nil ||
		row["unseenSinceMs"] != nil || row["atMs"] != float64(40100) {
		t.Fatal("returning patrol inherited old continuity", row)
	}
	e := out["monitor"].(map[string]any)["entities"].(map[string]any)["100"].(map[string]any)
	if e["direction"] != "unknown" || e["timeToDangerMs"] != nil {
		t.Fatal("returning patrol invented a continuous track", e)
	}
	// The next fresh sample measures motion from the new reference only.
	in["nowMs"], in["sequence"] = 40600, "5"
	npc["x"], npc["positionRevision"] = 10, "4"
	row = motionEntities(t, motionStep(t, in))["100"].(map[string]any)
	if row["previousRevision"] != "3" || row["velocitySource"] != "finite_difference" {
		t.Fatal("re-tracked patrol did not resume from its new reference", row)
	}
}
