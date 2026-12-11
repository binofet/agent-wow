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
