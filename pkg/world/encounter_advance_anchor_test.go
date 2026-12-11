package world

import (
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
)

func advancePlan(t *testing.T, npcX float32, extra map[string]any) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse, map[string]any) {
	t.Helper()
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)].X = npcX
	o.Players["3"].X = 12
	p.decide(observeSparseEncounter(t, p, o))
	v := map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 1}
	for k, x := range extra {
		v[k] = x
	}
	waitTaskCommand(t, p, v)
	d := p.decide(observeSparseEncounter(t, p, o))
	a, _ := d.Output["action"].(map[string]any)
	return p, o, a
}

// Nothing in the area: survey a lane toward the nearest hostile that stays
// outside its aggro range plus the clearance, farthest candidate first.
func TestLeaderPlanAdvancesTheAnchorAlongAClearLane(t *testing.T) {
	p, o, a := advancePlan(t, 110, nil)
	if a == nil || a["capability"] != "ground_layers" {
		t.Fatalf("want an advance survey: %+v", a)
	}
	pts := a["points"].([]any)
	first, last := pts[0].(map[string]any), pts[len(pts)-1].(map[string]any)
	if first["x"].(float64) != 50 || last["x"].(float64) < 14.99 || last["x"].(float64) > 15.01 {
		t.Fatalf("want candidates from 40 yd out down to 5 yd: %+v", pts)
	}
	for _, q := range pts {
		if x := q.(map[string]any)["x"].(float64); 110-x < 31 {
			t.Fatalf("candidate inside the target's aggro plus clearance: %+v", q)
		}
	}
	_, _ = p, o
}

func TestLeaderPlanWalksToTheSurveyedAdvance(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)].X = 110
	o.Players["3"].X = 12
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 1})
	// Floor only nearer than 30 yd from the anchor: the 40 yd candidate is skipped.
	settleSurvey(t, p, p.decide(observeSparseEncounter(t, p, o)), func(x, _ float64) []any {
		if x > 40 {
			return []any{}
		}
		return []any{float64(10.5)}
	})
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	plan := planOf(t, out)
	to, _ := plan["advanceTo"].(map[string]any)
	if plan["phase"] != "advancing_anchor" || to == nil || to["x"].(float64) > 40 || to["x"].(float64) < 35 || to["z"].(float64) != 10.5 {
		t.Fatalf("want a walk to the farthest surveyed floor: %+v", plan)
	}
}

// No lane clears the target's aggro range: skip it, and end when nothing is left.
func TestLeaderPlanEndsWhenNoLaneIsClear(t *testing.T) {
	p, o, a := advancePlan(t, 45, nil)
	if a != nil {
		t.Fatalf("want no survey without a clear lane: %+v", a)
	}
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if plan := planOf(t, out); plan["result"] != "nothing_left_to_advance_toward" {
		t.Fatalf("want nothing_left_to_advance_toward: %+v", plan)
	}
}

// Without maxAdvances the plan still ends where it is.
func TestLeaderPlanDoesNotAdvanceUnlessAsked(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)].X = 110
	o.Players["3"].X = 12
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20})
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if plan := planOf(t, out); out["action"] != nil || plan["result"] != "no_observed_target_in_area" {
		t.Fatalf("advanced without maxAdvances: %+v", out)
	}
}
