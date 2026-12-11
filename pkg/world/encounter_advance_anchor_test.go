package world

import (
	"context"
	"strings"

	"github.com/agent-wow/agent-wow/pkg/behavior"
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

// A member who cannot reach the advanced anchor: after straggler_ms the plan
// goes back to the anchor everyone reached and blocks that spot.
func TestLeaderPlanRevertsAnAdvanceAMemberCannotReach(t *testing.T) {
	src := strings.Replace(rangedRouteSource(t, ""), "straggler_ms=45000", "straggler_ms=0", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)].X = 110
	o.Players["3"].X = 12
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 2})
	settleSurvey(t, p, p.decide(observeSparseEncounter(t, p, o)), anchorFloor)
	plan := planOf(t, p.decide(observeSparseEncounter(t, p, o)).Output)
	to, _ := plan["advanceTo"].(map[string]any)
	if to == nil {
		t.Fatalf("want an advance: %+v", plan)
	}
	// The tank arrives; the walk ends. Member 3 stays behind.
	o.Players["4"].X, o.Players["4"].PositionRevision = float32(to["x"].(float64)), 12
	waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": "adv-a2"})
	var out map[string]any
	for i := 0; i < 4; i++ {
		out = p.decide(observeSparseEncounter(t, p, o)).Output
		if t2, _ := out["task"].(map[string]any); t2 != nil && t2["phase"] == "returning_for_straggler" {
			break
		}
	}
	plan = planOf(t, out)
	anchor, _ := plan["anchor"].(map[string]any)
	if plan["phase"] != "returning_for_straggler" || anchor["x"].(float64) != 10 {
		t.Fatalf("want the anchor back at the start for the straggler: %+v", plan)
	}
	// A later plan never advances back onto the blocked spot.
	o.Players["4"].X, o.Players["4"].PositionRevision = 10, 13
	waitTaskCommand(t, p, map[string]any{"task": "cancel_plan", "id": "adv"})
	for i := 0; i < 6; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "send_party_message" {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
	}
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv9", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 1})
	settleSurvey(t, p, p.decide(observeSparseEncounter(t, p, o)), anchorFloor)
	plan = planOf(t, p.decide(observeSparseEncounter(t, p, o)).Output)
	if again, _ := plan["advanceTo"].(map[string]any); again != nil && again["x"].(float64)-to["x"].(float64) < 5 && to["x"].(float64)-again["x"].(float64) < 5 {
		t.Fatalf("advanced onto the blocked spot again: %+v", plan)
	}
}
