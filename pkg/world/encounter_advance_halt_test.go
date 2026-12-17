package world

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// Khadgar, DMW 16 Dec 21:49-23:14: an advance that halts at a creature's
// aggro edge stands beside the next pull. On arrival that creature is pulled
// from there, even beyond areaYards, instead of reading another route into
// the same edge.
func TestAnAdvanceHaltedAtAnAggroEdgePullsThatCreature(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.X = 110
	o.Players["3"].X = 12
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 2})
	plan := settleAdvanceRoute(t, p, o, p.decide(observeSparseEncounter(t, p, o)), [3]float64{10, 10, 10}, [3]float64{110, 10, 10})
	to, _ := plan["advanceTo"].(map[string]any)
	if to == nil {
		t.Fatalf("want an advance: %+v", plan)
	}
	x := to["x"].(float64)
	if 110-x < 25 || 110-x > 40 {
		t.Fatalf("fixture: want the advance halted at the aggro edge, got x=%v", x)
	}
	child, _ := plan["child"].(string)
	// The party arrives at the halt point.
	for _, g := range []string{"4", "3"} {
		o.Players[g].X = float32(x)
		o.Players[g].PositionRevision++
	}
	waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": child})
	var reads int
	for i := 0; i < 10; i++ {
		time.Sleep(2 * time.Millisecond)
		d := p.decide(observeSparseEncounter(t, p, o))
		pl := planOf(t, d.Output)
		if planHistoryHas(pl, "advance_halt_pull", "") {
			return
		}
		a, _ := d.Output["action"].(map[string]any)
		switch {
		case a == nil:
		case a["capability"] == "instance_entry_status":
			rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
		case a["capability"] == "plan_route_leg":
			// Another advance toward the same edge.
			reads++
			t.Logf("history at the route read: %v", pl["history"])
			i = 10
		}
	}
	t.Fatalf("want the halting creature pulled on arrival, not another advance (route reads %d)", reads)
}

// Khadgar, DMW 16 Dec 21:49-23:14: the never-stop ladder fired its step rung
// 94 times with no fight between. A rung other than relog acts at most
// ladder_repeat_max (3) times per idle period; then the ladder moves on, and
// with every rung spent it notes ladder_exhausted.
func TestNeverStopStepRungDoesNotRepeatForever(t *testing.T) {
	src := strings.Replace(rangedRouteSource(t, ""), "local function decide(frame)",
		"local test_skew=0\nlocal function decide(frame)\ntest_skew=test_skew+4000\n"+
			"if frame.clock and frame.clock.monotonicMs then frame.clock.monotonicMs=frame.clock.monotonicMs+test_skew end", 1)
	src = strings.Replace(src, "body_pull_reasons={", "body_pull_reasons={},unused_body_pull_reasons={", 1)
	src = strings.Replace(src, "        if not target then plan_end(plan,reason);return end",
		"        if not target then return wait(reason) end", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.X, npc.Y = 55, 10
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "ns", "spellId": 3018, "settleMs": 0, "markIcon": 0, "maxAdvances": 0})
	o.Players["3"].X = 12
	onlyAnchor := func(x, y float64) []any {
		if (x-10)*(x-10)+(y-10)*(y-10) <= 8*8 {
			return []any{float64(10)}
		}
		return []any{}
	}
	steps, exhausted, exhaustedIdle, after := map[float64]bool{}, false, float64(-1), false
	for i := 0; i < 120 && !after; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		if a, _ := d.Output["action"].(map[string]any); a != nil {
			switch a["capability"] {
			case "ground_layers":
				settleSurvey(t, p, d, onlyAnchor)
				continue
			case "line_of_sight":
				settleSight(t, p, d, func(int) bool { return false })
				continue
			case "instance_entry_status":
				rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
				continue
			case "walkable_points":
				settleFlightpointDecision(t, p, d, behavior.ActionConfirmed, map[string]any{"points": []any{}})
				continue
			case "send_party_message", "set_raid_mark":
				settleSignal(t, p, d, behavior.ActionSettledUnverified)
			}
		}
		task, _ := d.Output["task"].(map[string]any)
		plan, _ := task["plan"].(map[string]any)
		hist, _ := plan["history"].([]any)
		for _, h := range hist {
			m, _ := h.(map[string]any)
			if m["event"] == "never_stop" && m["rung"] == "step" && exhaustedIdle < 0 {
				steps[m["n"].(float64)] = true
			}
			if m["event"] == "ladder_exhausted" && exhaustedIdle < 0 {
				exhausted, exhaustedIdle = true, m["idleMs"].(float64)
			}
			if m["event"] == "never_stop" && exhaustedIdle >= 0 {
				if idle := m["idleMs"].(float64); idle >= exhaustedIdle && idle <= exhaustedIdle+60000 {
					after = true
				}
			}
		}
	}
	if !exhausted {
		t.Fatalf("want the ladder to note ladder_exhausted after its rungs are spent; step fired %d times", len(steps))
	}
	if len(steps) > 3 {
		t.Fatalf("want the step rung at most 3 times before the ladder is exhausted, got %d", len(steps))
	}
	if !after {
		t.Fatalf("want some rung to act within 60 s of ladder_exhausted (Joel's 60 s rule)")
	}
}
