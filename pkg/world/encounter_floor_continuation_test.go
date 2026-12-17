package world

import (
	"context"
	"math"
	"strings"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// c1512 got closer to the third previously reached landing, then took
// rung 25 on arrival without looking for the descent. Replay the observed
// endpoints and elapsed times with synthetic, revision-bound corridors.
func TestClearContinuesAnImprovingFloorDetour(t *testing.T) {
	ctx := context.Background()
	type spot = [3]float64
	b, a := spot{121.42284, 477.3819, -4.400098}, spot{22.399998, 380.65823, -3.603746}
	mob := spot{-17.53, 563.13, -23.31}
	first, second := spot{46.13, 519.47, -23.31}, spot{45.41, 529.30, -23.31}
	goal, landing := spot{24.82674, 449.63846, -21.638779}, spot{24.72, 447.96, -20.70}
	const fn = "local function decide(frame)\n"
	src := strings.Replace(rangedRouteSource(t, ""), fn, fn+"    frame.clock.monotonicMs=frame.input.testMs\n", 1)
	for _, tc := range []string{
		"descent", "late blocker", "unknown travel", "refused", "unknown", "canceled", "replaced", "owner pause", "combat", "combat during read", "unanswered",
		"new aggro", "another partial", "no progress", "no arrival gain", "changed pose", "max advances", "canceled child",
		"unwalked edge", "wrong start", "changed written pose", "lead vanished", "no party", "interrupted prefix", "wrong visit",
	} {
		t.Run(tc, func(t *testing.T) {
			o := leaderPlanObservation()
			at := func(q spot) {
				for _, pl := range o.Players {
					pl.X, pl.Y, pl.Z = float32(q[0]), float32(q[1]), float32(q[2])
					pl.PositionRevision++
					pl.CombatKnown = true
				}
				o.Players["4"].WrittenPositionRevision++
			}
			at(b)
			n := o.Targets[fallbackGUID(fallbackNPC)]
			n.X, n.Y, n.Z = float32(mob[0]), float32(mob[1]), float32(mob[2])
			seed := newRangedRoutePolicy(t, "")
			seed.decide(observeSparseEncounter(t, seed, o))
			st, err := seed.host.State(ctx)
			if err != nil {
				t.Fatal(err)
			}
			task := st.Checkpoint["data"].(map[string]any)["tasks"].(map[string]any)["data"].(map[string]any)
			var pts []any
			for _, q := range []spot{first, second, goal, b, a, b, a, b} {
				pts = append(pts, map[string]any{"x": q[0], "y": q[1], "z": q[2]})
			}
			task["explored"].(map[string]any)["points"] = pts
			const idle = 2144489.
			now := 0.
			task["clockMs"] = now
			task["idle"] = map[string]any{"mapId": float64(o.GetMapId()), "since": -idle, "at": now, "idleMs": idle}
			task["ladder"] = map[string]any{"since": -idle, "at": now, "n": 24., "acts": map[string]any{"step": 1.}}
			host, err := behavior.NewSessionWithOptions(ctx, fallbackSession, src, behavior.SessionOptions{Restore: &behavior.SessionRestore{Checkpoint: st.Checkpoint, FromSessionID: fallbackSession}})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(host.Close)
			p := &fallbackPolicyTest{t: t, host: host}
			tick := func() behavior.Decision {
				t.Helper()
				d, err := host.Decide(ctx, map[string]any{"kind": "encounter", "observationSequence": observeSparseEncounter(t, p, o), "testMs": now})
				if err != nil {
					t.Fatal(err)
				}
				return d
			}
			tick()
			maxAdvances := 20
			if tc == "max advances" {
				maxAdvances = 1
			}
			waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "detour", "spellId": 3018, "markIcon": 0, "areaYards": 50, "maxAdvances": maxAdvances})
			d := tick()
			action := func(want string) map[string]any {
				t.Helper()
				r, _ := d.Output["action"].(map[string]any)
				if r["capability"] != want {
					t.Fatalf("want %s, got %v (plan %v)", want, r["capability"], planOf(t, d.Output)["phase"])
				}
				return r
			}
			status := func() {
				t.Helper()
				action("instance_entry_status")
				rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
				d = tick()
			}
			route := func(q spot) {
				t.Helper()
				status()
				r := action("plan_route_leg")
				if r["expectedPositionRevision"] != fallbackGUID(rangedClientRevision(o)) {
					t.Fatal("stale route", r)
				}
				for i, k := range []string{"x", "y", "z"} {
					if math.Abs(r[k].(float64)-q[i]) > .01 {
						t.Fatalf("want goal %v, got %v", q, r)
					}
				}
			}
			reply := func(from, to spot, complete bool) map[string]any {
				rows, length := routePoints(from, to)
				r := rangedLegReply(o, [][3]float32{{float32(to[0]), float32(to[1]), float32(to[2])}})
				for k, v := range rows[len(rows)-1].(map[string]any) {
					r["endpoint"].(map[string]any)[k] = v
				}
				r["plannedPoints"], r["pathLength"], r["pointCount"] = rows, length, float64(len(rows))
				if !complete {
					delete(r, "goalReached")
					r["guidanceStatus"] = "partial_corridor"
				}
				return r
			}
			for _, q := range []spot{mob, first, second, goal} {
				route(q)
				r := reply(b, a, false)
				if tc == "no arrival gain" && q == goal {
					// Planned gain 5.9 yd, stopped 1.4 yd short, within the
					// ordinary go_to radius but below the 5 yd progress bar.
					r = reply(b, spot{goal[0], 355, -4}, false)
				}
				if tc == "interrupted prefix" && q == goal {
					r["unwalkedEdge"] = map[string]any{"rise": 2.}
				}
				rangedReadReceipt(t, p, d, r, behavior.ActionConfirmed)
				d = tick()
			}
			var uncertainID uint64
			arrive := func(q spot) {
				t.Helper()
				pl := planOf(t, d.Output)
				if pl["phase"] != "advancing_anchor" {
					t.Fatal("expected checked walk", pl["phase"])
				}
				// Drive the actual go_to child through its own route, write,
				// and status read on both legs of the positive case.
				if tc == "descent" || tc == "unknown travel" {
					d = tick()
					status()
					action("acquire_idle_interaction")
					state := rangedStatusReply(o)
					state["interactionOwner"], state["interactionLeaseRemainingMs"] = "exploration", "30000"
					rangedReadReceipt(t, p, d, map[string]any{"token": "walk-token", "state": state}, behavior.ActionConfirmed)
					d = tick()
					action("plan_route_leg")
					from := b
					if q == landing {
						from = a
					}
					rangedReadReceipt(t, p, d, reply(from, q, true), behavior.ActionConfirmed)
					d = tick()
					walk := action("travel_to")
					if math.Abs(walk["y"].(float64)-q[1]) > .01 {
						t.Fatal("wrong destination", walk)
					}
					id, err := host.ReserveAction(d)
					if err != nil {
						t.Fatal(err)
					}
					if tc == "unknown travel" {
						uncertainID = id
						settleReservedSignal(t, p, d, id, behavior.ActionUnknown)
						if out := tick().Output; out["action"] != nil || out["task"].(map[string]any)["uncertain"] != true {
							t.Fatal("travel replayed or not retained", out["action"])
						}
					} else {
						_, err = host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
							SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionConfirmed,
							Payload: map[string]any{"capability": "travel_to", "transport_written": true,
								"result": map[string]any{"sessionId": fallbackSession, "selfGuid": "4", "reason": "exploration_within_distance"}},
						}})
						if err != nil {
							t.Fatal(err)
						}
					}
				}
				at(q)
				o.Players["4"].PositionEstimated = true
				d = tick()
				status()
				if d.Output["action"] != nil {
					t.Fatal("unexpected arrival action", d.Output["action"])
				}
				d = tick()
			}
			rung := func() {
				t.Helper()
				pl := planOf(t, d.Output)
				l, _ := pl["ladder"].(map[string]any)
				if l["n"] != 25. || l["rung"] != "relog" || l["idleMs"] != now+idle || pl["advanceTo"] != nil {
					t.Fatal("expected original, still-due rung", pl["phase"], l, pl["advanceTo"])
				}
			}
			now = 2174282 - idle
			if tc == "canceled child" {
				at(a)
				st, err := host.State(ctx)
				if err != nil {
					t.Fatal(err)
				}
				child := st.Checkpoint["data"].(map[string]any)["tasks"].(map[string]any)["data"].(map[string]any)["plan"].(map[string]any)["child"].(string)
				waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": child})
				d = tick()
				rung()
				return
			}
			if tc == "no arrival gain" {
				arrive(spot{goal[0], 353.6, -4})
				rung()
				return
			}
			arrive(a)
			if tc == "unknown travel" {
				_, rows := host.Inspect()
				if len(rows) != 1 || rows[0].ActionID != uncertainID || rows[0].Outcome != behavior.ActionUnknown {
					t.Fatal("lost travel UNKNOWN")
				}
				rung()
				return
			}
			if tc == "max advances" || tc == "interrupted prefix" {
				rung()
				return
			}
			if pl := planOf(t, d.Output); pl["advances"] != 1. || planHistoryHas(pl, "never_stop", "") {
				t.Fatal("lost landing before fresh read", pl["phase"], pl["ladder"])
			}
			route(goal)
			r := reply(a, landing, true)
			switch tc {
			case "refused":
				rangedReadReceipt(t, p, d, nil, behavior.ActionFailed)
			case "unanswered":
				if _, err := host.Reload(ctx, src+"\n-- before reservation", host.Status().Revision); err != nil {
					t.Fatal(err)
				}
				if tick().Output["action"] != nil {
					t.Fatal("replayed unreserved read")
				}
				now += 3001
			case "combat during read":
				id, err := host.ReserveAction(d)
				if err != nil {
					t.Fatal(err)
				}
				o.Players["4"].InCombat = true
				if tick().Output["action"] != nil || host.Status().PendingActive != 1 {
					t.Fatal("lost read during combat")
				}
				o.Players["4"].InCombat = false
				_, err = host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
					SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionConfirmed,
					Payload: map[string]any{"capability": "plan_route_leg", "policy_request_id": d.Output["actionRequestId"], "result": r},
				}})
				if err != nil {
					t.Fatal(err)
				}
			case "unknown":
				id, err := host.ReserveAction(d)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = host.Reload(ctx, src+"\n-- pending", host.Status().Revision); err != nil {
					t.Fatal(err)
				}
				if tick().Output["action"] != nil || host.Status().PendingActive != 1 {
					t.Fatal("lost pending read")
				}
				uncertainID = id
				settleReservedSignal(t, p, d, id, behavior.ActionUnknown)
			default:
				switch tc {
				case "combat":
					o.Players["4"].InCombat = true
				case "late blocker":
					points := make([][3]float32, 162)
					for i := range points {
						for j := range a {
							points[i][j] = float32(a[j] + (landing[j]-a[j])*float64(i)/161)
						}
					}
					r = rangedLegReply(o, points)
				case "new aggro":
					// Move the mob onto the route but keep the landing clear.
					n.X, n.Y, n.Z = 24, 413, -17
				case "unwalked edge":
					r["unwalkedEdge"] = map[string]any{"rise": 2.}
				case "wrong start":
					r["serverPositionRevision"] = "9999"
				case "lead vanished":
					n.Present = false
				case "no party":
					o.Party.Group.Known = false
				case "wrong visit":
					r["visitId"] = "9999"
				case "another partial":
					r = reply(a, spot{24, 420, -4}, false)
				case "no progress":
					r = reply(a, b, false)
				case "changed written pose":
					o.Players["4"].WrittenPositionRevision++
				case "changed pose":
					o.Players["4"].PositionRevision++
				}
				rangedReadReceipt(t, p, d, r, behavior.ActionConfirmed)
				switch tc {
				case "canceled":
					waitTaskCommand(t, p, map[string]any{"task": "cancel_plan", "id": "detour"})
				case "owner pause":
					waitTaskCommand(t, p, map[string]any{"task": "wait_here", "id": "hold"})
					waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": "hold"})
				case "replaced":
					waitTaskCommand(t, p, map[string]any{"task": "go_to", "id": "owner", "mapId": o.GetMapId(), "x": 24, "y": 390, "z": -4})
				}
			}
			d = tick()
			pl := planOf(t, d.Output)
			switch tc {
			case "late blocker":
				// Only the last part of the descending corridor is inside
				// this newly visible mob's clearance.
				checkAdvanceTail(t, p, o, tick, src, 162, [3]float32{23, 401, -9}, [3]float32{24.72, 477, -20.7})
				return
			case "descent":
				arrive(landing)
				if planOf(t, d.Output)["advances"] != 2. {
					t.Fatal("second anchor not counted")
				}
				rung()
				return
			case "canceled", "replaced":
				want := map[string]string{"canceled": "canceled", "replaced": "superseded_by_owner_task"}
				if pl["result"] != want[tc] || pl["advanceTo"] != nil {
					t.Fatal("owner lost", pl["result"], pl["phase"])
				}
				return
			case "new aggro":
				if !planHistoryHas(pl, "advance_skipped", "aggro_range") {
					t.Fatal("did not exercise route clearance", pl["phase"])
				}
			case "no party":
				o.Party.Group.Known = true
			case "combat":
				o.Players["4"].InCombat = false
			case "unknown":
				_, rows := host.Inspect()
				if len(rows) != 1 || rows[0].ActionID != uncertainID || rows[0].Outcome != behavior.ActionUnknown {
					t.Fatal("lost UNKNOWN")
				}
			}
			if d.Output["action"] != nil || pl["advanceTo"] != nil || !planHistoryHas(pl, "advance_skipped", "") {
				t.Fatal("did not drop interrupted descent", pl["phase"], pl["advanceTo"])
			}
			d = tick()
			if tc != "combat" && tc != "combat during read" {
				rung()
			} else if planOf(t, d.Output)["advanceTo"] != nil {
				t.Fatal("walked pre-combat route")
			}
		})
	}
}
