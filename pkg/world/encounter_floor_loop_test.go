package world

import (
	"context"
	"math"
	"strings"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// c1510 reached A and B alternately thirteen times without a pull. The last
// three legs ended on the starting floor, farther from the chosen enemy.
// Replay only observed anchors and sightings. The test corridors are
// synthetic and use the ordinary bound status and route receipts.
func TestLeaderPlanBreaksRepeatedFloorLeg(t *testing.T) {
	ctx := context.Background()
	a, b := [3]float64{22.4, 385.2, -3.6}, [3]float64{118.4, 474.3, -4.4}
	descent, stop := [3]float64{24.7, 448, -20.7}, [3]float64{46.1, 519.5, -23.3}
	for _, tc := range []string{"recorded loop", "two arrivals then retry", "new corridor", "different landing", "nearer to goal", "blocked landing", "occupied landing", "refused alternative", "second loop", "no alternative", "combat", "unknown", "cancel"} {
		t.Run(tc, func(t *testing.T) {
			o := leaderPlanObservation()
			at := func(q [3]float64) {
				for _, pl := range o.Players {
					pl.X, pl.Y, pl.Z = float32(q[0]), float32(q[1]), float32(q[2])
					pl.PositionRevision++
				}
			}
			at(a)
			upper := o.Targets[fallbackGUID(fallbackNPC)]
			upper.X, upper.Y, upper.Z = -80.7, 380.3, 28.7
			const lower = uint64(0xf130002c37000002)
			addFallbackTarget(o, lower, 0, 1000)
			mob := o.Targets[fallbackGUID(lower)]
			mob.X, mob.Y, mob.Z = 33.3, 554.5, -23.3
			mob.FactionTemplateHostileToSelf = proto.Bool(true)
			mob.LevelKnown, mob.Level = true, proto.Uint32(60)
			seed := newRangedRoutePolicy(t, "")
			seed.decide(observeSparseEncounter(t, seed, o))
			read := func(p *fallbackPolicyTest) (map[string]any, map[string]any) {
				t.Helper()
				st, err := p.host.State(ctx)
				if err != nil {
					t.Fatal(err)
				}
				return st.Checkpoint, st.Checkpoint["data"].(map[string]any)["tasks"].(map[string]any)["data"].(map[string]any)
			}
			checkpoint, task := read(seed)
			point := func(q [3]float64) map[string]any { return map[string]any{"x": q[0], "y": q[1], "z": q[2]} }
			var points []any
			if tc != "no alternative" {
				points = []any{point(stop), point(descent), point([3]float64{45.4, 529.3, -23.3})}
			}
			if tc != "two arrivals then retry" {
				points = append(points, point(a))
				for i := 0; i < 6; i++ {
					points = append(points, point(b), point(a))
				}
			}
			task["explored"].(map[string]any)["points"] = points
			if tc == "blocked landing" {
				q := point(descent)
				q["mapId"] = float64(o.GetMapId())
				task["blockedAnchors"] = []any{q}
			}
			if tc == "occupied landing" {
				const add = uint64(0xf130002c37000003)
				addFallbackTarget(o, add, 0, 1000)
				n := o.Targets[fallbackGUID(add)]
				n.X, n.Y, n.Z = 25, 450, -21
				n.FactionTemplateHostileToSelf = proto.Bool(true)
				n.Attackable = false
			}
			src := strings.NewReplacer("ladder_start_ms=30000", "ladder_start_ms=0", "ladder_rung_ms=15000", "ladder_rung_ms=0",
				`local ladder_rungs={"retry","flank","intercept","step","relog"}`, `local ladder_rungs={"retry"}`).Replace(rangedRouteSource(t, ""))
			host, err := behavior.NewSessionWithOptions(ctx, fallbackSession, src, behavior.SessionOptions{Restore: &behavior.SessionRestore{Checkpoint: checkpoint, FromSessionID: fallbackSession}})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(host.Close)
			p := &fallbackPolicyTest{t: t, host: host}
			tick := func() behavior.Decision { return p.decide(observeSparseEncounter(t, p, o)) }
			tick()
			waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "loop", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 50, "maxAdvances": 20})
			d := tick()
			if tc == "two arrivals then retry" {
				for _, leg := range [][2][3]float64{{a, b}, {b, a}} {
					pl := settleAdvanceRouteLeg(t, p, o, d, false, leg[0], leg[1])
					if pl["phase"] != "advancing_anchor" {
						t.Fatal("first detour blocked", pl)
					}
					_, s := read(p)
					child := s["plan"].(map[string]any)["child"]
					at(leg[1])
					waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": child})
					for i := 0; i < 5; i++ {
						d = tick()
						if d.Output["action"] != nil {
							break
						}
					}
				}
				if !planHistoryHas(planOf(t, d.Output), "never_stop", "") {
					t.Fatal("did not exercise ladder retry")
				}
			}
			route := func(d behavior.Decision, goal [3]float64) behavior.Decision {
				t.Helper()
				start, _ := d.Output["action"].(map[string]any)
				if start["capability"] != "instance_entry_status" {
					t.Fatal("missing fresh position read", start, planOf(t, d.Output))
				}
				rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
				d = tick()
				r, _ := d.Output["action"].(map[string]any)
				if r["capability"] != "plan_route_leg" || r["expectedPositionRevision"] != fallbackGUID(rangedClientRevision(o)) {
					t.Fatal("missing bound route", r)
				}
				for i, k := range []string{"x", "y", "z"} {
					if math.Abs(r[k].(float64)-goal[i]) > .1 {
						t.Fatalf("want goal %v, got %v", goal, r)
					}
				}
				return d
			}
			reply := func(to [3]float64) map[string]any {
				rows, length := routePoints(a, to)
				r := rangedLegReply(o, [][3]float32{{float32(to[0]), float32(to[1]), float32(to[2])}})
				for k, v := range rows[len(rows)-1].(map[string]any) {
					r["endpoint"].(map[string]any)[k] = v
				}
				r["plannedPoints"], r["pathLength"], r["pointCount"] = rows, length, float64(len(rows))
				r["goalReached"], r["guidanceStatus"] = false, "partial_corridor"
				return r
			}
			d = route(d, [3]float64{-80.7, 380.3, 28.7})
			to := b
			switch tc {
			case "new corridor":
				to = descent
			case "different landing":
				to = [3]float64{98, 461, -4.4}
			case "nearer to goal":
				upper.X, upper.Y = 170, 480
			case "unknown":
				id, err := p.host.ReserveAction(d)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := host.Reload(ctx, src+"\n-- pending route", host.Status().Revision); err != nil {
					t.Fatal(err)
				}
				if out := tick().Output; out["action"] != nil || host.Status().PendingActive != 1 {
					t.Fatal("lost pending route", out["action"])
				}
				settleReservedSignal(t, p, d, id, behavior.ActionUnknown)
				out := tick().Output
				_, rows := host.Inspect()
				if out["action"] != nil || !planHistoryHas(planOf(t, out), "advance_skipped", "route_unknown") || len(rows) != 1 || rows[0].ActionID != id || rows[0].Outcome != behavior.ActionUnknown {
					t.Fatal("lost uncertain route", out["action"], rows)
				}
				return
			}
			rangedReadReceipt(t, p, d, reply(to), behavior.ActionConfirmed)
			if tc == "combat" {
				o.Players["4"].InCombat = true
			}
			if tc == "cancel" {
				waitTaskCommand(t, p, map[string]any{"task": "cancel_plan", "id": "loop"})
			}
			d = tick()
			pl := planOf(t, d.Output)
			switch tc {
			case "combat", "cancel", "no alternative":
				if d.Output["action"] != nil || pl["advanceTo"] != nil ||
					tc == "combat" && pl["phase"] != "waiting_for_combat_to_end" ||
					tc == "cancel" && pl["result"] != "canceled" ||
					tc == "no alternative" && !planHistoryHas(pl, "advance_skipped", "repeated_floor_leg") {
					t.Fatal("unexpected advance", pl, d.Output["action"])
				}
				return
			case "new corridor", "different landing", "nearer to goal":
				if pl["phase"] != "advancing_anchor" || pl["advanceTo"] == nil {
					t.Fatal("suppressed a new route", pl)
				}
				return
			}
			expected := descent
			if tc == "occupied landing" || tc == "blocked landing" {
				expected = stop
			}
			wantAdvances := float64(0)
			if tc == "two arrivals then retry" {
				wantAdvances = 2
			}
			if pl["advances"] != wantAdvances || pl["advanceTo"] != nil || !planHistoryHas(pl, "floor_detour", "") {
				t.Fatal("walked repeated leg", pl)
			}
			o.Players["4"].WrittenPositionRevision = 101
			d = route(d, expected)
			if tc == "refused alternative" || tc == "second loop" {
				if tc == "refused alternative" {
					rangedReadReceipt(t, p, d, nil, behavior.ActionFailed)
					out := tick().Output
					if out["action"] != nil || !planHistoryHas(planOf(t, out), "advance_skipped", "route_failed") {
						t.Fatal("lost refusal", out["action"])
					}
					d = route(tick(), [3]float64{-80.7, 380.3, 28.7})
				}
				rangedReadReceipt(t, p, d, reply(b), behavior.ActionConfirmed)
				expected = stop
				d = route(tick(), expected)
			}
			rangedReadReceipt(t, p, d, reply(expected), behavior.ActionConfirmed)
			pl = planOf(t, tick().Output)
			q, _ := pl["advanceTo"].(map[string]any)
			if tc == "occupied landing" {
				// The safe destination still has a blocked approach. The
				// normal route check must stop before the new pack.
				if q == nil || q["y"].(float64) >= 421 || q["y"].(float64) < 418 {
					t.Fatal("ignored hazard on alternate route", pl)
				}
				return
			}
			if pl["phase"] != "advancing_anchor" || q == nil || math.Abs(q["z"].(float64)-expected[2]) > .1 {
				t.Fatal("no checked descent", pl)
			}
		})
	}
}
