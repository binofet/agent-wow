package world

import (
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

func regainFloorPolicy(t *testing.T) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	p, o := newFallbackPolicyTest(t, ""), leaderPlanObservation()
	o.Players["4"].GroundRunSpeed = proto.Float32(7)
	p.decide(observeSparseEncounter(t, p, o))
	return p, o
}

func taskStatus(t *testing.T, out map[string]any) map[string]any {
	t.Helper()
	task, _ := out["task"].(map[string]any)
	return task
}

// Off the navmesh with floor a yard east: survey, one bounded step onto that
// floor, observe the step, survey again, and finish on_floor.
func TestRegainFloorStepsOntoTheNearestFloorAndConfirmsIt(t *testing.T) {
	p, o := regainFloorPolicy(t)
	waitTaskCommand(t, p, map[string]any{"task": "regain_floor", "id": "floor1"})
	self := o.Players["4"]
	gap := func(x, y float64) []any {
		if x > float64(self.X)+.5 && x < float64(self.X)+1.5 && y > float64(self.Y)-.1 && y < float64(self.Y)+.1 {
			return []any{float64(self.Z)}
		}
		return []any{}
	}
	settleSurvey(t, p, p.decide(observeSparseEncounter(t, p, o)), gap)
	d := p.decide(observeSparseEncounter(t, p, o))
	a, _ := d.Output["action"].(map[string]any)
	if a == nil || a["capability"] != "move_body" || a["durationMs"].(float64) > 200 {
		t.Fatalf("want one bounded step onto the floor: %+v", d.Output)
	}
	settleRangedBody(t, p, d, behavior.ActionSettledUnverified)
	self.X += 1
	self.PositionRevision = 12
	onFloor := func(float64, float64) []any { return []any{float64(self.Z)} }
	for tick := 0; tick < 4; tick++ {
		d = p.decide(observeSparseEncounter(t, p, o))
		if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "ground_layers" {
			settleSurvey(t, p, d, onFloor)
			break
		}
	}
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if last := lastTask(t, out); last["reason"] != "on_floor" || last["steps"] != float64(1) {
		t.Fatalf("want on_floor after one step: %+v", out)
	}
}

// Already on floor: no step at all.
func TestRegainFloorOnFloorTakesNoStep(t *testing.T) {
	p, o := regainFloorPolicy(t)
	waitTaskCommand(t, p, map[string]any{"task": "regain_floor", "id": "floor2"})
	settleSurvey(t, p, p.decide(observeSparseEncounter(t, p, o)), anchorFloor)
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if out["action"] != nil || lastTask(t, out)["reason"] != "on_floor" {
		t.Fatalf("want on_floor without a step: %+v", out)
	}
}

// No floor in reach: an explicit end, never a guessed step.
func TestRegainFloorWithNoFloorNearbyEndsWithoutAStep(t *testing.T) {
	p, o := regainFloorPolicy(t)
	waitTaskCommand(t, p, map[string]any{"task": "regain_floor", "id": "floor3"})
	settleSurvey(t, p, p.decide(observeSparseEncounter(t, p, o)), func(float64, float64) []any { return []any{float64(40)} })
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if out["action"] != nil || lastTask(t, out)["reason"] != "no_floor_nearby" {
		t.Fatalf("want no_floor_nearby without a step: %+v", out)
	}
}

func lastTask(t *testing.T, out map[string]any) map[string]any {
	t.Helper()
	if task := taskStatus(t, out); task != nil && task["phase"] == "complete" {
		return task
	}
	t.Fatalf("task not complete: %+v", out)
	return nil
}

// A plan that ends away from its anchor walks back before it ends.
func TestLeaderPlanWalksHomeBeforeEnding(t *testing.T) {
	// The bundle with the instance-entry module, which runs go_to.
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "party_pull", "id": "away", "targetGuid": fallbackGUID(fallbackNPC), "spellId": 3018, "settleMs": 10000, "markIcon": 0})
	o.Players["3"].X = 12
	d := p.decide(observeSparseEncounter(t, p, o))
	if a, _ := d.Output["action"].(map[string]any); a == nil || a["capability"] != "send_party_message" {
		t.Fatalf("want the announcement: %+v", d.Output)
	}
	settleSignal(t, p, d, behavior.ActionSettledUnverified)
	p.decide(observeSparseEncounter(t, p, o))
	o.Players["4"].X = 30 // somewhere else when the plan ends
	waitTaskCommand(t, p, map[string]any{"task": "cancel_plan", "id": "away"})
	d = p.decide(observeSparseEncounter(t, p, o))
	if a, _ := d.Output["action"].(map[string]any); a == nil || a["body"] != "abort|away-1" {
		t.Fatalf("want abort: %+v", d.Output)
	}
	settleSignal(t, p, d, behavior.ActionSettledUnverified)
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	plan := planOf(t, out)
	if plan["result"] != nil || plan["phase"] != "returning_to_anchor" {
		t.Fatalf("want a walk home before the plan ends: %+v", plan)
	}
}

// toward: bounded straight steps to a point, each observed, ending on
// arrival; a body that stops getting closer ends no_progress.
func TestRegainFloorWalksStraightTowardAPoint(t *testing.T) {
	for _, stuck := range []bool{false, true} {
		p, o := regainFloorPolicy(t)
		self := o.Players["4"]
		waitTaskCommand(t, p, map[string]any{"task": "regain_floor", "id": "walk1",
			"toward": map[string]any{"x": float64(self.X) + 5, "y": float64(self.Y), "z": float64(self.Z) - 1.5}})
		var out map[string]any
		for i := 0; i < 20; i++ {
			d := p.decide(observeSparseEncounter(t, p, o))
			out = d.Output
			if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "move_body" {
				settleRangedBody(t, p, d, behavior.ActionSettledUnverified)
				if !stuck {
					self.X += 1.5
				}
				self.PositionRevision++
				continue
			}
			if task, _ := out["task"].(map[string]any); task != nil && task["phase"] == "complete" {
				break
			}
		}
		want := "arrived"
		if stuck {
			want = "no_progress"
		}
		if last := lastTask(t, out); last["reason"] != want {
			t.Fatalf("stuck=%v: want %s: %+v", stuck, want, last)
		}
	}
}
