package world

import (
	"testing"
)

// packDryRun places the target 40 yd out with mates between it and the
// anchor, so every firing point is inside some mate's aggro range.
func packDryRun(t *testing.T, mates int) map[string]any {
	t.Helper()
	p, o := startLeaderPlan(t, map[string]any{"task": "party_pull", "id": "pack", "targetGuid": fallbackGUID(fallbackNPC), "dryRun": true})
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.X, npc.Y, npc.Z = 50, 10, 10
	spots := [][2]float32{{38, 4}, {38, 16}, {38, 10}, {44, 10}}
	for i := 0; i < mates; i++ {
		id := uint64(900 + i)
		addFallbackTarget(o, id, 0, 1000)
		mate := o.Targets[fallbackGUID(id)]
		mate.X, mate.Y, mate.Z = spots[i][0], spots[i][1], 10
		mate.FactionTemplateHostileToSelf, mate.LevelKnown, mate.Level = npc.FactionTemplateHostileToSelf, true, npc.Level
	}
	d := p.decide(observeSparseEncounter(t, p, o))
	if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "ground_layers" {
		settleSurvey(t, p, d, anchorFloor)
		clearSight(t, p, o)
		return planOf(t, p.decide(observeSparseEncounter(t, p, o)).Output)
	}
	return planOf(t, d.Output)
}

// A small pack comes with its target: its members' aggro ranges do not block
// a firing point, so the pull is planned.
func TestLeaderPlanPullsASmallPackTogether(t *testing.T) {
	plan := packDryRun(t, 2)
	history, _ := plan["history"].([]any)
	report, _ := history[len(history)-1].(map[string]any)
	if plan["result"] != "dry_run" || len(report["firingPoints"].([]any)) == 0 {
		t.Fatalf("want a planned pack pull: %+v", plan)
	}
}

// A pack larger than max_pack keeps every member's range: no firing point.
func TestLeaderPlanDoesNotPullALargePack(t *testing.T) {
	plan := packDryRun(t, 4)
	if plan["result"] == "dry_run" {
		t.Fatalf("planned a pull of a five-creature pack: %+v", plan)
	}
}

// A firing point the static collision blocks is dropped; with none left the
// target is skipped as no_sight_firing_point and no signal is pressed.
func TestLeaderPlanDropsFiringPointsWithoutSight(t *testing.T) {
	for _, everyPoint := range []bool{false, true} {
		p, o := startLeaderPlan(t, map[string]any{"task": "party_pull", "id": "sight", "targetGuid": fallbackGUID(fallbackNPC), "dryRun": true})
		npc := o.Targets[fallbackGUID(fallbackNPC)]
		npc.X, npc.Y, npc.Z = 50, 10, 10
		settleSurvey(t, p, p.decide(observeSparseEncounter(t, p, o)), anchorFloor)
		pairs := settleSight(t, p, p.decide(observeSparseEncounter(t, p, o)), func(i int) bool { return everyPoint || i == 0 })
		first := pairs[0].(map[string]any)
		if from, to := first["from"].(map[string]any), first["to"].(map[string]any); from["z"].(float64) != 11.6 || to["z"].(float64) != 11.5 {
			t.Fatalf("want eye and target heights: %+v", first)
		}
		if everyPoint { // the wider search, blocked too
			settleSurvey(t, p, p.decide(observeSparseEncounter(t, p, o)), anchorFloor)
			settleSight(t, p, p.decide(observeSparseEncounter(t, p, o)), func(int) bool { return true })
		}
		out := p.decide(observeSparseEncounter(t, p, o)).Output
		plan := planOf(t, out)
		history, _ := plan["history"].([]any)
		report, _ := history[len(history)-1].(map[string]any)
		if everyPoint {
			if out["action"] != nil || plan["result"] != "no_sight_firing_point" {
				t.Fatalf("want no_sight_firing_point: %+v", plan)
			}
			continue
		}
		// Up to survey_columns points are sight-checked; the nearest five
		// that can see the target are kept.
		points, _ := report["firingPoints"].([]any)
		want := len(pairs) - 1
		if want > 5 {
			want = 5
		}
		blocked := first["from"].(map[string]any)
		for _, raw := range points {
			if q := raw.(map[string]any); q["x"] == blocked["x"] && q["y"] == blocked["y"] {
				t.Fatalf("kept the blocked point: %+v", report)
			}
		}
		if plan["result"] != "dry_run" || len(points) != want || len(pairs) <= 5 {
			t.Fatalf("want the blocked point dropped and five kept from more than five asked (%d asked): %+v", len(pairs), report)
		}
	}
}

// Line of sight is checked on every surveyed floor point before the nearest
// max_firing_points are kept, so a wall in front of the nearest spots does
// not hide clear spots further out.
func TestLeaderPlanFindsSightBeyondTheNearestFiringPoints(t *testing.T) {
	p, o := startLeaderPlan(t, map[string]any{"task": "party_pull", "id": "far", "targetGuid": fallbackGUID(fallbackNPC), "dryRun": true})
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.X, npc.Y, npc.Z = 50, 10, 10
	settleSurvey(t, p, p.decide(observeSparseEncounter(t, p, o)), anchorFloor)
	pairs := settleSight(t, p, p.decide(observeSparseEncounter(t, p, o)), func(i int) bool { return i < 5 })
	if len(pairs) <= 5 {
		t.Fatalf("want more than five points checked for sight, got %d", len(pairs))
	}
	plan := planOf(t, p.decide(observeSparseEncounter(t, p, o)).Output)
	history, _ := plan["history"].([]any)
	report, _ := history[len(history)-1].(map[string]any)
	points, _ := report["firingPoints"].([]any)
	want := len(pairs) - 5
	if want > 5 {
		want = 5
	}
	if plan["result"] != "dry_run" || len(points) != want {
		t.Fatalf("want %d clear points kept from %d checked: %+v", want, len(pairs), report)
	}
}
