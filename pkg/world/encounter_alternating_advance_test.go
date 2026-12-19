package world

import (
	"context"
	"math"
	"strings"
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
	for _, mode := range []string{"repeated", "reload", "new sighting after skip", "new combat after skip", "inferred return", "fresh sighting", "new route", "new target", "entered fight", "batched self combat", "batched peer combat", "max advances", "canceled", "pending",
		"alias", "alias reload", "alias moved", "alias new revision", "alias fresh", "alias age missing", "alias newly seen",
		"alias other landing", "alias other path", "alias danger", "alias after skip", "alias batched combat", "alias pending",
		"same age reset", "alias age reversal", "same short bend", "alias short bend", "alias denser"} {
		t.Run(mode, func(t *testing.T) {
			a, b := pt{125.07, 483.47, -2.38}, pt{71.30, 493, -3.57}
			goal := pt{10.4, 504.6, -3.5}
			mid := pt{98, 446.8, -3.5}
			// Identical lengths and landings, opposite sides of a small obstacle
			// between the old five-percent samples. Resegmentation alone is fine.
			bend := strings.HasSuffix(mode, "short bend") || mode == "alias denser"
			if bend {
				a, b, goal = pt{10, 10, 10}, pt{107.9, 10, 10}, pt{152.9, 10, 10}
				mid = pt{61.425, 11.55563491861, 10}
			}
			outbound := func(turn, landing, end pt) []pt {
				if !bend {
					return []pt{a, turn, landing, end}
				}
				return []pt{a, {59.5, 10, 10}, turn, {63.35, 10, 10}, landing, end}
			}
			p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
			n := o.Targets[fallbackGUID(fallbackNPC)]
			n.X, n.Y, n.Z, n.PositionRevision = float32(goal[0]), float32(goal[1]), float32(goal[2]), 5
			// The next member of the same pack points through the same corridor.
			// A different final destination alone cannot justify a third lap.
			alias := strings.HasPrefix(mode, "alias")
			peer := proto.Clone(n).(*actionsv1.EncounterCreature)
			peer.Guid += 2
			peer.X, peer.Y = 7.30, 509.01
			if bend {
				peer.X, peer.Y = 155.9, 10
			}
			if alias || mode == "same age reset" {
				n.PositionAgeMs = proto.Uint64(155000)
				peer.PositionAgeMs = proto.Uint64(155000)
			}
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
				if alias && npc == n && mode != "alias newly seen" {
					o.Targets[fallbackGUID(peer.Guid)] = peer
				}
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
					leg = outbound(mid, b, goal)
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
					case "same age reset":
						n.PositionAgeMs = proto.Uint64(12)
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
			path := outbound(mid, b, goal)
			if mode == "same short bend" {
				path[2][1] = 20 - mid[1]
			}
			if mode == "new route" {
				path = []pt{a, goal}
			}
			pl := settleAdvanceRoute(t, p, o, d, path...)
			if !alias && mode != "repeated" && mode != "reload" && mode != "new sighting after skip" && mode != "new combat after skip" {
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
			if alias {
				peer.PositionAgeMs = proto.Uint64(364827)
				o.Targets[fallbackGUID(peer.Guid)] = peer
				end := pt{float64(peer.X), float64(peer.Y), goal[2]}
				turn := mid
				landing := pt{b[0], b[1] + .47, b[2]}
				switch mode {
				case "alias age reversal":
					observeSparseEncounter(t, p, o)
					peer.PositionAgeMs = proto.Uint64(170000)
				case "alias short bend":
					turn[1] = 20 - mid[1]
					landing = b
				case "alias denser":
					landing = b
				case "alias new revision":
					peer.PositionRevision++
				case "alias moved":
					peer.Y += .5
					end[1] += .5
				case "alias fresh":
					peer.PositionAgeMs = proto.Uint64(30)
				case "alias age missing":
					peer.PositionAgeMs = nil
				case "alias other landing":
					landing[1] -= 3
				case "alias other path":
					turn[1] = 529.67
				case "alias reload":
					if _, err := p.host.Reload(context.Background(), rangedRouteSource(t, "")+"\n-- alias", p.host.Status().Revision); err != nil {
						t.Fatal(err)
					}
				}
				d = tick()
				if planOf(t, d.Output)["targetGuid"] != fallbackGUID(peer.Guid) {
					t.Fatal("replacement did not get a fresh status read")
				}
				if mode == "alias pending" {
					id, err := p.host.ReserveAction(d)
					if err != nil {
						t.Fatal(err)
					}
					if tick().Output["action"] != nil {
						t.Fatal("reissued replacement read")
					}
					settleReservedSignal(t, p, d, id, behavior.ActionUnknown)
					if tick().Output["action"] != nil {
						t.Fatal("replayed uncertain replacement read")
					}
					return
				}
				if mode == "alias danger" {
					guard := proto.Clone(peer).(*actionsv1.EncounterCreature)
					guard.Guid++
					guard.X, guard.Y, guard.Z = float32(mid[0]), float32(mid[1]), float32(mid[2])
					o.Targets[fallbackGUID(guard.Guid)] = guard
				}
				route := outbound(turn, landing, end)
				if mode == "alias denser" {
					route = append([]pt{a, {10.25, 10, 10}, {11, 10, 10}}, route[1:]...)
				}
				pl = settleAdvanceRoute(t, p, o, d, route...)
				if mode == "alias danger" {
					q, _ := pl["advanceTo"].(map[string]any)
					if q == nil || math.Hypot(q["x"].(float64)-turn[0], q["y"].(float64)-turn[1]) < 23 {
						t.Fatal("lost danger stop", q)
					}
					return
				}
				switch mode {
				case "alias", "alias reload", "alias after skip", "alias batched combat", "alias denser":
					if pl["advanceTo"] != nil || pl["phase"] != "repeated_capped_advance" {
						t.Fatalf("walked stale replacement %v %v", pl["phase"], pl["advanceTo"])
					}
				default:
					if pl["advanceTo"] == nil {
						t.Fatal("lost different opportunity", pl["phase"])
					}
					return
				}
				if mode == "alias after skip" || mode == "alias batched combat" {
					want := peer.Guid
					if mode == "alias after skip" {
						peer.PositionRevision++
					} else {
						o.Players["3"].InCombat = true
						observeSparseEncounter(t, p, o)
						o.Players["3"].InCombat = false
						want = n.Guid
					}
					if next := planOf(t, tick().Output)["targetGuid"]; next != fallbackGUID(want) {
						t.Fatalf("stale exclusion %v", next)
					}
					return
				}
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
