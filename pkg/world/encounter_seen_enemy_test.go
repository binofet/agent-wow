package world

import (
	"testing"

	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// rememberedEvent is the plan's advance_to_remembered note, or nil.
func rememberedEvent(plan map[string]any) map[string]any {
	history, _ := plan["history"].([]any)
	for _, raw := range history {
		if h, _ := raw.(map[string]any); h["event"] == "advance_to_remembered" {
			return h
		}
	}
	return nil
}

// Khadgar, 17 Dec 00:41: in DMW Prince Tortheldrin was seen alive earlier,
// then out of view; every later plan ended nothing_left_to_advance_toward
// 220 yd from him. A clear with nothing in view advances toward the nearest
// enemy remembered alive on this visit before it explores.
func TestLeaderPlanAdvancesTowardARememberedEnemy(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Players["3"].X = 12
	g := fallbackGUID(fallbackNPC)
	o.Targets[g].X = 200 // observed alive, far outside the area
	p.decide(observeSparseEncounter(t, p, o))
	delete(o.Targets, g) // then out of view
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 3})
	plan := planOf(t, p.decide(observeSparseEncounter(t, p, o)).Output)
	e := rememberedEvent(plan)
	if e == nil || e["guid"] != g {
		t.Fatalf("want an advance toward the remembered enemy %s: %+v", g, plan["history"])
	}
	if goal, _ := e["goal"].(map[string]any); goal == nil || goal["x"].(float64) != 200 {
		t.Fatalf("want the goal at its last observed position: %+v", e)
	}
	if plan["stage"] == "end" || plan["result"] != nil {
		t.Fatalf("want the plan advancing, not ended: %+v", plan)
	}
}

// Only enemies observed alive are remembered: one observed dead is dropped,
// and one whose last-seen spot this body reaches without seeing it is gone.
func TestLeaderPlanForgetsDeadAndMissingEnemies(t *testing.T) {
	for _, name := range []string{"observed dead", "spot empty"} {
		t.Run(name, func(t *testing.T) {
			p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
			o.Players["3"].X = 12
			g := fallbackGUID(fallbackNPC)
			npc := o.Targets[g]
			decide := func() { p.decide(observeSparseEncounter(t, p, o)) }
			if name == "observed dead" {
				npc.X = 200
				decide()
				npc.Alive = proto.Bool(false)
			} else {
				npc.X = o.Players["4"].X + 8 // within remembered_gone_yards of this body
				decide()
				delete(o.Targets, g)
			}
			decide()
			waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 3})
			plan := planOf(t, p.decide(observeSparseEncounter(t, p, o)).Output)
			if e := rememberedEvent(plan); e != nil {
				t.Fatalf("an enemy not alive any more was walked toward: %+v", e)
			}
		})
	}
}

// Khadgar, 17 Dec: the anchor's explore ring exhausted is not the wing
// explored out. Here every route the ring tries is refused; the next plan
// does not walk the same ring again but explores from the frontier, and no
// plan ends nothing_left_to_advance_toward meanwhile.
func TestLeaderPlanExploresPastAnExhaustedRing(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	delete(o.Targets, fallbackGUID(fallbackNPC))
	o.Players["3"].X = 12
	p.decide(observeSparseEncounter(t, p, o))
	start := func(id string) {
		waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": id, "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 20})
	}
	start("adv1")
	plans := 1
	for i := 0; i < 400; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		plan := planOf(t, d.Output)
		history, _ := plan["history"].([]any)
		for _, raw := range history {
			if h, _ := raw.(map[string]any); h["event"] == "explore" && h["frontier"] == true {
				return
			}
		}
		if plan["result"] == "nothing_left_to_advance_toward" {
			t.Fatalf("plan %d ended explored out with the frontier unexplored: %+v", plans, history)
		}
		if plan["stage"] == "end" || plan["result"] != nil {
			if plans == 3 {
				t.Fatalf("no frontier explore in %d plans: %+v", plans, plan)
			}
			plans++
			start("adv" + string(rune('0'+plans)))
			continue
		}
		a, _ := d.Output["action"].(map[string]any)
		switch {
		case a == nil:
		case a["capability"] == "instance_entry_status":
			rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
		case a["capability"] == "plan_route_leg":
			rangedReadReceipt(t, p, d, nil, behavior.ActionFailed) // every route refused
		default:
			settleRangedBody(t, p, d, behavior.ActionSettledUnverified)
		}
	}
	t.Fatal("no frontier explore within the bound")
}
