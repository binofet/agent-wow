package world

import (
	"context"
	"strings"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// Khadgar, DMW 17 Dec 01:52-02:03: eleven minutes with no pull. The tank
// stood off the ground mesh, so every route read, floor survey and
// clearance-checked step was refused ("start: sample is outside ground
// polygon"), plan after plan. A hand-sent jumping step toward the party put
// him back on the mesh. Here every read and step from the tank's pose is
// refused; the ladder must send that jumping step itself, toward a teammate,
// and no more than offmesh_steps (3) times at one pose.
func TestNeverStopStepsOffTheMeshTowardATeammate(t *testing.T) {
	jumps, caps, rung := offmeshRun(t, "complete recovery corridor: start: sample is outside ground polygon", false)
	// Grommash, review of 975: never_stop's caller reports plan.ladder.rung
	// for a started child; the off-mesh step must set it (else a fault).
	if !rung {
		t.Fatalf("want plan.ladder to report the offmesh_step rung")
	}
	if jumps == 0 {
		t.Fatalf("want a jumping off-mesh step once reads are refused from this pose: %v", caps)
	}
	if jumps > 3 {
		t.Fatalf("want at most offmesh_steps jumping tasks at one pose, got %d steps", jumps)
	}
}

// Grommash, review of 975: only the start-ground refusal is evidence. The
// same refusals for an off-mesh destination send no jumping step.
func TestNeverStopDoesNotJumpForADestinationRefusal(t *testing.T) {
	if jumps, caps, _ := offmeshRun(t, "complete recovery corridor: destination: sample is outside ground polygon", false); jumps != 0 {
		t.Fatalf("want no off-mesh step for destination refusals, got %d: %v", jumps, caps)
	}
}

func TestOffmeshLadderChildDeadline(t *testing.T) {
	offmeshRun(t, "start: no nearby ground polygon", true)
}

func refuseOffmeshAction(t *testing.T, p *fallbackPolicyTest, d behavior.Decision, errText string) {
	t.Helper()
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	a := d.Output["action"].(map[string]any)
	_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionFailed,
		Payload: map[string]any{"capability": a["capability"], "policy_request_id": d.Output["actionRequestId"], "transport_written": false,
			"error": errText}}})
	if err != nil {
		t.Fatal(err)
	}
}

// A ranged child's route error must reach the plan after its movement
// lease is released. The generic end reason alone cannot identify the mesh.
func TestOffmeshRangedPullRouteErrorReachesLeaderPlan(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Players["3"].X = 12
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.X, npc.Y = 55, 10
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "party_pull", "id": "om", "targetGuid": fallbackGUID(fallbackNPC),
		"spellId": 3018, "settleMs": 0, "markIcon": 0})
	settleSurvey(t, p, pullAction(t, p, o, "ground_layers"), anchorFloor)
	clearSight(t, p, o)
	settleSignal(t, p, pullAction(t, p, o, "send_party_message"), behavior.ActionSettledUnverified)
	p.decide(observeSparseEncounter(t, p, o)) // Start the ranged child.
	const owner = "task:om-1-1"
	settleWaitOwnership(t, p, pullAction(t, p, o, "movement_owner"), behavior.ActionConfirmed, "acquire", owner, "route-token")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: owner, RemainingMs: 3000}
	rangedReadReceipt(t, p, pullAction(t, p, o, "instance_entry_status"), rangedStatusReply(o), behavior.ActionConfirmed)
	const routeError = "start: sample is outside ground polygon"
	refuseOffmeshAction(t, p, pullAction(t, p, o, "plan_route_leg"), routeError)
	settleWaitOwnership(t, p, pullAction(t, p, o, "movement_owner"), behavior.ActionConfirmed, "release", owner, "")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
	plan := planOf(t, p.decide(observeSparseEncounter(t, p, o)).Output)
	history, _ := plan["history"].([]any)
	for _, row := range history {
		note, _ := row.(map[string]any)
		if note["event"] == "pull_child_ended" && note["reason"] == "route_read_refused" && note["routeError"] == routeError {
			return
		}
	}
	t.Fatalf("missing ranged pull route refusal in plan history: %+v", history)
}

// This step is queued before the last patrol observation. The southbound
// leg at x=50 ends at y=10, 40 yards from the body. Its 33-yard zone covers
// the end of the 7.7-yard jump envelope, beyond both the 4-yard goal and
// the distance covered during the 500 ms button press.
func TestOffmeshJumpRechecksReachableLanding(t *testing.T) {
	for _, tc := range []struct {
		name    string
		y, z    float32
		blocked bool
	}{
		{"enters during queue", 70, 10, true},
		{"still short of lane", 90, 10, false},
		{"other floor", 70, 40, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, o := newFallbackPolicyTest(t, ""), leaderPlanObservation()
			o.Players["4"].GroundRunSpeed = proto.Float32(7)
			o.Targets[fallbackGUID(fallbackNPC)].X = 110
			c := addPatrol(o, 50, 150)
			c.Z = tc.z
			walkPatrol(t, p, o, c, 50, 150, 135, 120, 105, 90)
			waitTaskCommand(t, p, map[string]any{"task": "regain_floor", "id": "hop", "offmesh": true,
				"toward": map[string]any{"x": 14, "y": 10, "z": 10}})
			c.Y = tc.y
			out := p.decide(observeSparseEncounter(t, p, o)).Output
			a, _ := out["action"].(map[string]any)
			if !tc.blocked {
				if a["capability"] != "move_body" || a["jump"] != true {
					t.Fatalf("missing safe jump: %+v", out)
				}
				return
			}
			if a != nil {
				t.Fatalf("jump into projected patrol: %+v", a)
			}
			out = p.decide(observeSparseEncounter(t, p, o)).Output
			if out["action"] != nil || lastTask(t, out)["reason"] != "offmesh_path_unsafe" {
				t.Fatalf("expected unsafe child to finish without a press: %+v", out)
			}
		})
	}
}

// A witnessed step leaves the body several yards from the teammate. The
// escape must return control to the plan instead of chasing the teammate.
func TestOffmeshStepStopsAfterOneObservedJump(t *testing.T) {
	p, o := newFallbackPolicyTest(t, ""), leaderPlanObservation()
	self := o.Players["4"]
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "regain_floor", "id": "hop", "offmesh": true,
		"toward": map[string]any{"x": 10, "y": 21, "z": 10}})
	jumped := false
	for i := 0; i < 12; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		task, _ := d.Output["task"].(map[string]any)
		if jumped && (task["id"] != "hop" || task["phase"] == "complete") {
			return
		}
		a, _ := d.Output["action"].(map[string]any)
		if a == nil {
			continue
		}
		if a["capability"] == "move_body" {
			if jumped || a["jump"] != true {
				t.Fatalf("want one escape jump, got %+v", a)
			}
			jumped = true
			self.Y += 3.5
			self.PositionRevision++
		}
		settleSignal(t, p, d, behavior.ActionSettledUnverified)
	}
	t.Fatalf("off-mesh child did not complete after one jump, jumped=%v", jumped)
}

// Refuse the reads, and either refuse the step or hold it pending to
// exercise the plan's deadline independently of its outcome.
func offmeshRun(t *testing.T, errText string, pending bool) (int, []any, bool) {
	t.Helper()
	src := strings.Replace(rangedRouteSource(t, ""), "local function decide(frame)",
		"local test_skew=0\nlocal function decide(frame)\ntest_skew=test_skew+4000\n"+
			"if frame.clock and frame.clock.monotonicMs then frame.clock.monotonicMs=frame.clock.monotonicMs+test_skew end", 1)
	// As in TestNeverStopStepRungDoesNotRepeatForever: the plan keeps
	// waiting instead of ending, so its ladder is what acts (live, each plan
	// ran 1.5-2 min, past ladder_start_ms).
	src = strings.Replace(src, "        if not target then plan_end(plan,reason);return end",
		"        if not target then return wait(reason) end", 1)
	src = strings.Replace(src, "history=12,", "history=400,", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.X, npc.Y = 45, 10
	mate, self := o.Players["3"], o.Players["4"]
	mate.X, mate.Y, mate.Z = self.X, self.Y+8, self.Z // a teammate 8 yd north of the tank
	if !pending {
		// A closer bystander is not a teammate.
		stranger := fallbackPlayer(9)
		stranger.PositionKnown, stranger.X, stranger.Y, stranger.Z = true, self.X+4, self.Y, self.Z
		o.Players["9"] = stranger
		// A nearer teammate is to the west, but a 3.5-yard jump
		// that way would enter a hostile's clearance.
		member := proto.CloneOf(o.Party.Group.Members[1])
		member.Guid = 8
		o.Party.Group.Members = append(o.Party.Group.Members, member)
		west := fallbackPlayer(8)
		west.PositionKnown, west.X, west.Y, west.Z = true, self.X-6, self.Y, self.Z
		o.Players["8"] = west
		addFallbackTarget(o, 999, 0, 1000)
		hazard := o.Targets["999"]
		hazard.X, hazard.Y, hazard.Z = self.X-24, self.Y, self.Z
		hazard.FactionTemplateHostileToSelf, hazard.Attackable = proto.Bool(true), false
	}
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "om", "spellId": 3018, "settleMs": 0, "markIcon": 0, "maxAdvances": 0})
	jumps, rung := 0, false
	var caps []any
	for i := 0; i < 150; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		if tk, _ := d.Output["task"].(map[string]any); tk != nil {
			if pl, _ := tk["plan"].(map[string]any); pl != nil {
				if l, _ := pl["ladder"].(map[string]any); l != nil && l["rung"] == "offmesh_step" {
					rung = true
				}
				if pending && jumps == 1 {
					history, _ := pl["history"].([]any)
					for _, row := range history {
						note, _ := row.(map[string]any)
						child, _ := note["child"].(string)
						if note["event"] == "ladder_child_deadline" && strings.HasPrefix(child, "om-o") {
							if ms, _ := note["ms"].(float64); ms < 30000 || ms > 34000 {
								t.Fatalf("off-mesh step timeout %v ms, want 30 s plus at most one tick", ms)
							}
							return jumps, caps, rung
						}
					}
				}
			}
		}
		a, _ := d.Output["action"].(map[string]any)
		if a == nil {
			continue
		}
		caps = append(caps, a["capability"])
		switch a["capability"] {
		case "send_party_message", "set_raid_mark":
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		case "instance_entry_status":
			rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
		case "move_body":
			if a["jump"] == true && a["respectCreatureClearances"] == nil {
				jumps++
				// Toward the teammate, north (the tank faces east: bearing ~ +pi/2).
				if b, _ := a["bearingRadians"].(float64); b < 1.2 || b > 1.9 {
					t.Fatalf("want the step toward the teammate to the north: %v", a)
				}
				if pending {
					if _, err := p.host.ReserveAction(d); err != nil {
						t.Fatal(err)
					}
					continue
				}
			}
			refuseOffmeshAction(t, p, d, errText)
		default:
			refuseOffmeshAction(t, p, d, errText)
		}
	}
	if pending {
		t.Fatalf("missing ladder deadline for pending off-mesh jump, jumps=%d", jumps)
	}
	return jumps, caps, rung
}
