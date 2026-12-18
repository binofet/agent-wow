package world

import (
	"context"
	"strings"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
)

type flankRun struct {
	flanked     map[string]any // the anchor_flanked note, nil if none
	pulled      bool           // a pull was planned
	trail       []string
	routes      [][3]float64
	heldUnknown bool
	interrupted bool
}

// runFlank drives a clear_area whose only target (55,10) has no firing point
// on floor from the anchor (10,10). Each decision is 4 s later, so the
// never-stop ladder climbs at its real pace with decisions between rungs.
// No body pull and no return to an earlier anchor: the flank alone. ladder
// keeps the plan alive with every target skipped (live it advanced back and
// forth) and turns off the end-of-plan flank, so the ladder's rung acts.
func runFlank(t *testing.T, ladder bool, floor func(x, y float64) []any,
	setup func(p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse)) flankRun {
	t.Helper()
	return runFlankCase(t, ladder, floor, setup, "")
}

func runFlankCase(t *testing.T, ladder bool, floor func(x, y float64) []any,
	setup func(p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse), mode string) flankRun {
	t.Helper()
	src := strings.Replace(rangedRouteSource(t, ""), "local function decide(frame)",
		"local test_skew=0\nlocal function decide(frame)\ntest_skew=test_skew+4000\n"+
			"if frame.clock and frame.clock.monotonicMs then frame.clock.monotonicMs=frame.clock.monotonicMs+test_skew end", 1)
	src = strings.Replace(src, "body_pull_reasons={", "body_pull_reasons={},unused_body_pull_reasons={", 1)
	src = strings.Replace(src, `if not target and reason=="no_observed_target_in_area" and not plan.anchorBack then`,
		`if not target and reason=="no_observed_target_in_area" and false then`, 1)
	if ladder {
		src = strings.Replace(src, "        if not target then plan_end(plan,reason);return end",
			"        if not target then return wait(reason) end", 1)
		src = strings.Replace(src, "start_flank(plan,obs,true) then", "false then", 1)
	}
	if mode == "unreserved" {
		// A higher-priority action preempts the route before commit.
		const commit = "if transient_tasks and task_view and task_view.action==out.action then"
		src = strings.Replace(src, commit, `if not state.testPreempted and out.action and out.action.capability=="plan_route_leg" then
                state.testPreempted=true;out.action=nil;out.testPreempted=true
            end
            `+commit, 1)
	}
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.Entry = 4242
	npc.X, npc.Y = 55, 10
	if setup != nil {
		setup(p, o)
	}
	p.decide(observeSparseEncounter(t, p, o)) // own stopped anchor witness
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "fl", "spellId": 3018, "settleMs": 0, "markIcon": 0, "maxAdvances": 0})
	o.Players["3"].X = 12
	var run flankRun
	for i := 0; i < 100 && !run.pulled; i++ {
		d, err := p.host.Decide(context.Background(), map[string]any{"kind": "encounter", "observationSequence": observeSparseEncounter(t, p, o)})
		if err != nil {
			st := p.host.Status()
			t.Fatalf("tick %d: %v fault=%s", i, err, st.Fault)
		}
		if d.Output["testPreempted"] == true {
			run.interrupted = true
			waitTaskCommand(t, p, map[string]any{"task": "cancel_plan", "id": "fl"})
			continue
		}
		if a, _ := d.Output["action"].(map[string]any); a != nil {
			switch a["capability"] {
			case "ground_layers":
				settleSurvey(t, p, d, floor)
				continue
			case "line_of_sight":
				settleSight(t, p, d, func(int) bool { return false })
				continue
			case "instance_entry_status":
				// A flank starts from the current stopped body.
				rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
				switch mode {
				case "leader":
					run.interrupted = true
					o.Party.Group.LeaderGuid = 3
				case "unknown party":
					run.interrupted = true
					o.Party.Group.Known = false
				case "owner pause":
					run.interrupted = true
					waitTaskCommand(t, p, map[string]any{"task": "wait_here", "id": "hold"})
					waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": "hold"})
				}
				continue
			case "plan_route_leg":
				goal := [3]float64{a["x"].(float64), a["y"].(float64), a["z"].(float64)}
				run.routes = append(run.routes, goal)
				if mode == "all refused" || (mode == "refused" || mode == "alternate lost position") && len(run.routes) == 1 {
					id, err := host.ReserveAction(d)
					if err != nil {
						t.Fatal(err)
					}
					if _, err = host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
						SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionFailed,
						Payload: map[string]any{"capability": "plan_route_leg", "policy_request_id": d.Output["actionRequestId"], "error": "complete recovery corridor: navigation guidance unavailable (status=0x40000040 nodes=2422/8579 polygons=1/512)"}}}); err != nil {
						t.Fatal(err)
					}
					continue
				}
				if mode == "unknown" {
					rangedReadReceipt(t, p, d, nil, behavior.ActionUnknown)
					continue
				}
				m := o.Players["4"]
				start := [3]float64{float64(m.X), float64(m.Y), float64(m.Z)}
				corners := [][3]float64{start, goal}
				if mode == "patrol bend" {
					corners = [][3]float64{start, {10, -35, 10}, {goal[0], -35, 10}, goal}
				}
				if mode == "unsafe bend" {
					corners = [][3]float64{start, {55, 10, 10}, goal}
				}
				pts, length := routePoints(corners...)
				pts[len(pts)-1] = map[string]any{"x": goal[0], "y": goal[1], "z": goal[2]}
				res := rangedLegReply(o, [][3]float32{{m.X, m.Y, m.Z}, {float32(goal[0]), float32(goal[1]), float32(goal[2])}})
				end := res["endpoint"].(map[string]any)
				end["x"], end["y"], end["z"] = goal[0], goal[1], goal[2]
				res["pointCount"], res["plannedPoints"], res["pathLength"], res["guidanceStatus"] = len(pts), pts, length, "complete_corridor"
				switch mode {
				case "partial":
					res["guidanceStatus"] = "partial_corridor"
					res["goalReached"] = false
				case "unwalked":
					res["unwalkedEdge"] = map[string]any{"kind": "jump"}
				case "stale":
					m.PositionRevision++
				case "target lost position", "alternate lost position":
					npc.PositionKnown = false
				case "target left map":
					otherMap := npc.GetMapId() + 1
					npc.MapId = &otherMap
				case "target receded":
					npc.X += 60
				case "target changed floor":
					npc.Z += 40
				case "uncertain neighbor":
					c := addPatrol(o, float32(goal[0]), float32(goal[1]))
					c.Z = float32(goal[2])
					c.FactionTemplateHostileToSelf, c.Attackable = nil, false
				case "new group":
					o.Party.Group.GroupGuid++
				case "member away":
					o.Players["3"].X += 100
				case "fight":
					o.Players["3"].CombatKnown, o.Players["3"].InCombat = true, true
				}
				rangedReadReceipt(t, p, d, res, behavior.ActionConfirmed)
				if mode == "cancel" {
					waitTaskCommand(t, p, map[string]any{"task": "cancel_plan", "id": "fl"})
				}
				continue
			case "walkable_points":
				// The step rung finds no walkable point here.
				settleFlightpointDecision(t, p, d, behavior.ActionConfirmed, map[string]any{"points": []any{}})
				continue
			case "send_party_message", "set_raid_mark":
				settleSignal(t, p, d, behavior.ActionSettledUnverified)
			}
		}
		task, _ := d.Output["task"].(map[string]any)
		plan, _ := task["plan"].(map[string]any)
		if task != nil {
			run.trail = append(run.trail, asString(task["kind"])+":"+asString(task["phase"]))
		}
		history, _ := plan["history"].([]any)
		for _, h := range history {
			m, _ := h.(map[string]any)
			if m["event"] == "anchor_flanked" && run.flanked == nil {
				run.flanked = m
				// The party walks to the new anchor.
				to := m["to"].(map[string]any)
				for _, g := range []string{"4", "3"} {
					pl := o.Players[g]
					pl.X, pl.Y, pl.Z = float32(to["x"].(float64)), float32(to["y"].(float64)), float32(to["z"].(float64))
					pl.PositionRevision++
				}
			}
			if m["event"] == "pull_planned" {
				run.pulled = true
			}
		}
	}
	if mode == "unknown" {
		for _, a := range host.Outstanding() {
			if a.Outcome == behavior.ActionUnknown {
				run.heldUnknown = true
			}
		}
	}
	return run
}

// Walkable floor at the anchor and beside the target, 18 yd or more off the
// line from the anchor: from the anchor (10,10) no surveyed column in reach
// of the target stands on floor; from a flank one does.
func flankFloor(height float64) func(x, y float64) []any {
	return func(x, y float64) []any {
		if (x-10)*(x-10)+(y-10)*(y-10) <= 8*8 {
			return []any{float64(10)}
		}
		if x >= 40 && (y >= 28 || y <= -12) {
			return []any{height}
		}
		return []any{}
	}
}

// Khadgar, DMW 16 Dec 20:57-21:07: ten minutes with no fight. The never-stop
// ladder's retry rung cleared the skips, the same survey from the same anchor
// skipped the same targets again, and step and intercept changed nothing. A
// target skipped again after a retry moves the anchor to its flank, so the
// survey and firing points are judged from somewhere else.
func TestNeverStopFlankMovesTheAnchorAfterTheSameSkips(t *testing.T) {
	run := runFlank(t, true, flankFloor(10), nil)
	if run.flanked == nil {
		t.Fatalf("want the anchor moved to the target's flank after the same skips: %v", run.trail)
	}
	if !run.pulled {
		t.Fatalf("want a firing point from the flank: %v", run.trail)
	}
}

// Khadgar, review of 961: a flank point inside an observed patrol's path is
// not taken (the first candidate, south of the target, lies in this
// patrol's path along y=-28; the north flank is clear).
func TestNeverStopFlankKeepsOutOfAPatrolsPath(t *testing.T) {
	run := runFlank(t, true, flankFloor(10), func(p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse) {
		c := addPatrol(o, 20, -28)
		c.Attackable = false // walks its path; not a pull target here
		for x := float32(20); x <= 90; x += 3 {
			c.X = x
			p.decide(observeSparseEncounter(t, p, o))
		}
		for x := float32(90); x >= 20; x -= 3 {
			c.X = x
			p.decide(observeSparseEncounter(t, p, o))
		}
		c.X = 90
	})
	if run.flanked == nil {
		t.Fatalf("want a flank clear of the patrol: %v", run.trail)
	}
	to := run.flanked["to"].(map[string]any)
	if y := to["y"].(float64); y < 10 {
		t.Fatalf("want the north flank, out of the patrol's path along y=-28: %v", to)
	}
}

// Khadgar, review of 961: a plan whose targets are all skipped flanks the
// nearest one before it ends, and the flank anchor stands on the surveyed
// floor (12), not at the old anchor's height (10).
func TestPlanWithEveryTargetSkippedFlanksOnSurveyedFloor(t *testing.T) {
	run := runFlank(t, false, flankFloor(12), nil)
	if run.flanked == nil {
		t.Fatalf("want a flank before the plan ends: %v", run.trail)
	}
	to := run.flanked["to"].(map[string]any)
	if z := to["z"].(float64); z != 12 {
		t.Fatalf("want the flank on the surveyed floor height 12: %v", to)
	}
	if !run.pulled {
		t.Fatalf("want a firing point from the flank: %v", run.trail)
	}
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

// In West-04 a clear-looking flank 2.37 yards above the nearby floor
// was made home. Its only corridor was refused three times, ending the
// entire plan. A second surveyed flank is useful only with its own proof.
func TestFlankRequiresACompleteSafeRoute(t *testing.T) {
	for _, mode := range []string{"refused", "all refused", "partial", "unwalked", "unsafe bend", "stale", "fight", "unknown", "cancel",
		"target lost position", "alternate lost position", "target left map", "target receded", "target changed floor", "uncertain neighbor", "new group", "member away"} {
		t.Run(mode, func(t *testing.T) {
			run := runFlankCase(t, false, flankFloor(12.37), nil, mode)
			if len(run.routes) == 0 || len(run.routes) > 2 {
				t.Fatalf("flank made %d route reads, chosen %v", len(run.routes), run.flanked)
			}
			if mode == "refused" {
				if len(run.routes) != 2 || run.routes[0] == run.routes[1] || run.flanked == nil || !run.pulled {
					t.Fatalf("expected a distinct verified alternate and a fresh shot search, got %v, %v", run.routes, run.flanked)
				}
				q := run.flanked["to"].(map[string]any)
				if q["x"] != run.routes[1][0] || q["y"] != run.routes[1][1] || q["z"] != run.routes[1][2] {
					t.Fatal("wrong flank", q)
				}
				return
			}
			if run.flanked != nil || run.pulled {
				t.Fatalf("failed preflight changed the anchor: %v", run.flanked)
			}
			if mode == "alternate lost position" && len(run.routes) != 2 {
				t.Fatal("alternate was never read", run.routes)
			}
			if mode == "unknown" && (!run.heldUnknown || len(run.routes) != 1) {
				t.Fatalf("lost or replayed uncertain read: %#v", run)
			}
		})
	}
}

func TestFlankDropsAnInterruptedRouteProposal(t *testing.T) {
	for _, mode := range []string{"leader", "unknown party", "owner pause", "unreserved"} {
		t.Run(mode, func(t *testing.T) {
			run := runFlankCase(t, false, flankFloor(12.37), nil, mode)
			if !run.interrupted || len(run.routes) != 0 || run.flanked != nil || run.pulled {
				t.Fatalf("interrupted=%v, routes=%v, flank=%v", run.interrupted, run.routes, run.flanked)
			}
		})
	}
}

// The two endpoints are safe. An unseen patrol close to the bend must
// still rule out the whole flank, even when no live units are nearby.
func TestFlankChecksPatrolSamplesAtTheBend(t *testing.T) {
	for _, tc := range []struct {
		name string
		y    float32
		safe bool
	}{
		{"at bend", -55, false}, {"far outside", -90, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := runFlankCase(t, false, flankFloor(12.37), func(p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse) {
				c := addPatrol(o, 10, tc.y)
				c.Attackable = false
				walkPatrol(t, p, o, c, 10, tc.y-44, tc.y-32, tc.y-15, tc.y)
				delete(o.Targets, fallbackGUID(clearPatrolNPC))
			}, "patrol bend")
			if len(run.routes) != 1 || (run.flanked != nil) != tc.safe {
				t.Fatalf("patrol at y=%v, routes=%v, landing=%v", tc.y, run.routes, run.flanked)
			}
		})
	}
}
