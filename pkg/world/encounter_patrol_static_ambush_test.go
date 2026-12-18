package world

import (
	"context"
	"strings"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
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

// In DMW the idle clock read 326181 ms after a self-relog. The watchdog
// cancelled the first of five clear firing points before it saw the patrol.
// Model the observed departing patrol and a patrol walking the other way.
func TestSightedPatrolAfterIdleBudget(t *testing.T) {
	const entry = "local function decide(frame)\n"
	src := strings.Replace(rangedRouteSource(t, ""), entry, entry+"    frame.clock.monotonicMs=frame.input.testMs or 0\n", 1)
	for _, tc := range []struct {
		name  string
		start int
	}{
		{"closing", 326181}, {"departing", 326181}, {"covered", 326181}, {"unknown", 326181},
		{"changed direction", 326181}, {"budget edge", 59900}, {"already waiting", 44999},
		{"uncertain survey", 326181}, {"lost sight reply", 326181},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			host, err := behavior.NewSession(ctx, fallbackSession, src)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(host.Close)
			p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
			delete(o.Targets, fallbackGUID(fallbackNPC))
			o.Players["3"].X = 12
			o.Players["4"].GroundRunSpeed = proto.Float32(7)
			o.Spells["3018"].CastTimeMs = 1000
			c := addPatrol(o, 50, 70)
			walkPatrol(t, p, o, c, 50, patrolLoop()...)
			c.X, c.Y = 50, 10
			c.PositionRevision++
			waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "late", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 60, "maxAdvances": 0})
			tick := func(ms int, want string) behavior.Decision {
				t.Helper()
				d, err := host.Decide(ctx, map[string]any{"kind": "encounter", "observationSequence": observeSparseEncounter(t, p, o), "testMs": ms})
				if err != nil {
					t.Fatal(err)
				}
				a, _ := d.Output["action"].(map[string]any)
				got, _ := a["capability"].(string)
				if got != want {
					t.Fatalf("at %d want %q, got %q: %v", ms, want, got, d.Output["task"])
				}
				return d
			}
			settleSurvey(t, p, tick(0, "ground_layers"), anchorFloor)
			// Advance the clock once the planner has committed to this patrol.
			survey := tick(tc.start, "line_of_sight")
			if tc.name == "uncertain survey" {
				rangedReadReceipt(t, p, survey, nil, behavior.ActionUnknown)
			} else {
				settleSight(t, p, survey, allClear)
			}
			settleSignal(t, p, tick(tc.start, "send_party_message"), behavior.ActionSettledUnverified)
			tick(tc.start, "")
			path := func(end float32, age uint64) {
				c.PositionAgeMs = proto.Uint64(age)
				c.Trajectory = &worldv1.CreatureTrajectory{Known: true, DurationMs: 11758, AgeMs: age, DestinationKnown: true,
					DestinationX: end, DestinationY: 10, DestinationZ: 10, LinearPathKnown: true,
					LinearPath: []*worldv1.CreatureTrajectoryPoint{{X: 50, Y: 10, Z: 10}, {X: end, Y: 10, Z: 10}}}
			}
			stopped := 0
			deadline := func(ms int) {
				t.Helper()
				pl := planOf(t, tick(ms, "").Output)
				children := map[string]bool{}
				for _, raw := range pl["history"].([]any) {
					e := raw.(map[string]any)
					if e["event"] == "pull_child_watchdog" {
						children[e["child"].(string)] = true
					}
				}
				stopped++
				if len(children) != stopped || pl["idleSince"] != float64(0) {
					t.Fatalf("at %d want %d distinct timeouts on original idle clock: %v", ms, stopped, pl)
				}
			}
			if tc.name == "departing" {
				path(79, 9685)
				d := tick(tc.start, "")
				if task := d.Output["task"].(map[string]any); task["phase"] != "waiting_for_patrol_in_range" {
					t.Fatal(task)
				}
				deadline(tc.start + 1500)
				// Walking through the other four points cannot renew the
				// expired survey, even if the patrol has turned around.
				path(20, 100)
				deadline(tc.start + 1750)
				return
			}
			path(20, 100)
			if tc.name == "uncertain survey" {
				deadline(tc.start)
				return
			}
			read := tick(tc.start, "line_of_sight")
			if tc.name == "lost sight reply" {
				if _, err := host.ReserveAction(read); err != nil {
					t.Fatal(err)
				}
				tick(tc.start+1499, "")
				deadline(tc.start + 1500)
				return
			}
			if tc.name == "unknown" {
				rangedReadReceipt(t, p, read, nil, behavior.ActionUnknown)
				deadline(tc.start + 250)
				if pending := host.Outstanding(); len(pending) != 1 || pending[0].Outcome != behavior.ActionUnknown {
					t.Fatal("lost unknown sight", pending)
				}
				return
			}
			pairs := settleSight(t, p, read, func(int) bool { return tc.name == "covered" })
			if len(pairs) != 1 {
				t.Fatal("missing hit-point check", pairs)
			}
			switch tc.name {
			case "covered":
				deadline(tc.start + 250)
			case "changed direction":
				path(79, 100)
				tick(tc.start+250, "")
				deadline(tc.start + 1500)
			case "budget edge":
				deadline(60000)
				deadline(60250)
			case "already waiting":
				deadline(45000)
				// An early survey stays early on its next point, including
				// across a policy reload just after the original cutoff.
				if _, err := host.Reload(ctx, src+"\n-- next point", host.Status().Revision); err != nil {
					t.Fatal(err)
				}
				deadline(45250)
			case "closing":
				d := tick(tc.start+250, "movement_owner")
				owner := d.Output["action"].(map[string]any)["owner"].(string)
				settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "acquire", owner, "lease")
				o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: owner, RemainingMs: 3000}
				// After the short sight interval the normal route still has to be
				// observed and validated before a single step is issued.
				rangedReadReceipt(t, p, tick(tc.start+1500, "instance_entry_status"), rangedStatusReply(o), behavior.ActionConfirmed)
				route := tick(tc.start+1750, "plan_route_leg")
				x := d.Output["task"].(map[string]any)["firingPoint"].(map[string]any)["x"].(float64)
				rangedReadReceipt(t, p, route, rangedLegReply(o, straightRangedRoute(o, float32(x))), behavior.ActionConfirmed)
				move := tick(tc.start+2000, "move_body")
				settleRangedBody(t, p, move, behavior.ActionUnknown)
				tick(tc.start+2250, "")
				pending := host.Outstanding()
				if len(pending) != 1 {
					t.Fatal(pending)
				}
				if _, err := host.Reload(ctx, src+"\n-- reload", host.Status().Revision); err != nil {
					t.Fatal(err)
				}
				tick(tc.start+14999, "")
				deadline(tc.start + 15000)
				assertUnchangedPolicyUnknown(t, host, pending[0])
			}
		})
	}
}
