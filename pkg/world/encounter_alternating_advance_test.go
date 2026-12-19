package world

import (
	"context"
	"math"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// In West R3 the capped A → B walk toward a stale same-floor sighting
// reset the consecutive floor misses every time. B → A was a different
// target and never reached its floor. The anchors and sighting below
// were observed. The bent corridors and status replies are synthetic.
func TestClearAlternatingAdvances(t *testing.T) {
	type pt = [3]float64
	a, b := pt{125.07, 483.47, -2.38}, pt{71.30, 493, -3.57}
	goal := pt{10.4, 504.6, -3.5}
	mid := pt{98, 446.8, -3.5}
	for _, mode := range []string{"repeated", "reload", "new sighting after skip", "new combat after skip", "inferred return", "fresh sighting", "new route", "new target", "entered fight", "batched self combat", "batched peer combat", "max advances", "canceled", "pending"} {
		t.Run(mode, func(t *testing.T) {
			p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
			n := o.Targets[fallbackGUID(fallbackNPC)]
			n.X, n.Y, n.Z, n.PositionRevision = float32(goal[0]), float32(goal[1]), float32(goal[2]), 5
			up := proto.Clone(n).(*actionsv1.EncounterCreature)
			up.Guid++
			up.X, up.Y, up.Z = -60.5, 548.4, 28.6
			place := func(q pt, npc *actionsv1.EncounterCreature) {
				for _, player := range o.Players {
					player.X, player.Y, player.Z = float32(q[0]), float32(q[1]), float32(q[2])
					player.PositionRevision++
					player.CombatKnown = true
				}
				o.Targets = map[string]*actionsv1.EncounterCreature{fallbackGUID(npc.Guid): npc}
			}
			place(a, n)
			tick := func() behavior.Decision { return p.decide(observeSparseEncounter(t, p, o)) }
			tick()
			max := 10
			if mode == "max advances" {
				max = 4
			}
			waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "cycle", "spellId": 3018, "areaYards": 20, "maxAdvances": max, "settleMs": 0, "markIcon": 0})
			d := tick()
			for i := 0; i < 4; i++ {
				from, to, npc := a, b, up
				var leg []pt
				if i%2 == 0 {
					leg = []pt{a, mid, b, goal}
				} else {
					from, to, npc = b, a, n
					leg = []pt{b, mid, a}
				}
				pl := settleAdvanceRouteLeg(t, p, o, d, i%2 == 0, leg...)
				landing, _ := pl["advanceTo"].(map[string]any)
				if landing == nil || math.Hypot(landing["x"].(float64)-to[0], landing["y"].(float64)-to[1]) > 1.5 {
					t.Fatalf("leg %d %v: %v %v", i, from, pl["phase"], landing)
				}
				if i == 3 {
					switch mode {
					case "reload":
						if _, err := p.host.Reload(context.Background(), rangedRouteSource(t, "")+"\n-- same visit", p.host.Status().Revision); err != nil {
							t.Fatal(err)
						}
					case "inferred return":
						o.Players["4"].PositionInferred = true
					case "fresh sighting":
						n.PositionRevision++
					case "new target":
						n.Guid += 5
					case "batched self combat", "batched peer combat":
						id := "4"
						if mode == "batched peer combat" {
							id = "3"
						}
						o.Players[id].InCombat = true
						observeSparseEncounter(t, p, o)
						o.Players[id].InCombat = false
					case "entered fight":
						o.Players["4"].InCombat = true
						tick()
						o.Players["4"].InCombat = false
					}
				}
				place(to, npc)
				d = tick()
				for j := 0; j < 6; j++ {
					act, _ := d.Output["action"].(map[string]any)
					task, _ := d.Output["task"].(map[string]any)
					if act["capability"] == "instance_entry_status" {
						if task["kind"] != "go_to" {
							break
						}
						rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
					} else if act != nil {
						t.Fatalf("unexpected action after leg %d: %v", i, act["capability"])
					}
					d = tick()
				}
			}
			if mode == "max advances" {
				if d.Output["action"] != nil {
					t.Fatal("exceeded budget", d.Output["action"])
				}
				return
			}
			if mode == "pending" {
				id, err := p.host.ReserveAction(d)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = p.host.Reload(context.Background(), rangedRouteSource(t, "")+"\n-- pending", p.host.Status().Revision); err != nil {
					t.Fatal(err)
				}
				if tick().Output["action"] != nil || p.host.Status().PendingActive != 1 {
					t.Fatal("lost reserved read")
				}
				settleReservedSignal(t, p, d, id, behavior.ActionUnknown)
				if tick().Output["action"] != nil {
					t.Fatal("replayed uncertain read")
				}
				_, rows := p.host.Inspect()
				if len(rows) != 1 || rows[0].ActionID != id || rows[0].Outcome != behavior.ActionUnknown {
					t.Fatal("lost original uncertain read")
				}
				return
			}
			if mode == "canceled" {
				waitTaskCommand(t, p, map[string]any{"task": "cancel_plan", "id": "cycle"})
				if tick().Output["action"] != nil {
					t.Fatal("continued canceled plan")
				}
				return
			}
			o.Players["4"].PositionInferred = false
			path := []pt{a, mid, b, goal}
			if mode == "new route" {
				path = []pt{a, goal}
			}
			pl := settleAdvanceRoute(t, p, o, d, path...)
			if mode != "repeated" && mode != "reload" && mode != "new sighting after skip" && mode != "new combat after skip" {
				if pl["phase"] != "advancing_anchor" {
					t.Fatal("lost fresh opportunity", pl["phase"])
				}
				return
			}
			if pl["advanceTo"] != nil || !planHistoryHas(pl, "advance_skipped", "repeated_capped_advance") {
				t.Fatal("would repeat the same walk", pl["phase"], pl["advanceTo"])
			}
			if mode == "new sighting after skip" || mode == "new combat after skip" {
				if mode == "new sighting after skip" {
					n.X = 50
					n.PositionRevision++
				} else {
					o.Players["4"].InCombat = true
					tick()
					o.Players["4"].InCombat = false
				}
				d = tick()
				if planOf(t, d.Output)["targetGuid"] != fallbackGUID(n.Guid) {
					t.Fatalf("lost newly useful target: %v", planOf(t, d.Output)["targetGuid"])
				}
				return
			}
			// A genuinely different objective gets a new bound route read.
			up.Guid++
			o.Targets[fallbackGUID(up.Guid)] = up
			d = tick()
			if act, _ := d.Output["action"].(map[string]any); act["capability"] != "instance_entry_status" || planOf(t, d.Output)["targetGuid"] != fallbackGUID(up.Guid) {
				t.Fatal("missing independent alternative", act, planOf(t, d.Output)["targetGuid"])
			}
		})
	}
}
