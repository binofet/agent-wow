package world

import (
	"testing"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// DMW 16 Dec 09:47-09:53 (c1127): four Ironbark Protectors, each a recorded
// patrol whose loop never came near the anchor, were shot from firing points
// sighted against where each stood when the pull was planned. By the shot it
// had walked on and the realm refused every one (SPELL_FAILED_LINE_OF_SIGHT,
// 47); seven minutes passed with no pull. A recorded patrol shot from firing
// points is a closing ambush: hold at the point, fire as it walks toward the
// body inside the shot's range.
func TestClearAreaShootsAPatrolFromFiringPointsAsItCloses(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	delete(o.Targets, fallbackGUID(fallbackNPC))
	o.Players["3"].X = 12
	c := addPatrol(o, 50, 70)
	walkPatrol(t, p, o, c, 50, patrolLoop()...)
	c.X, c.Y = 50, 10
	c.PositionRevision++
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "pat", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 60, "maxAdvances": 0})
	var child, plan map[string]any
	for i := 0; i < 24 && child == nil; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		if task, _ := d.Output["task"].(map[string]any); task["kind"] == "ranged_pull" {
			child = task
		} else if task["kind"] == "clear_area" {
			plan, _ = task["plan"].(map[string]any)
		}
		a, _ := d.Output["action"].(map[string]any)
		switch {
		case a == nil:
		case a["capability"] == "ground_layers":
			settleSurvey(t, p, d, anchorFloor)
		case a["capability"] == "line_of_sight":
			settleSight(t, p, d, allClear)
		case a["capability"] == "send_party_message" || a["capability"] == "set_raid_mark":
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
	}
	if child == nil || child["targetGuid"] != fallbackGUID(clearPatrolNPC) {
		t.Fatalf("want a ranged pull of the patrol: %+v", plan)
	}
	ambush, _ := child["ambush"].(map[string]any)
	if ambush == nil || ambush["closing"] != true || ambush["triggerYards"] != float64(27) || !planHistoryHas(plan, "patrol_ambush_planned", "") {
		t.Fatalf("want the patrol shot from the firing points as a closing ambush inside shot range: %+v", child)
	}
}
