package world

import (
	"context"
	"fmt"
	"math"
	"strings"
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

// A running plan whose body is away from its anchor walks back first.
func TestLeaderPlanWalksBackToItsAnchor(t *testing.T) {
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
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	plan := planOf(t, out)
	if plan["result"] != nil || plan["phase"] != "returning_to_anchor" {
		t.Fatalf("want a walk back to the anchor: %+v", plan)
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

// Live on the Dire Maul library bridge the tank stood off the navmesh after a
// chase and every go_to was refused at route planning until a GM teleport. A
// planner-refused owner go_to now surveys the floor, steps onto it, and sends
// the same destination once more.
func TestPlannerRefusedGoToRegainsFloorAndRetriesOnce(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Players["4"].GroundRunSpeed = proto.Float32(7)
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "go_to", "id": "walk", "mapId": float64(o.GetMapId()), "x": 60, "y": 10, "z": 10})
	d := pullAction(t, p, o, "instance_entry_status")
	rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
	d = pullAction(t, p, o, "acquire_idle_interaction")
	state := rangedStatusReply(o)
	state["interactionOwner"], state["interactionLeaseRemainingMs"] = "exploration", "30000"
	rangedReadReceipt(t, p, d, map[string]any{"token": "walk-token", "state": state}, behavior.ActionConfirmed)
	d = pullAction(t, p, o, "plan_route_leg")
	rangedReadReceipt(t, p, d, nil, behavior.ActionFailed)
	d = pullAction(t, p, o, "instance_entry_status") // the go_to reconciles its own lease
	rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
	// The refused go_to hands over to a floor survey instead of just ending.
	self := o.Players["4"]
	gap := func(x, y float64) []any {
		if x > float64(self.X)+.5 && x < float64(self.X)+1.5 && y > float64(self.Y)-.1 && y < float64(self.Y)+.1 {
			return []any{float64(self.Z)}
		}
		return []any{}
	}
	d = p.decide(observeSparseEncounter(t, p, o))
	if task := taskStatus(t, d.Output); task == nil || task["id"] != "walk.floor" {
		t.Fatalf("want the floor survey after the refused go_to: %+v", d.Output)
	}
	settleSurvey(t, p, d, gap)
	d = pullAction(t, p, o, "move_body")
	settleRangedBody(t, p, d, behavior.ActionSettledUnverified)
	self.X += 1
	self.PositionRevision = 12
	for tick := 0; tick < 4; tick++ {
		d = p.decide(observeSparseEncounter(t, p, o))
		if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "ground_layers" {
			settleSurvey(t, p, d, func(float64, float64) []any { return []any{float64(self.Z)} })
			break
		}
	}
	var task map[string]any
	for tick := 0; tick < 3; tick++ {
		if task = taskStatus(t, p.decide(observeSparseEncounter(t, p, o)).Output); task != nil && task["id"] == "walk.retry" {
			break
		}
	}
	if task == nil || task["id"] != "walk.retry" || task["kind"] != "go_to" {
		t.Fatalf("want the same destination sent again after regaining floor: %+v", task)
	}
}

// DMW run 4, 15 Dec 15:58: the tank kept walking home to the anchor while a
// second pack killed the party behind him. A walk home yields to the fight:
// the plan cancels it, and it does not count as a failed return.
func TestLeaderPlanWalkHomeYieldsWhenThePartyIsAttacked(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "party_pull", "id": "away", "targetGuid": fallbackGUID(fallbackNPC), "spellId": 3018, "settleMs": 10000, "markIcon": 0})
	o.Players["3"].X = 12
	d := p.decide(observeSparseEncounter(t, p, o))
	settleSignal(t, p, d, behavior.ActionSettledUnverified)
	p.decide(observeSparseEncounter(t, p, o))
	o.Players["4"].X = 30
	plan := planOf(t, p.decide(observeSparseEncounter(t, p, o)).Output)
	if plan["phase"] != "returning_to_anchor" {
		t.Fatalf("want a walk back to the anchor: %+v", plan)
	}
	var walk map[string]any
	for tick := 0; tick < 6 && (walk == nil || walk["kind"] != "go_to"); tick++ {
		d = p.decide(observeSparseEncounter(t, p, o))
		walk = taskStatus(t, d.Output)
	}
	if walk == nil || walk["kind"] != "go_to" {
		t.Fatalf("want the walk home running: %+v", walk)
	}
	o.Targets[fallbackGUID(fallbackNPC)].Engaged = true
	o.Players["3"].InCombat, o.Players["3"].CombatKnown = true, true
	// The walk settles its own outstanding read, then ends canceled.
	var out map[string]any
	for tick := 0; tick < 8; tick++ {
		if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "instance_entry_status" {
			rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
		}
		d = p.decide(observeSparseEncounter(t, p, o))
		out = d.Output
	}
	plan = planOf(t, out)
	if !planHistoryHas(plan, "walk_yields_to_defense", "") {
		t.Fatalf("want the walk home canceled for the fight: %+v", plan)
	}
	if planHistoryHas(plan, "return_home_failed", "") {
		t.Fatalf("a walk canceled for defense is not a failed return: %+v", plan)
	}
	if task := taskStatus(t, out); task != nil && task["kind"] == "go_to" {
		t.Fatalf("the walk home still runs during the fight: %+v", task)
	}
}

// DMW 15 Dec 18:49: the step settled with the body on its target but the body
// stood still, so its position revision never advanced; the task waited on
// waiting_for_floor_step_evidence forever. The landed step is the evidence.
func TestRegainFloorAcceptsALandedStepWithoutANewPositionRevision(t *testing.T) {
	p, o := regainFloorPolicy(t)
	waitTaskCommand(t, p, map[string]any{"task": "regain_floor", "id": "floor4"})
	self := o.Players["4"]
	gap := func(x, y float64) []any {
		if x > float64(self.X)+.5 && x < float64(self.X)+1.5 && y > float64(self.Y)-.1 && y < float64(self.Y)+.1 {
			return []any{float64(self.Z)}
		}
		return []any{}
	}
	settleSurvey(t, p, p.decide(observeSparseEncounter(t, p, o)), gap)
	d := p.decide(observeSparseEncounter(t, p, o))
	if a, _ := d.Output["action"].(map[string]any); a == nil || a["capability"] != "move_body" {
		t.Fatalf("want one step onto the floor: %+v", d.Output)
	}
	settleRangedBody(t, p, d, behavior.ActionSettledUnverified)
	self.X += 1 // on the target; PositionRevision unchanged
	onFloor := func(float64, float64) []any { return []any{float64(self.Z)} }
	surveyed := false
	for tick := 0; tick < 4 && !surveyed; tick++ {
		d = p.decide(observeSparseEncounter(t, p, o))
		if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "ground_layers" {
			settleSurvey(t, p, d, onFloor)
			surveyed = true
		}
	}
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if !surveyed {
		t.Fatalf("want the landed step accepted and the floor surveyed again: %+v", out)
	}
	if last := lastTask(t, out); last["reason"] != "on_floor" || last["steps"] != float64(1) {
		t.Fatalf("want on_floor after one step: %+v", out)
	}
}

// DMW 15 Dec 20:30: the server left the tank's own movement flags at
// forward+falling with the body standing on the floor. Every plan ended
// anchor_not_witnessed (witness rejects a moving body) and regain_floor waited
// for a stopped body. A clear_area order now takes one real step to clear the
// stale flags, from floor too, then replays the order.
func TestClearAreaUnsticksAFrozenMovingBody(t *testing.T) {
	p, o := regainFloorPolicy(t)
	self := o.Players["4"]
	self.MovementKnown, self.Moving, self.PositionAgeMs = true, true, 9000
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "frozen", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20})
	// The floor survey is refused for such a body (route_leg: moving position
	// stale), so the step is straight ahead, with no survey.
	var d behavior.Decision
	var a map[string]any
	for tick := 0; tick < 6 && (a == nil || a["capability"] != "move_body"); tick++ {
		d = p.decide(observeSparseEncounter(t, p, o))
		a, _ = d.Output["action"].(map[string]any)
		if a != nil && a["capability"] == "ground_layers" {
			t.Fatalf("surveyed a body whose survey is refused: %+v", d.Output)
		}
		if a != nil && a["capability"] == "movement_owner" {
			settleRangedBody(t, p, d, behavior.ActionSettledUnverified)
		}
	}
	if a == nil || a["capability"] != "move_body" {
		t.Fatalf("want one step to clear the stale moving flags: task=%+v action=%+v", d.Output["task"], d.Output["action"])
	}
	// Grommash, review of 921: later rungs are TestUnwitnessedPoseClimbsTheNeverStopLadder.
	if b, _ := a["bearingRadians"].(float64); math.Abs(b) > 1e-3 {
		t.Fatalf("first unstick step must go along the facing: %+v", a)
	}
}

// PR 894: a go_to standing at a lip gets a start-only leg with unwalkedEdge.
// Entry refuses it (no endless walk to its own position) and the go_to
// hands over to the same floor survey as a planner refusal, not a stop.
func TestStartOnlyLipLegRegainsFloorLikeAPlannerRefusal(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Players["4"].GroundRunSpeed = proto.Float32(7)
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "go_to", "id": "walk", "mapId": float64(o.GetMapId()), "x": 60, "y": 10, "z": 10})
	d := pullAction(t, p, o, "instance_entry_status")
	rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
	d = pullAction(t, p, o, "acquire_idle_interaction")
	state := rangedStatusReply(o)
	state["interactionOwner"], state["interactionLeaseRemainingMs"] = "exploration", "30000"
	rangedReadReceipt(t, p, d, map[string]any{"token": "walk-token", "state": state}, behavior.ActionConfirmed)
	d = pullAction(t, p, o, "plan_route_leg")
	self := o.Players["4"]
	leg := rangedLegReply(o, [][3]float32{{self.X, self.Y, self.Z}})
	leg["goalReached"], leg["guidanceStatus"], leg["pathLength"] = false, "partial_corridor", float64(0)
	leg["unwalkedEdge"] = map[string]any{"from": map[string]any{"x": float64(self.X), "y": float64(self.Y), "z": float64(self.Z)},
		"to": map[string]any{"x": float64(self.X) + .1, "y": float64(self.Y), "z": float64(self.Z) + 1.5}, "rise": 1.5, "run": .1}
	rangedReadReceipt(t, p, d, leg, behavior.ActionConfirmed)
	d = pullAction(t, p, o, "instance_entry_status") // the go_to reconciles its own lease
	rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
	d = p.decide(observeSparseEncounter(t, p, o))
	if task := taskStatus(t, d.Output); task == nil || task["id"] != "walk.floor" {
		t.Fatalf("want the floor survey after the start-only lip leg: %+v", d.Output)
	}
}

// DMW 16 Dec 05:36-05:48: after the Prince kill the tank's own pose stayed
// positionInferred (a realm-driven self spline settled at its destination)
// while he stood still, and ten clear_area orders ended anchor_not_witnessed.
// Khadgar, 16 Dec: the Lua presses a zero-distance witness_pose proactively
// whenever the own pose reads inferred while standing and alive, so the order
// is never refused for it: no step, and the clear_area runs from the written
// pose. An order that arrives while the press is in flight replays after it.
func TestInferredStandingPoseIsWitnessedBeforeAnyOrder(t *testing.T) {
	for _, tc := range []string{"idle", "order during press"} {
		t.Run(tc, func(t *testing.T) {
			p, o := regainFloorPolicy(t)
			self := o.Players["4"]
			self.PositionInferred, self.MovementKnown, self.Moving = true, true, false
			d := p.decide(observeSparseEncounter(t, p, o))
			a, _ := d.Output["action"].(map[string]any)
			if a == nil || a["capability"] != "move_body" || a["witnessPose"] != true || a["bearingRadians"] != nil || a["durationMs"] != nil {
				t.Fatalf("want a proactive zero-distance witness press: %+v", d.Output)
			}
			id, err := p.host.ReserveAction(d)
			if err != nil {
				t.Fatal(err)
			}
			if tc == "order during press" {
				waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "prince", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20})
			}
			if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id,
				Outcome: behavior.ActionSettledUnverified, Payload: map[string]any{"capability": "move_body", "policy_request_id": d.Output["actionRequestId"],
					"phase": "witness_pose_written", "transport_written": true, "effect_observed": false}}}); err != nil {
				t.Fatal(err)
			}
			// Actions now shows the pose it wrote against this revision.
			self.PositionInferred, self.PositionEstimated = false, true
			if tc == "idle" {
				waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "prince", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20})
			}
			var task map[string]any
			for tick := 0; tick < 12; tick++ {
				d = p.decide(observeSparseEncounter(t, p, o))
				if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "move_body" && a["witnessPose"] != true {
					t.Fatalf("a step for a witnessed pose: %+v", d.Output)
				} else if a != nil && a["capability"] == "movement_owner" {
					settleRangedBody(t, p, d, behavior.ActionSettledUnverified)
				}
				if task, _ = d.Output["task"].(map[string]any); task["kind"] == "clear_area" {
					break
				}
			}
			if task["kind"] != "clear_area" || task["id"] != "prince" {
				t.Fatalf("want the clear_area running from the witnessed pose: %+v", task)
			}
		})
	}
}

// ladderRun is what one climb did: step bearings, walkable reads, relog
// presses and the relog deferrals reported on the running unstick task.
type ladderRun struct {
	witnessed int
	bearings  []float64
	walkable  int
	relogs    []string
	deferrals map[string]int
	exhausted bool
}

// climbLadder settles every ladder action for ticks decisions. A step lands a
// yard along its bearing but the pose stays unwitnessed; onRelog runs after
// each settled self_relog press.
func climbLadder(t *testing.T, p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse, ticks int, onRelog func(n int) bool) ladderRun {
	t.Helper()
	self := o.Players["4"]
	run := ladderRun{deferrals: map[string]int{}}
	for tick := 0; tick < ticks; tick++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		if task, _ := d.Output["task"].(map[string]any); task != nil {
			if f, _ := task["poseFault"].(map[string]any); f != nil {
				if why, _ := f["relog"].(string); why != "" {
					run.deferrals[why]++
				}
			}
			if task["relogsExhausted"] == true {
				run.exhausted = true
			}
		}
		a, _ := d.Output["action"].(map[string]any)
		switch {
		case a == nil:
		case a["capability"] == "movement_owner":
			settleRangedBody(t, p, d, behavior.ActionSettledUnverified)
		case a["capability"] == "move_body" && a["witnessPose"] == true:
			// The press is written but the pose stays unwitnessed.
			run.witnessed++
			settleRangedBody(t, p, d, behavior.ActionSettledUnverified)
		case a["capability"] == "move_body":
			b := a["bearingRadians"].(float64)
			run.bearings = append(run.bearings, b)
			settleRangedBody(t, p, d, behavior.ActionSettledUnverified)
			self.X += float32(math.Cos(float64(self.Orientation) + b))
			self.Y += float32(math.Sin(float64(self.Orientation) + b))
		case a["capability"] == "walkable_points":
			run.walkable++
			settleFlightpointDecision(t, p, d, behavior.ActionConfirmed, map[string]any{"points": []any{
				map[string]any{"x": float64(self.X) + 4, "y": float64(self.Y), "z": float64(self.Z)}}})
		case a["capability"] == "self_relog":
			reason, _ := a["reason"].(string)
			run.relogs = append(run.relogs, reason)
			settleFlightpointDecision(t, p, d, behavior.ActionSettledUnverified, map[string]any{})
			if onRelog != nil && !onRelog(len(run.relogs)) {
				return run
			}
		default:
			t.Fatalf("unexpected action %+v", a)
		}
	}
	return run
}

func ladderPolicy(t *testing.T, frozen bool, source string) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	var p *fallbackPolicyTest
	if source == "" {
		p = newFallbackPolicyTest(t, "")
	} else {
		host, err := behavior.NewSession(context.Background(), fallbackSession, withClassModules(source))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(host.Close)
		p = &fallbackPolicyTest{t: t, host: host}
	}
	o := leaderPlanObservation()
	o.Players["4"].GroundRunSpeed = proto.Float32(7)
	for _, q := range o.Players {
		q.CombatKnown, q.InCombat = true, false
	}
	self := o.Players["4"]
	if frozen {
		self.MovementKnown, self.Moving, self.PositionAgeMs = true, true, 9000
	} else {
		self.PositionInferred, self.MovementKnown, self.Moving = true, true, false
	}
	if d := p.decide(observeSparseEncounter(t, p, o)); d.Output["action"] != nil {
		// The proactive witness press: written, but the pose stays inferred.
		settleRangedBody(t, p, d, behavior.ActionSettledUnverified)
	}
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "lad", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20})
	return p, o
}

func relogCompleted(t *testing.T, p *fallbackPolicyTest) {
	t.Helper()
	if _, err := p.host.Enqueue(behavior.Event{Kind: "self_relog", Value: map[string]any{"outcome": "completed", "phase": "policy_restored"}}); err != nil {
		t.Fatal(err)
	}
}

// Grommash, review of 921: an own pose that stays unwitnessed must never end
// in a stop. Each failure of the same body and visit escalates: a step along
// the facing, then +90, +180 and +270 degrees, then a random walkable point,
// then a fault report and a self relog; the relog's completion resumes the
// order on the restored policy.
func TestUnwitnessedPoseClimbsTheNeverStopLadder(t *testing.T) {
	for _, frozen := range []bool{false, true} {
		t.Run(map[bool]string{false: "inferred", true: "frozen moving"}[frozen], func(t *testing.T) {
			p, o := ladderPolicy(t, frozen, "")
			run := climbLadder(t, p, o, 400, func(int) bool { return false })
			if run.witnessed == 0 && !frozen {
				t.Fatal("no witness_pose press before the steps")
			}
			want := []float64{0, math.Pi / 2, math.Pi, -math.Pi / 2}
			if len(run.bearings) < 4 {
				t.Fatalf("want four rotated steps: %v", run.bearings)
			}
			for i, w := range want {
				if d := math.Remainder(run.bearings[i]-w, 2*math.Pi); math.Abs(d) > 1e-3 {
					t.Fatalf("step %d bearing %v, want %v (all %v)", i+1, run.bearings[i], w, run.bearings)
				}
			}
			kind := map[bool]string{false: "inferred", true: "frozen moving"}[frozen]
			if run.walkable != 1 || len(run.relogs) != 1 || !strings.Contains(run.relogs[0], kind) {
				t.Fatalf("want the walkable rung then a relog reporting %q: %+v", kind, run)
			}
			// The restored policy resumes the order: a fresh ladder from the
			// first rung, not a stop.
			relogCompleted(t, p)
			for tick := 0; tick < 12; tick++ {
				d := p.decide(observeSparseEncounter(t, p, o))
				a, _ := d.Output["action"].(map[string]any)
				if a != nil && a["capability"] == "movement_owner" {
					settleRangedBody(t, p, d, behavior.ActionSettledUnverified)
				}
				if a != nil && a["capability"] == "move_body" {
					// Rung one: the witness press, or for a body reading
					// "moving" (no press possible) the step along the facing.
					if frozen && a["witnessPose"] == true || !frozen && a["witnessPose"] != true ||
						frozen && math.Abs(a["bearingRadians"].(float64)) > 1e-3 {
						t.Fatalf("resumed order should restart at the first rung: %+v", a)
					}
					return
				}
			}
			t.Fatal("the order was not resumed after the relog")
		})
	}
}

// Grommash, review of 922 (the 04:21 lesson): no relog with a member dead or
// in combat, or the self in combat. The ladder keeps stepping and reports
// relog_deferred_party_unsafe.
func TestPoseLadderNeverRelogsAnUnsafeParty(t *testing.T) {
	for _, tc := range []string{"member dead", "member in combat", "member combat unknown"} {
		t.Run(tc, func(t *testing.T) {
			p, o := ladderPolicy(t, false, "")
			q := o.Players["3"]
			switch tc {
			case "member dead":
				q.Alive = proto.Bool(false)
			case "member in combat":
				q.InCombat = true
			default:
				q.CombatKnown = false
			}
			run := climbLadder(t, p, o, 400, nil)
			if len(run.relogs) != 0 || run.deferrals["relog_deferred_party_unsafe"] == 0 || len(run.bearings) < 8 {
				t.Fatalf("want stepping and a reported deferral, no relog: relogs=%v deferrals=%v steps=%d", run.relogs, run.deferrals, len(run.bearings))
			}
		})
	}
}

// Grommash, review of 922: at least 120 s between relogs. Two consecutive
// climbs to the relog rung within that time press self_relog once.
func TestPoseLadderSpacesRelogs(t *testing.T) {
	p, o := ladderPolicy(t, false, "")
	run := climbLadder(t, p, o, 600, func(n int) bool { relogCompleted(t, p); return true })
	if len(run.relogs) != 1 || run.deferrals["relog_deferred_interval"] == 0 {
		t.Fatalf("want one relog and the second deferred by the interval: relogs=%d deferrals=%v", len(run.relogs), run.deferrals)
	}
}

// Grommash, review of 922: after 3 relogs without a witnessed pose the ladder
// stops relogging, keeps stepping and publishes the fault; a witnessed pose
// resets the count.
func TestPoseLadderStopsRelogAfterThreeAndAWitnessResets(t *testing.T) {
	source := strings.Replace(readEncounterBundle(t), "relog_min_interval_ms=120000", "relog_min_interval_ms=0", 1)
	if source == readEncounterBundle(t) {
		t.Fatal("relog interval tuning not found")
	}
	p, o := ladderPolicy(t, false, source)
	run := climbLadder(t, p, o, 1500, func(n int) bool { relogCompleted(t, p); return true })
	if len(run.relogs) != 3 || run.deferrals["relog_limit_reached"] == 0 || !run.exhausted {
		t.Fatalf("want exactly three relogs, then the limit reported: relogs=%d deferrals=%v exhausted=%v", len(run.relogs), run.deferrals, run.exhausted)
	}
	// A witnessed pose resets the count: the next stall may relog again.
	self := o.Players["4"]
	self.PositionInferred, self.PositionEstimated = false, true
	// The last unstick task ends (its replayed order now finds a witness).
	for tick := 0; tick < 60; tick++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		if a, _ := d.Output["action"].(map[string]any); a != nil && (a["capability"] == "move_body" || a["capability"] == "movement_owner") {
			settleRangedBody(t, p, d, behavior.ActionSettledUnverified)
		}
		if task, _ := d.Output["task"].(map[string]any); task == nil || task["kind"] != "regain_floor" {
			break
		}
	}
	waitTaskCommand(t, p, map[string]any{"task": "cancel_plan"})
	var idle map[string]any
	for tick := 0; tick < 3; tick++ {
		idle, _ = p.decide(observeSparseEncounter(t, p, o)).Output["task"].(map[string]any)
	}
	if idle == nil || idle["poseRelogs"] != nil || idle["poseFaults"] == nil {
		t.Fatalf("want the relog count reset and the fault history kept: %+v", idle)
	}
}

// Grommash, review of 923: an UNKNOWN witness press is never followed by an
// automatic second press for the same position revision, and its retained
// UNKNOWN row does not hold the body: no witness task waits behind it. A new
// revision may be pressed (a new operation), and a press known to be refused
// is pressed again after 20 observations.
func TestWitnessPressNeverRepeatsAnUnknownAndNeverHolds(t *testing.T) {
	for _, outcome := range []behavior.ActionOutcome{behavior.ActionUnknown, behavior.ActionNotDispatched} {
		t.Run(string(outcome), func(t *testing.T) {
			p, o := regainFloorPolicy(t)
			self := o.Players["4"]
			self.PositionInferred, self.MovementKnown, self.Moving = true, true, false
			d := p.decide(observeSparseEncounter(t, p, o))
			if a, _ := d.Output["action"].(map[string]any); a == nil || a["witnessPose"] != true {
				t.Fatalf("want the proactive press: %+v", d.Output)
			}
			id, err := p.host.ReserveAction(d)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: outcome,
				Payload: map[string]any{"capability": "move_body", "policy_request_id": d.Output["actionRequestId"], "phase": "witness_pose_refused", "transport_written": false}}}); err != nil {
				t.Fatal(err)
			}
			presses := 0
			for tick := 0; tick < 25; tick++ {
				d = p.decide(observeSparseEncounter(t, p, o))
				if a, _ := d.Output["action"].(map[string]any); a != nil && a["witnessPose"] == true {
					presses++
					settleRangedBody(t, p, d, behavior.ActionNotDispatched)
				}
				if tick == 24 && outcome == behavior.ActionUnknown {
					if task, _ := d.Output["task"].(map[string]any); task != nil && task["kind"] == "regain_floor" && task["phase"] != "complete" {
						t.Fatalf("a witness task holds the body behind an UNKNOWN: %+v", task)
					}
				}
			}
			switch outcome {
			case behavior.ActionUnknown:
				if presses != 0 {
					t.Fatalf("an UNKNOWN press was pressed again %d times for the same revision", presses)
				}
				// A new revision is a new operation, not a replay; the
				// retained UNKNOWN row does not block it.
				self.PositionRevision++
				d = p.decide(observeSparseEncounter(t, p, o))
				if a, _ := d.Output["action"].(map[string]any); a == nil || a["witnessPose"] != true {
					t.Fatalf("a new revision was not pressed behind the retained UNKNOWN: %+v", d.Output)
				}
			default:
				if presses != 1 {
					t.Fatalf("a refused press should be pressed again once after 20 observations: %d", presses)
				}
			}
		})
	}
}

// Grommash, review of 923: the witness stage waits for the host's active
// ledger (pending_active), not the retained rows, and that wait is bounded:
// with another operation still in flight the task ends
// witness_waiting_on_pending after 20 observations instead of holding.
func TestWitnessPressWaitOnTheHostIsBounded(t *testing.T) {
	p, o := regainFloorPolicy(t)
	self := o.Players["4"]
	self.PositionInferred, self.MovementKnown, self.Moving = true, true, false
	d := p.decide(observeSparseEncounter(t, p, o))
	if a, _ := d.Output["action"].(map[string]any); a == nil || a["witnessPose"] != true {
		t.Fatalf("want the proactive press: %+v", d.Output)
	}
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	// Transport accepted, still in flight at the host.
	if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionTransportAccepted,
		Payload: map[string]any{"capability": "move_body", "policy_request_id": d.Output["actionRequestId"], "phase": "witness_pose_written", "transport_written": true}}}); err != nil {
		t.Fatal(err)
	}
	self.PositionRevision++
	ended := false
	for tick := 0; tick < 30; tick++ {
		d = p.decide(observeSparseEncounter(t, p, o))
		if a, _ := d.Output["action"].(map[string]any); a != nil {
			t.Fatalf("pressed while the host still has an operation in flight: %+v", a)
		}
		if task, _ := d.Output["task"].(map[string]any); task != nil && task["phase"] == "complete" && task["reason"] == "witness_waiting_on_pending" {
			ended = true
		}
	}
	if !ended {
		t.Fatal("the witness task never ended witness_waiting_on_pending")
	}
}

// DMW 16 Dec 11:00-12:22: the never-stop ladder's step rung ended
// floor_walkable_points_refused every time. The host admits a walkable
// points read only for the current body and its observed visit
// (policy_instance_entry.go), and the read carried no visitId.
func TestWalkableFloorReadCarriesTheObservedVisit(t *testing.T) {
	p, o := regainFloorPolicy(t)
	waitTaskCommand(t, p, map[string]any{"task": "regain_floor", "id": "walk-visit", "walkable": map[string]any{"radius": 8}})
	d := p.decide(observeSparseEncounter(t, p, o))
	a, _ := d.Output["action"].(map[string]any)
	if a == nil || a["capability"] != "walkable_points" {
		t.Fatalf("want a walkable points read: %+v", d.Output)
	}
	if fmt.Sprint(a["visitId"]) != fmt.Sprint(o.VisitId) {
		t.Fatalf("want the read bound to the observed visit %v: %+v", o.VisitId, a)
	}
}

// DMW 16 Dec 20:31-20:44: Arlen, revived at the entrance, stood 13 min. Her
// go_to's route was refused, the floor survey found her already on the floor
// (0 steps), and the retry was dropped. On the floor the go_to resumes, and a
// retry refused again walks a shorter leg toward the same destination.
func TestRefusedGoToOnTheFloorKeepsWalkingInLegs(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Players["4"].GroundRunSpeed = proto.Float32(7)
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "go_to", "id": "walk", "mapId": float64(o.GetMapId()), "x": 60, "y": 10, "z": 10})
	refuse := func() {
		t.Helper()
		d := pullAction(t, p, o, "instance_entry_status")
		rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
		d = pullAction(t, p, o, "acquire_idle_interaction")
		state := rangedStatusReply(o)
		state["interactionOwner"], state["interactionLeaseRemainingMs"] = "exploration", "30000"
		rangedReadReceipt(t, p, d, map[string]any{"token": "walk-token", "state": state}, behavior.ActionConfirmed)
		d = pullAction(t, p, o, "plan_route_leg")
		rangedReadReceipt(t, p, d, nil, behavior.ActionFailed)
		d = pullAction(t, p, o, "instance_entry_status") // the go_to reconciles its own lease
		rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
	}
	refuse()
	self := o.Players["4"]
	d := p.decide(observeSparseEncounter(t, p, o))
	if task := taskStatus(t, d.Output); task == nil || task["id"] != "walk.floor" {
		t.Fatalf("want the floor survey after the refused go_to: %+v", d.Output)
	}
	// Already on the floor: every column has floor at the body's height.
	settleSurvey(t, p, d, func(float64, float64) []any { return []any{float64(self.Z)} })
	var task map[string]any
	for tick := 0; tick < 4; tick++ {
		d = p.decide(observeSparseEncounter(t, p, o))
		if task = taskStatus(t, d.Output); task != nil && task["id"] == "walk.retry" {
			if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "instance_entry_status" {
				rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
			}
			break
		}
	}
	if task == nil || task["id"] != "walk.retry" || task["kind"] != "go_to" {
		t.Fatalf("want the destination sent again from the floor: %+v", task)
	}
	// The retry is refused too: answer its reads until the route is refused.
	refused := false
	for tick := 0; tick < 12 && !refused; tick++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		a, _ := d.Output["action"].(map[string]any)
		switch {
		case a == nil:
		case a["capability"] == "instance_entry_status":
			rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
		case a["capability"] == "acquire_idle_interaction":
			state := rangedStatusReply(o)
			state["interactionOwner"], state["interactionLeaseRemainingMs"] = "exploration", "30000"
			rangedReadReceipt(t, p, d, map[string]any{"token": "walk-token", "state": state}, behavior.ActionConfirmed)
		case a["capability"] == "plan_route_leg":
			rangedReadReceipt(t, p, d, nil, behavior.ActionFailed)
			refused = true
		default:
			t.Fatalf("unexpected action while retrying: %+v", a)
		}
	}
	if !refused {
		t.Fatalf("want the retry to plan its route")
	}
	for tick := 0; tick < 6; tick++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "instance_entry_status" {
			rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
			continue
		}
		if task = taskStatus(t, d.Output); task != nil && task["id"] == "walk.retry.l1" {
			break
		}
	}
	if task == nil || task["id"] != "walk.retry.l1" || task["kind"] != "go_to" {
		t.Fatalf("want a shorter leg toward the destination after the retry was refused: %+v", task)
	}
	// Half way along the straight line from (10,10) to (60,10).
	if dest, _ := task["destination"].(map[string]any); dest == nil || dest["x"] != float64(35) || dest["y"] != float64(10) {
		t.Fatalf("want the leg half way to the destination: %+v", task)
	}
}

// DMW 15 Dec 18:36 and 20:30 (tank), 16 Dec 23:41-00:03 (all five, no pull
// for 22 minutes): an own pose left client-written (positionEstimated) at
// rest, revision frozen, refused every clear_area start anchor_not_witnessed
// until a client restart. Khadgar, 17 Dec: it climbs the same never-stop pose
// ladder (witness press, steps, walkable point) to a relog that reports it.
func TestEstimatedStandingPoseClimbsThePoseLadder(t *testing.T) {
	for _, tc := range []struct {
		name, report string
		set          func(o *actionsv1.EncounterObservationResponse)
	}{
		// As read live at 23:59: estimated, movement state unknown, not moving.
		{"estimated", "estimated", func(o *actionsv1.EncounterObservationResponse) {
			self := o.Players["4"]
			self.PositionEstimated, self.MovementKnown, self.Moving = true, false, false
		}},
		// Gazlowe, 17 Dec: a MoveBody sent in melee left motionUnconfirmed
		// set at rest; the pose itself reads received, not estimated.
		{"motion unconfirmed", "motion unconfirmed", func(o *actionsv1.EncounterObservationResponse) {
			self := o.Players["4"]
			self.MovementKnown, self.Moving = true, false
			o.Navigation.MotionUnconfirmed = true
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newFallbackPolicyTest(t, "")
			o := leaderPlanObservation()
			o.Players["4"].GroundRunSpeed = proto.Float32(7)
			for _, q := range o.Players {
				q.CombatKnown, q.InCombat = true, false
			}
			tc.set(o)
			if d := p.decide(observeSparseEncounter(t, p, o)); d.Output["action"] != nil {
				settleRangedBody(t, p, d, behavior.ActionSettledUnverified)
			}
			waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "lad", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20})
			run := climbLadder(t, p, o, 400, func(int) bool { return false })
			if len(run.relogs) != 1 || !strings.Contains(run.relogs[0], tc.report) {
				t.Fatalf("want the pose ladder to reach a relog reporting %q: %+v", tc.report, run)
			}
			if run.witnessed == 0 && len(run.bearings) == 0 && run.walkable == 0 {
				t.Fatalf("want the cheaper rungs before the relog: %+v", run)
			}
		})
	}
}

// DMW 15 Dec 18:45 and 17 Dec 00:15-00:25: the never-stop ladder's step rung
// (a regain_floor with a walkable point, not an unstick) wrote its step, the
// step settled, and the body showed no evidence of moving. The child sat in
// waiting_for_floor_step_evidence for good and held the plan: no other rung
// could act and no pull came. Every floor step's evidence wait is bounded,
// not only an unstick's.
func TestLadderStepWithNoEvidenceEndsItsChild(t *testing.T) {
	p, o := newFallbackPolicyTest(t, ""), leaderPlanObservation()
	o.Players["4"].GroundRunSpeed = proto.Float32(7)
	for _, q := range o.Players {
		q.CombatKnown, q.InCombat = true, false
	}
	delete(o.Targets, fallbackGUID(fallbackNPC)) // nothing near: the step's point is safe
	self := o.Players["4"]
	self.MovementKnown, self.Moving = true, false
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "regain_floor", "id": "ns-n1", "walkable": map[string]any{"radius": 8}})
	var phase any
	stepped := false
	for tick := 0; tick < 80; tick++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		task, _ := d.Output["task"].(map[string]any)
		phase = task["phase"]
		a, _ := d.Output["action"].(map[string]any)
		if task["id"] != "ns-n1" || phase == "complete" {
			if !stepped {
				t.Fatalf("fixture: the child ended before writing its step (phase %v)", phase)
			}
			return // the child ended
		}
		switch {
		case a == nil:
		case a["capability"] == "movement_owner":
			settleRangedBody(t, p, d, behavior.ActionSettledUnverified)
		case a["capability"] == "walkable_points":
			settleFlightpointDecision(t, p, d, behavior.ActionConfirmed, map[string]any{"points": []any{
				map[string]any{"x": float64(self.X) + 4, "y": float64(self.Y), "z": float64(self.Z)}}})
		case a["capability"] == "move_body":
			// Written and settled, but the body never shows it moved.
			stepped = true
			settleRangedBody(t, p, d, behavior.ActionSettledUnverified)
		default:
			t.Fatalf("unexpected action %+v", a)
		}
	}
	t.Fatalf("the ladder's step child still holds the plan after 80 decisions: phase %v", phase)
}

// Khadgar, 17 Dec 00:26: a never-stop ladder child that never gets its
// evidence is abandoned within ladder_child_ms (30 s) on the frame clock,
// and another rung acts within 60 s of it starting. The evidence-wait bound
// is switched off here so only the deadline can end the child.
func TestLadderChildDeadlineLetsAnotherRungAct(t *testing.T) {
	// Grommash, review of 970: also a step press that stays pending.
	for _, pending := range []bool{false, true} {
		t.Run(map[bool]string{false: "no evidence", true: "press pending"}[pending], func(t *testing.T) { ladderChildDeadline(t, pending) })
	}
}

func ladderChildDeadline(t *testing.T, pending bool) {
	src := rangedRouteSource(t, "")
	src = strings.Replace(src, "M.tuning.unstick_evidence_waits=20", "M.tuning.unstick_evidence_waits=100000", 1)
	// The plan stays idle with nothing to pull, as live (see TestNeverStopStepRungDoesNotRepeatForever).
	src = strings.Replace(src, "body_pull_reasons={", "body_pull_reasons={},unused_body_pull_reasons={", 1)
	src = strings.Replace(src, "        if not target then plan_end(plan,reason);return end",
		"        if not target then return wait(reason) end", 1)
	src = strings.Replace(src, "local function decide(frame)",
		"local test_skew=0\nlocal function decide(frame)\ntest_skew=test_skew+4000\n"+
			"if frame.clock and frame.clock.monotonicMs then frame.clock.monotonicMs=frame.clock.monotonicMs+test_skew end", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	delete(o.Targets, fallbackGUID(fallbackNPC))
	o.Players["3"].X = 12
	for _, q := range o.Players {
		q.AliveKnown, q.Alive, q.CombatKnown, q.InCombat = true, proto.Bool(true), true, false
	}
	self := o.Players["4"]
	self.MovementKnown, self.Moving = true, false
	self.GroundRunSpeed = proto.Float32(7)
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "dl", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 0})
	var deadlineIdle float64 = -1
	var childStartIdle float64 = -1
	var late func() // the pending press, settled only after the deadline
	for i := 0; i < 120; i++ {
		if late != nil && deadlineIdle >= 0 {
			late()
			late = func() {}
		}
		d := p.decide(observeSparseEncounter(t, p, o))
		if a, _ := d.Output["action"].(map[string]any); a != nil {
			switch a["capability"] {
			case "walkable_points":
				settleFlightpointDecision(t, p, d, behavior.ActionConfirmed, map[string]any{"points": []any{
					map[string]any{"x": float64(self.X) + 4, "y": float64(self.Y), "z": float64(self.Z)}}})
			case "movement_owner":
				settleRangedBody(t, p, d, behavior.ActionSettledUnverified)
			case "move_body":
				// Written and settled with the body never shown moving, or
				// left pending at the host.
				if !pending {
					settleRangedBody(t, p, d, behavior.ActionSettledUnverified)
				} else if late == nil {
					// Reserved at the host (in flight), its result held back.
					id, err := p.host.ReserveAction(d)
					if err != nil {
						t.Fatal(err)
					}
					capability, reqID := a["capability"], d.Output["actionRequestId"]
					late = func() {
						if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id,
							Outcome: behavior.ActionSettledUnverified, Payload: map[string]any{"capability": capability, "policy_request_id": reqID, "transport_written": true}}}); err != nil {
							t.Fatal(err)
						}
					}
				}
			case "send_party_message", "set_raid_mark":
				settleSignal(t, p, d, behavior.ActionSettledUnverified)
			case "ground_layers", "line_of_sight", "instance_entry_status":
				t.Fatalf("fixture: unexpected read %v", a["capability"])
			}
		}
		task, _ := d.Output["task"].(map[string]any)
		plan, _ := task["plan"].(map[string]any)
		hist, _ := plan["history"].([]any)
		for _, h := range hist {
			m, _ := h.(map[string]any)
			idle, _ := m["idleMs"].(float64)
			switch {
			case m["event"] == "never_stop" && m["rung"] == "step" && childStartIdle < 0:
				childStartIdle = idle
			case m["event"] == "ladder_child_deadline" && deadlineIdle < 0:
				deadlineIdle = idle
			case m["event"] == "never_stop" && deadlineIdle >= 0 && idle >= deadlineIdle && idle > childStartIdle:
				if idle-childStartIdle > 60000 {
					t.Fatalf("another rung acted %v ms after the child started, want within 60 s", idle-childStartIdle)
				}
				if deadlineIdle-childStartIdle > 34000 {
					t.Fatalf("the child was abandoned %v ms after it started, want within ladder_child_ms", deadlineIdle-childStartIdle)
				}
				return
			}
		}
	}
	t.Fatalf("want ladder_child_deadline and then another rung (child started at idle %v, deadline at %v)", childStartIdle, deadlineIdle)
}

// Khadgar, 17 Dec 02:5x (DMW 02:05-02:27, a 23 min freeze): a lifetime cap of
// three relogs is itself a stop state. The cap is a rolling window
// (relog_window_ms, 30 min of wall clock): with the clock advancing 5 s per
// decision, a body that keeps freezing is relogged again once its oldest
// relog leaves the window, after the limit was reported in between.
func TestPoseLadderRelogCapIsARollingWindow(t *testing.T) {
	source := strings.Replace(readEncounterBundle(t), "relog_min_interval_ms=120000", "relog_min_interval_ms=0", 1)
	source = strings.Replace(source, "local function decide(frame)",
		"local test_unix=0\nlocal function decide(frame)\ntest_unix=test_unix+5000\n"+
			"if frame.clock and frame.clock.unixMs then frame.clock.unixMs=frame.clock.unixMs+test_unix end", 1)
	p, o := ladderPolicy(t, false, source)
	run := climbLadder(t, p, o, 1500, func(n int) bool { relogCompleted(t, p); return n < 5 })
	if len(run.relogs) < 5 || run.deferrals["relog_limit_reached"] == 0 {
		t.Fatalf("want the limit reported and then more relogs once the window rolls: relogs=%d deferrals=%v", len(run.relogs), run.deferrals)
	}
}

// Khadgar, 17 Dec 02:5x: the driver re-issues its order every ~35 s while the
// pose stays frozen. The pose ladder is keyed on the frozen pose, so a new
// order continues at the next rung (no second witness press); a new freeze
// (another pose revision) starts the ladder again.
func TestPoseLadderContinuesAcrossAReissuedOrder(t *testing.T) {
	p, o := ladderPolicy(t, false, "")
	self := o.Players["4"]
	stepOnce := func() (witness bool, bearing bool) {
		t.Helper()
		for tick := 0; tick < 80; tick++ {
			d := p.decide(observeSparseEncounter(t, p, o))
			a, _ := d.Output["action"].(map[string]any)
			switch {
			case a == nil:
			case a["capability"] == "movement_owner":
				settleRangedBody(t, p, d, behavior.ActionSettledUnverified)
			case a["capability"] == "move_body" && a["witnessPose"] == true:
				settleRangedBody(t, p, d, behavior.ActionSettledUnverified)
				return true, false
			case a["capability"] == "move_body":
				// The step lands a yard along its bearing (as climbLadder).
				b := a["bearingRadians"].(float64)
				settleRangedBody(t, p, d, behavior.ActionSettledUnverified)
				self.X += float32(math.Cos(float64(self.Orientation) + b))
				self.Y += float32(math.Sin(float64(self.Orientation) + b))
				return false, true
			default:
				t.Fatalf("unexpected action %+v", a)
			}
		}
		t.Fatal("no ladder press")
		return
	}
	// The driver's re-issue: the running unstick task (and its replayed
	// order) is canceled and a new clear_area order arrives.
	reissue := func(id string) {
		t.Helper()
		d := p.decide(observeSparseEncounter(t, p, o))
		if a, _ := d.Output["action"].(map[string]any); a != nil {
			t.Fatalf("reissue: unexpected press: %+v", a)
		}
		if task, _ := d.Output["task"].(map[string]any); task != nil && task["kind"] == "regain_floor" {
			waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": task["id"]})
		}
		waitTaskCommand(t, p, map[string]any{"task": "cancel_plan"})
		waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": id, "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20})
	}

	if w, _ := stepOnce(); !w {
		t.Fatal("fixture: want the first rung to be the witness press")
	}
	reissue("lad2")
	if w, b := stepOnce(); w || !b {
		t.Fatalf("want the re-issued order to continue at the next rung (a step), not a new witness press")
	}
	// A new freeze: another pose revision starts the ladder at the witness press.
	self.PositionRevision += 7
	reissue("lad3")
	if w, _ := stepOnce(); !w {
		d := p.decide(observeSparseEncounter(t, p, o))
		t.Fatalf("want a new frozen pose to start the ladder again at the witness press: %+v", d.Output["task"])
	}
}

// Grommash, review of 979: a relog restarts the session's monotonic clock but
// the relog record survives it. Here the clock runs 1e9 ms ahead until the
// first relog, then restarts low while the wall clock keeps advancing 5 s per
// decision; the body stays frozen and must relog again after the 120 s
// spacing (main deferred it for the old session's age).
func TestPoseLadderSpacesRelogsOnTheWallClock(t *testing.T) {
	source := strings.Replace(readEncounterBundle(t), "local function decide(frame)",
		"local test_unix,test_shift=0,1e9\nlocal function decide(frame)\n"+
			"if frame.input and frame.input.kind==\"self_relog\" then test_shift=0 end\n"+
			"if frame.clock then test_unix=test_unix+5000\n"+
			"if frame.clock.unixMs then frame.clock.unixMs=frame.clock.unixMs+test_unix end\n"+
			"if frame.clock.monotonicMs then frame.clock.monotonicMs=frame.clock.monotonicMs+test_shift end end", 1)
	p, o := ladderPolicy(t, false, source)
	run := climbLadder(t, p, o, 600, func(n int) bool { relogCompleted(t, p); return n < 2 })
	// Main: one relog, then relog_deferred_interval on every later climb.
	if len(run.relogs) != 2 {
		t.Fatalf("want a second relog after the wall-clock spacing: relogs=%d deferrals=%v", len(run.relogs), run.deferrals)
	}
}

// An older checkpoint records only a count and the most recent wall time.
// Upgrading it at the cap must neither allow an immediate relog nor lock the
// character out of the recovery rung forever.
func TestPoseLadderLegacyCapExpires(t *testing.T) {
	source := strings.Replace(readEncounterBundle(t), "local function relog_blocked(ob,gapMs)",
		"local function relog_blocked(ob,gapMs)\n"+
			"if not state.poseRelogs then state.poseRelogs={selfGuid=ob.selfGuid,count=3};state.relogAtUnixMs=state.clockUnixMs end", 1)
	source = strings.Replace(source, "local function decide(frame)",
		"local test_unix=0\nlocal function decide(frame)\ntest_unix=test_unix+5000\n"+
			"if frame.clock and frame.clock.unixMs then frame.clock.unixMs=frame.clock.unixMs+test_unix end", 1)
	p, o := ladderPolicy(t, false, source)
	run := climbLadder(t, p, o, 600, func(int) bool { return false })
	if run.deferrals["relog_limit_reached"] == 0 || len(run.relogs) != 1 {
		t.Fatalf("legacy cap must hold and then expire: deferrals=%v relogs=%v", run.deferrals, run.relogs)
	}
}

func TestSingleMeasuredStride(t *testing.T) {
	for _, mode := range []string{"land", "unchanged", "new_owner", "new_pose", "unknown", "combat", "same_write", "lost_host", "slope", "different_floor", "drop", "rise"} {
		t.Run(mode, func(t *testing.T) {
			p, o := regainFloorPolicy(t)
			o.HostOwned, o.HostRequested = proto.Bool(true), proto.Bool(true)
			o.Navigation.Independent = true
			self := o.Players["4"]
			self.CombatKnown = true
			o.Targets = nil
			self.WrittenPositionRevision = 10
			p.decide(observeSparseEncounter(t, p, o))
			delta := map[string]float64{"slope": -2.488, "different_floor": -2.488, "drop": -3.01, "rise": 1.01}[mode]
			waitTaskCommand(t, p, map[string]any{"id": "step-once", "task": "regain_floor",
				"toward":     map[string]any{"x": float64(self.X) + 1.4, "y": float64(self.Y), "z": float64(self.Z) + delta},
				"singleStep": map[string]any{"sessionId": fallbackSession, "selfGuid": "4", "visitId": "1", "mapId": float64(o.GetMapId()), "leaderGuid": "4", "groupGuid": fmt.Sprint(o.Party.Group.GroupGuid), "positionRevision": "11", "x": float64(self.X), "y": float64(self.Y), "z": float64(self.Z)}})
			want := 1
			switch mode {
			case "drop", "rise":
				want = 0
			case "new_owner":
				o.Party.Group.LeaderGuid = 3
				want = 0
			case "new_pose":
				self.PositionRevision++
				want = 0
			case "combat":
				self.InCombat = true
				want = 0
			case "lost_host":
				o.HostOwned = proto.Bool(false)
				want = 0
			}
			presses := 0
			arrived := false
			for i := 0; i < 25; i++ {
				d := p.decide(observeSparseEncounter(t, p, o))
				if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "move_body" {
					presses++
					duration, ok := a["durationMs"].(float64)
					if !ok || duration <= 0 || duration > 200 || d.Output["actionRequestId"] != "floor:step-once:1" || presses > want || a["jump"] != false || a["respectCreatureClearances"] != true {
						t.Fatalf("unexpected stride %+v request=%v task=%v", a, d.Output["actionRequestId"], taskStatus(t, d.Output))
					}
					if mode == "unknown" {
						settleRangedBody(t, p, d, behavior.ActionUnknown)
					} else {
						settleRangedBodyPhase(t, p, d, "body_input_written")
					}
					if mode == "slope" || mode == "different_floor" {
						self.X += 1.4
						self.PositionEstimated = true
						self.WrittenPositionRevision++
						if mode == "slope" {
							self.Z -= 2.791
						}
					}
					if mode == "land" || mode == "same_write" {
						self.X += 1.4
						self.PositionEstimated = true
						if mode == "land" {
							self.WrittenPositionRevision++
						}
					}
				}
				if task := taskStatus(t, d.Output); task != nil && task["reason"] == "arrived" {
					arrived = true
				}
			}
			if presses != want || arrived != (mode == "land" || mode == "slope") {
				t.Fatalf("steps %d arrival %t", presses, arrived)
			}
		})
	}
}
