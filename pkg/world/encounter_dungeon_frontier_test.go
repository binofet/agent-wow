package world

import (
	"context"
	"strings"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// With no per-instance scripts configured for the closer objective, a
// surviving registered encounter on another floor used to win every read.
func TestDungeonGoalRanksOutstandingObjectives(t *testing.T) {
	src := dungeonSource(t)
	for _, mode := range []string{"current", "generic", "reloaded", "not requested", "protected", "unattackable", "absent", "nearer scripted", "plain", "preference off", "ordinary clear", "dead"} {
		t.Run(mode, func(t *testing.T) {
			code := src
			if mode == "preference off" {
				code = strings.Replace(code, "frontier_prefer_objectives=true", "frontier_prefer_objectives=false", 1)
			}
			p, o := dungeonFixture(t, code)
			near := o.Targets[fallbackGUID(fallbackNPC)]
			near.Entry, near.X, near.Z = 5151, 90, -10
			far := proto.Clone(near).(*actionsv1.EncounterCreature)
			far.Guid, far.Entry, far.X, far.Z = fallbackNPC+1, 11488, 150, 42
			o.Targets[fallbackGUID(far.Guid)] = far
			order := dungeonOrder()
			order["completion"] = map[string]any{"kind": "observed_deaths", "creatureEntries": []any{5151, 11488}}
			want := near.Guid
			switch mode {
			case "generic":
				far.Entry = 14308
			case "not requested":
				near.Entry = 5152
				want = far.Guid
			case "protected":
				near.Protected = true
				want = far.Guid
			case "unattackable":
				near.Attackable = false
				want = far.Guid
			case "absent":
				near.Present = false
				want = far.Guid
			case "nearer scripted":
				far.X = 80
				near.X = 133
				want = far.Guid
			case "plain":
				far.Entry = 12345
				far.X, far.Z = 87, 10
			case "preference off":
				far.X, far.Z = 87, 10
				want = far.Guid
			case "ordinary clear":
				order = map[string]any{"task": "clear_area", "id": "ordinary", "spellId": 3018, "areaYards": 65, "maxAdvances": 2}
				want = far.Guid
			case "dead":
				near.Alive = proto.Bool(false)
				near.Health = 0
				want = far.Guid
			}
			waitTaskCommand(t, p, order)
			if mode == "reloaded" {
				o.Players["3"].X = 49
				p.decide(observeSparseEncounter(t, p, o))
				o.Players["3"].X = 12
				if _, err := p.host.Reload(context.Background(), code+"\n-- new revision", p.host.Status().Revision); err != nil {
					t.Fatal(err)
				}
			}
			d := p.decide(observeSparseEncounter(t, p, o))
			plan := planOf(t, d.Output)
			a, _ := d.Output["action"].(map[string]any)
			if plan["targetGuid"] != fallbackGUID(want) || a["capability"] != "instance_entry_status" {
				t.Fatalf("want fresh route status for %d got %v %v %v", want, plan["targetGuid"], plan["phase"], a["capability"])
			}
		})
	}
}

// The top of a ramp can be farther from the objective than the starting
// ledge. Reaching that turn earns a fresh route check, never a blind walk.
func TestDungeonGoalChecksTheFarSideOfARamp(t *testing.T) {
	src := dungeonSource(t)
	type spot = [3]float64
	a, b, c := spot{10, 10, 10}, spot{10, 90, 10}, spot{90, 10, -10}
	for _, tc := range []string{"down", "reloaded", "gather", "no_safe_firing_point", "no_floor_firing_point", "no_firing_point_worked", "pack_control_not_observed", "changed refusal", "refreshed", "protected", "uncertain", "replaced party", "combat", "inferred peer", "batched inference", "batched separation", "another cut", "wrong start", "edge", "unrelated blocker", "inferred", "stale pose", "unknown read"} {
		t.Run(tc, func(t *testing.T) {
			code := src
			// Reconstruct only the prior pull failure, retaining the normal
			// frontier, status, travel, receipt and regroup paths.
			if tc == "no_floor_firing_point" || tc == "no_safe_firing_point" || tc == "no_firing_point_worked" || tc == "pack_control_not_observed" || tc == "changed refusal" {
				prior := "plan.skipped[next(obs.targets)]='" + tc + "'"
				if tc == "changed refusal" {
					prior = "plan.skipped[next(obs.targets)]=plan.child==nil and 'no_safe_firing_point' or 'no_firing_point_worked'"
				}
				const mark = "    local planned=plan_step(plan,obs,frame,sequence,in_combat,can_act and not view.action)"
				code = strings.Replace(code, mark, prior+"\n"+mark, 1)
				if code == src {
					t.Fatal("missing prior refusal fixture")
				}
			}
			p, o := dungeonFixture(t, code)
			mob := o.Targets[fallbackGUID(fallbackNPC)]
			mob.X, mob.Y, mob.Z, mob.Entry = 90, 10, -10, 11496
			waitTaskCommand(t, p, dungeonOrder())
			tick := func() behavior.Decision { return p.decide(observeSparseEncounter(t, p, o)) }
			d := tick()
			receipt := func(cap string, r map[string]any) {
				t.Helper()
				act, _ := d.Output["action"].(map[string]any)
				if act["capability"] != cap {
					t.Fatalf("want %s, got %v in %v", cap, act["capability"], planOf(t, d.Output)["phase"])
				}
				rangedReadReceipt(t, p, d, r, behavior.ActionConfirmed)
				d = tick()
			}
			status := func() { t.Helper(); receipt("instance_entry_status", rangedStatusReply(o)) }
			route := func(from, to spot, complete bool) map[string]any {
				points, length := routePoints(from, to)
				r := rangedLegReply(o, [][3]float32{{float32(to[0]), float32(to[1]), float32(to[2])}})
				r["plannedPoints"], r["pathLength"], r["pointCount"] = points, length, float64(len(points))
				r["goalReached"], r["guidanceStatus"] = complete, "complete_corridor"
				return r
			}
			status()
			receipt("plan_route_leg", route(a, b, false))
			if planOf(t, d.Output)["phase"] != "advancing_anchor" {
				t.Fatal("no approach", planOf(t, d.Output)["phase"])
			}
			d = tick()
			status()
			lease := rangedStatusReply(o)
			lease["interactionOwner"], lease["interactionLeaseRemainingMs"] = "exploration", "30000"
			receipt("acquire_idle_interaction", map[string]any{"token": "test-token", "state": lease})
			receipt("plan_route_leg", route(a, b, true))
			if d.Output["action"].(map[string]any)["capability"] != "travel_to" {
				t.Fatal("walk did not commit")
			}
			id, err := p.host.ReserveAction(d)
			if err != nil {
				t.Fatal(err)
			}
			if tc == "uncertain" {
				settleReservedSignal(t, p, d, id, behavior.ActionUnknown)
			} else {
				_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionConfirmed, Payload: map[string]any{"capability": "travel_to", "transport_written": true, "result": map[string]any{"sessionId": fallbackSession, "selfGuid": "4", "reason": "exploration_within_distance"}}}})
				if err != nil {
					t.Fatal(err)
				}
			}
			for g, q := range o.Players {
				if g == "3" && tc == "gather" {
					continue
				}
				q.Y = 90
				q.PositionRevision++
			}
			o.Players["4"].PositionEstimated = true
			o.Players["4"].WrittenPositionRevision++
			if tc == "inferred" {
				o.Players["4"].PositionInferred = true
			}
			d = tick()
			if tc == "uncertain" && d.Output["action"] == nil {
				d = tick()
			}
			if d.Output["action"] != nil {
				status()
			}
			if tc == "reloaded" {
				if _, err := p.host.Reload(context.Background(), src+"\n-- turn", p.host.Status().Revision); err != nil {
					t.Fatal(err)
				}
			}
			if tc == "combat" {
				o.Players["3"].InCombat = true
				observeSparseEncounter(t, p, o)
				o.Players["3"].InCombat = false
			}
			if tc == "inferred peer" {
				o.Players["3"].PositionInferred = true
			}
			if tc == "protected" {
				mob.Protected = true
			}
			if tc == "refreshed" {
				mob.PositionRevision++
			}
			if tc == "replaced party" {
				o.Party.Group.GroupGuid++
			}
			d = tick()
			if tc == "gather" {
				if planHistoryHas(planOf(t, d.Output), "floor_continuation", "") {
					t.Fatal("left before regroup")
				}
				o.Players["3"].Y = 90
				o.Players["3"].PositionRevision++
				d = tick()
			}
			pl := planOf(t, d.Output)
			probe := planHistoryHas(pl, "floor_continuation", "")
			switch tc {
			case "pack_control_not_observed", "changed refusal", "uncertain", "replaced party", "protected", "combat", "refreshed", "inferred", "inferred peer":
				if probe {
					t.Fatal("interrupted leg earned a continuation")
				}
				return
			}
			if !probe {
				t.Fatalf("lost objective after turn, phase=%v advances=%v", pl["phase"], pl["advances"])
			}
			status()
			r := route(b, c, true)
			switch tc {
			case "batched inference", "batched separation":
				rangedReadReceipt(t, p, d, r, behavior.ActionConfirmed)
				if tc == "batched inference" {
					o.Players["3"].PositionInferred = true
				} else {
					o.Players["3"].Y = 10
				}
				observeSparseEncounter(t, p, o)
				o.Players["3"].PositionInferred = false
				o.Players["3"].Y = 90
			case "another cut":
				r["goalReached"] = false
			case "wrong start":
				r["serverPositionRevision"] = "999"
			case "edge":
				r["unwalkedEdge"] = map[string]any{"rise": 3.}
			case "stale pose":
				o.Players["4"].WrittenPositionRevision++
			case "unrelated blocker":
				other := proto.Clone(mob).(*actionsv1.EncounterCreature)
				other.Guid++
				other.Entry = 4000
				other.X, other.Y, other.Z = 47, 53, 1
				o.Targets[fallbackGUID(other.Guid)] = other
			case "unknown read":
				rangedReadReceipt(t, p, d, nil, behavior.ActionUnknown)
				d = tick()
				if d.Output["action"] != nil || planOf(t, d.Output)["advanceTo"] != nil {
					t.Fatal("repeated unknown read")
				}
				return
			}
			if strings.HasPrefix(tc, "batched ") {
				d = tick()
			} else {
				receipt("plan_route_leg", r)
			}
			pl = planOf(t, d.Output)
			to, _ := pl["advanceTo"].(map[string]any)
			switch tc {
			case "down", "reloaded", "gather", "no_safe_firing_point", "no_floor_firing_point", "no_firing_point_worked":
				if to == nil || pl["phase"] != "advancing_anchor" || to["z"].(float64) > -4 || to["x"].(float64) >= 90 || pl["advances"] != 1. {
					t.Fatal("want checked walk to the edge of the lower floor", pl["phase"], to, pl["advances"])
				}
			default:
				if to != nil || d.Output["action"] != nil {
					t.Fatal("accepted unsafe or stale route", pl["phase"], to)
				}
			}
		})
	}
}
