package world

import (
	"context"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// In West-06 the same 20.185-yard pose lasted five minutes. It was the
// start of a 10.639 s move whose end was 85 yards away. Three anchor shots
// got 97. A trajectory does not prove that the creature actually arrived.
func TestClearDistinguishesAnOldPathOriginFromAFreshTarget(t *testing.T) {
	for _, mode := range []string{"local", "frontier", "blocked path", "closer destination", "fresh position", "fresh move",
		"stopped", "cyclic", "transport", "no ages", "no revision", "different start", "different end", "truncated",
		"ordinary wander", "slow movement", "after announcement", "unknown route", "restore freshness"} {
		t.Run(mode, func(t *testing.T) {
			host, err := behavior.NewSession(context.Background(), fallbackSession, rangedRouteSource(t, ""))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(host.Close)
			p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
			p.decide(observeSparseEncounter(t, p, o))
			waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "oldpath", "areaYards": 65, "maxAdvances": 1, "markIcon": 0, "spellId": 3018, "settleMs": 0})
			o.Players["3"].X = 12
			id := fallbackGUID(fallbackNPC)
			npc := o.Targets[id]
			npc.Entry, npc.Level, npc.X, npc.Y, npc.Z = 4242, proto.Uint32(62), -.774, -7.069, 10
			npc.PositionRevision, npc.PositionAgeMs = 362, proto.Uint64(67817)
			tr := &worldv1.CreatureTrajectory{Known: true, DurationMs: 10639, AgeMs: 67817, DestinationKnown: true, DestinationX: 12.765, DestinationY: 76.88, DestinationZ: 10,
				LinearPathKnown: true, NodeCount: 1, LinearPath: []*worldv1.CreatureTrajectoryPoint{{X: npc.X, Y: npc.Y, Z: 10}, {X: 12.765, Y: 76.88, Z: 10}}}
			npc.Trajectory = tr
			const other = uint64(0xf130002c3700000c)
			alt := fallbackGUID(other)
			addFallbackTarget(o, other, 0, 1000)
			b := o.Targets[alt]
			b.X, b.Y, b.Z = 34, 10, 10
			b.LevelKnown, b.Level, b.FactionTemplateHostileToSelf, b.Entry = true, proto.Uint32(62), proto.Bool(true), 4243
			switch mode {
			case "frontier", "unknown route", "blocked path":
				b.X, b.Y = 39.91, 77.84
			case "closer destination":
				// End is at the tank rather than far away. A stale endpoint
				// cannot bring a faraway start into range.
				npc.X, npc.Y = -70, 10
				tr.LinearPath[0].X, tr.LinearPath[0].Y = npc.X, npc.Y
				tr.DestinationX, tr.DestinationY = 10, 10
				tr.LinearPath[1].X, tr.LinearPath[1].Y = 10, 10
				b.X, b.Y = 100, 10
			case "fresh position", "after announcement":
				npc.PositionAgeMs = proto.Uint64(2)
			case "fresh move":
				tr.AgeMs = 10
				npc.PositionAgeMs = proto.Uint64(10)
			case "stopped":
				tr.Stopped = true
			case "cyclic":
				tr.Cyclic = true
			case "transport":
				tr.TransportRelative = true
			case "no ages":
				npc.PositionAgeMs = nil
			case "no revision":
				npc.PositionRevision = 0
			case "different start":
				tr.LinearPath[0].X += 4
			case "different end":
				tr.DestinationY -= 4
			case "truncated":
				tr.NodeCount++
			case "ordinary wander":
				tr.DestinationX, tr.DestinationY = 0, 0
				tr.LinearPath[1].X, tr.LinearPath[1].Y = 0, 0
			case "slow movement":
				tr.DurationMs = 86000
			}
			tick := func() behavior.Decision { return p.decide(observeSparseEncounter(t, p, o)) }
			d := tick()
			plan := planOf(t, d.Output)
			action, _ := d.Output["action"].(map[string]any)
			want := id
			switch mode {
			case "local", "restore freshness":
				want = alt
			case "frontier", "unknown route", "blocked path", "closer destination":
				if action["capability"] != "instance_entry_status" {
					t.Fatalf("walked or pulled using a stale origin: %v %v", plan["phase"], plan["targetGuid"])
				}
				want = alt
			}
			if plan["targetGuid"] != want {
				t.Fatalf("want target %s, got %v (%v)", want, plan["targetGuid"], plan["phase"])
			}
			if mode == "blocked path" || mode == "frontier" {
				start, goal := [3]float64{10, 10, 10}, [3]float64{39.91, 77.84, 10}
				if mode == "blocked path" {
					// Stale for choosing a target remains a hazard for the walk.
					blocked := settleAdvanceRoute(t, p, o, d, start, [3]float64{-.774, -7.069, 10}, goal)
					if blocked["advanceTo"] != nil || blocked["frontierPull"] != nil {
						t.Fatal("ignored or repulled a stale blocker", blocked["history"])
					}
				} else if next := settleAdvanceRoute(t, p, o, d, start, goal); next["advanceTo"] == nil {
					t.Fatal("missed a safe fresh route", next["history"])
				}
				return
			}
			if mode == "unknown route" {
				rangedReadReceipt(t, p, d, nil, behavior.ActionUnknown)
				npc.PositionAgeMs = proto.Uint64(1)
				if tick().Output["action"] != nil || len(p.host.Outstanding()) != 1 || p.host.Outstanding()[0].Outcome != behavior.ActionUnknown {
					t.Fatal("fresh position displaced an unresolved read")
				}
			}
			if mode == "after announcement" || mode == "restore freshness" {
				if action["capability"] != "send_party_message" {
					t.Fatal("missing announcement", plan["phase"])
				}
				settleSignal(t, p, d, behavior.ActionSettledUnverified)
				if mode == "after announcement" {
					npc.PositionAgeMs = proto.Uint64(67817)
				} else {
					b.Alive = proto.Bool(false)
					npc.PositionAgeMs = proto.Uint64(1)
					npc.PositionRevision++
				}
				for i := 0; i < 6; i++ {
					d = tick()
					a, _ := d.Output["action"].(map[string]any)
					if a == nil {
						continue
					}
					if a["body"] != "abort|oldpath-1" {
						t.Fatal("started the stale shot", a)
					}
					settleSignal(t, p, d, behavior.ActionSettledUnverified)
					pl := planOf(t, tick().Output)
					if mode == "after announcement" {
						want = alt
					} else {
						want = id
					}
					if pl["targetGuid"] != want {
						t.Fatalf("fresh choice lost, want %s, got %v", want, pl)
					}
					return
				}
				t.Fatal("missing release")
			}
		})
	}
}

func expiredOrigin(o *actionsv1.EncounterObservationResponse, age uint64) {
	n := o.Targets[fallbackGUID(fallbackNPC)]
	n.PositionRevision, n.PositionAgeMs = 362, proto.Uint64(age)
	n.Trajectory = &worldv1.CreatureTrajectory{Known: true, DurationMs: 10639, AgeMs: age, DestinationKnown: true, DestinationX: n.X + 85, DestinationY: n.Y, DestinationZ: n.Z,
		LinearPathKnown: true, NodeCount: 1, LinearPath: []*worldv1.CreatureTrajectoryPoint{{X: n.X, Y: n.Y, Z: n.Z}, {X: n.X + 85, Y: n.Y, Z: n.Z}}}
}

func TestClearRechecksThePathOriginBeforeCommitting(t *testing.T) {
	for _, stage := range []string{"status", "route", "sight", "blocked sight", "last point"} {
		t.Run(stage, func(t *testing.T) {
			var pl map[string]any
			switch stage {
			case "status", "route":
				p, o, d := advancePlan(t, 90, nil)
				tick := func() behavior.Decision { return p.decide(observeSparseEncounter(t, p, o)) }
				expiredOrigin(o, 10400)
				rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
				if stage == "route" {
					read := tick()
					if a, _ := read.Output["action"].(map[string]any); a["capability"] != "plan_route_leg" {
						t.Fatal("missing route")
					}
					route := rangedLegReply(o, [][3]float32{{10, 10, 10}, {90, 10, 10}})
					pts, length := routePoints([3]float64{10, 10, 10}, [3]float64{90, 10, 10})
					route["pointCount"], route["plannedPoints"], route["pathLength"] = len(pts), pts, length
					rangedReadReceipt(t, p, read, route, behavior.ActionConfirmed)
				}
				expiredOrigin(o, 10651)
				next := tick()
				pl = planOf(t, next.Output)
				if next.Output["action"] != nil || pl["advanceTo"] != nil {
					t.Fatal("continued the stale walk", pl["phase"])
				}
				o.Targets[fallbackGUID(fallbackNPC)].PositionAgeMs = proto.Uint64(5)
				again := tick()
				if a, _ := again.Output["action"].(map[string]any); a["capability"] != "instance_entry_status" {
					t.Fatal("newly observed target retired", planOf(t, again.Output)["history"])
				}
			case "sight", "blocked sight":
				p, o := startLeaderPlan(t, map[string]any{"task": "clear_area", "id": "sight", "markIcon": 0})
				o.Players["3"].X = 12
				o.Targets[fallbackGUID(fallbackNPC)].X = 50
				tick := func() behavior.Decision { return p.decide(observeSparseEncounter(t, p, o)) }
				settleSurvey(t, p, tick(), anchorFloor)
				settleSight(t, p, tick(), func(int) bool { return stage == "blocked sight" })
				expiredOrigin(o, 67817)
				next := tick()
				pl = planOf(t, next.Output)
				if next.Output["action"] != nil {
					t.Fatal("continued the stale sight survey", pl["phase"])
				}
			case "last point":
				pl = refuseFiringShot(t, nil, nil, func(o *actionsv1.EncounterObservationResponse) { expiredOrigin(o, 67817) })
			}
			if !planHistoryHas(pl, "pull_origin_expired", "") || planHistoryHas(pl, "boss_step_started", "no_firing_point_worked") {
				t.Fatal("expected a fresh selection", pl["history"])
			}
		})
	}
}
