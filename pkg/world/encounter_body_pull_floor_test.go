package world

import (
	"math"
	"strings"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// West-05 04:17:04. The healer was 5.4 yd from the tank when the tank
// called a hold, then walked down 33 yd to an ordinary enemy. At the
// low point the tank had 288/5901 HP, 63.5 yd away from the healer.
func TestBodyPullChangesFloorWithPartyBeforeAskingForHold(t *testing.T) {
	for _, mode := range []string{"down", "up", "previous anchor", "blocked", "budget spent", "unknown", "cancel", "rest", "death"} {
		t.Run(mode, func(t *testing.T) {
			p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
			if mode == "previous anchor" {
				o.Players["3"].X = 12
				p.decide(observeSparseEncounter(t, p, o))
				waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "prior", "spellId": 3018, "settleMs": 0, "markIcon": 0})
				killFirstFight(t, p, o)
				waitTaskCommand(t, p, map[string]any{"task": "cancel_plan", "id": "prior"})
				p.decide(observeSparseEncounter(t, p, o))
				for _, pl := range o.Players {
					pl.PositionRevision++
				}
			}
			me, he := o.Players["4"], o.Players["3"]
			me.X, me.Y, me.Z, me.Level = 116.081535, 538.90247, 28.60193, 58
			he.X, he.Y, he.Z = 112, 535.4, 28.6
			he.ClassKnown, he.ClassId, he.PowerKnown, he.PowerType, he.Power, he.MaxPower = true, 5, true, 0, 4864, 4864
			npc := o.Targets[fallbackGUID(fallbackNPC)]
			npc.X, npc.Y, npc.Z, npc.Entry, npc.Level = 132.02438, 559.31824, -4.395545, 4242, proto.Uint32(58)
			if mode == "up" {
				npc.Z = 61.6
			}
			if mode == "rest" {
				he.Power = 200
			}
			if mode == "death" {
				he.Alive = proto.Bool(false)
			}
			n := 3
			if mode == "budget spent" {
				n = 0
			}
			tick := func() behavior.Decision { return p.decide(observeSparseEncounter(t, p, o)) }
			tick()
			waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "level", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 65, "maxAdvances": n})
			for i := 0; i < 10; i++ {
				d := tick()
				a, _ := d.Output["action"].(map[string]any)
				task, _ := d.Output["task"].(map[string]any)
				plan, _ := task["plan"].(map[string]any)
				if planHistoryHas(plan, "anchor_back_to_fight", "") {
					t.Fatal("abandoned an untried floor route")
				}
				if task["kind"] == "boss_pull" || planHistoryHas(plan, "boss_step_started", "") || a["capability"] == "send_party_message" {
					t.Fatalf("split party for a cross-floor body pull, action=%v phase=%v", a["capability"], task["phase"])
				}
				switch a["capability"] {
				case "ground_layers":
					settleSurvey(t, p, d, func(float64, float64) []any { return []any{} })
				case "instance_entry_status":
					if n == 0 || mode == "rest" || mode == "death" {
						t.Fatalf("unexpected advance in %s", mode)
					}
					if mode == "unknown" {
						rangedReadReceipt(t, p, d, nil, behavior.ActionUnknown)
						later := tick()
						if len(p.host.Outstanding()) != 1 || p.host.Outstanding()[0].Outcome != behavior.ActionUnknown || later.Output["action"] != nil {
							t.Fatal("lost or followed an uncertain status", later.Output["action"])
						}
						return
					}
					if mode == "cancel" {
						rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
						waitTaskCommand(t, p, map[string]any{"task": "cancel_plan", "id": "level"})
						if next := tick().Output["action"]; next != nil {
							t.Fatal("action after stop", next)
						}
						return
					}
					start := [3]float64{float64(me.X), float64(me.Y), float64(me.Z)}
					if mode == "blocked" {
						const guard = uint64(0xf130002c37000002)
						addFallbackTarget(o, guard, 0, 1000)
						x := o.Targets[fallbackGUID(guard)]
						x.X, x.Y, x.Z, x.Attackable = 116, 500, 28.6, false
						x.FactionTemplateHostileToSelf = proto.Bool(true)
					}
					goal := [3]float64{float64(npc.X), float64(npc.Y), float64(npc.Z)}
					// A synthetic walkable ramp outside the target's range.
					plan = settleAdvanceRoute(t, p, o, d, start, [3]float64{116, 514, 28.6}, [3]float64{125, 471, goal[2]}, goal)
					to, _ := plan["advanceTo"].(map[string]any)
					if mode == "blocked" {
						if to != nil && to["y"].(float64) < 530 {
							t.Fatalf("ignored new danger %v", to)
						}
						return
					}
					if to == nil || plan["phase"] != "advancing_anchor" || math.Abs(to["z"].(float64)-goal[2]) > 1 || math.Hypot(to["x"].(float64)-goal[0], to["y"].(float64)-goal[1]) < 31 {
						t.Fatalf("expected advance to this floor outside aggro, got %v %v", plan["phase"], to)
					}
					me.X, me.Y, me.Z = float32(to["x"].(float64)), float32(to["y"].(float64)), float32(to["z"].(float64))
					me.PositionRevision++
					waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": plan["child"]})
					for j := 0; j < 4; j++ {
						d = tick()
						if a, _ := d.Output["action"].(map[string]any); a["capability"] == "send_party_message" {
							t.Fatal("ordered a pull before healer arrival")
						}
						if planOf(t, d.Output)["phase"] == "waiting_for_party_ready" {
							return
						}
					}
					t.Fatal("failed to gather at the landing")
				}
			}
			if n > 0 && mode != "rest" && mode != "death" {
				t.Fatal("did not seek a different route")
			}
		})
	}
}

func TestBodyPullRechecksFloorAfterHold(t *testing.T) {
	for _, mode := range []string{"after hold", "before retarget"} {
		t.Run(mode, func(t *testing.T) {
			p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
			o.Players["3"].X = 12
			npc := o.Targets[fallbackGUID(fallbackNPC)]
			npc.Entry, npc.X, npc.Y = 4242, 55, 10
			tick := func() behavior.Decision { return p.decide(observeSparseEncounter(t, p, o)) }
			tick()
			waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "level", "spellId": 3018, "settleMs": 0, "markIcon": 0})
			settleSurvey(t, p, tick(), func(float64, float64) []any { return []any{float64(-20)} })
			d := tick()
			a, _ := d.Output["action"].(map[string]any)
			if body, _ := a["body"].(string); !strings.HasPrefix(body, "pull|level-b") {
				t.Fatalf("same-floor setup did not issue hold: %v", a)
			}
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
			if mode == "before retarget" {
				plan := planOf(t, tick().Output)
				step := plan["boss"].(map[string]any)
				if step["phase"] != "walking_to_boss" {
					t.Fatal(step["phase"])
				}
				waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": step["id"].(string) + "-w2"})
			}
			npc.Z = -23
			npc.PositionRevision++
			d = tick()
			a, _ = d.Output["action"].(map[string]any)
			body, _ := a["body"].(string)
			if !strings.HasPrefix(body, "abort|level-b") {
				t.Fatalf("did not release held party on floor change: %v %v", a, planOf(t, d.Output)["boss"])
			}
		})
	}
}
