package world

import (
	"context"
	"fmt"
	"strings"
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
	// Grommash, review of 971: release 18 reports nearbyCreaturesComplete
	// false, and the spot-empty drop must not wait for it.
	for _, name := range []string{"observed dead", "spot empty", "spot empty, coverage incomplete"} {
		t.Run(name, func(t *testing.T) {
			p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
			o.Players["3"].X = 12
			g := fallbackGUID(fallbackNPC)
			npc := o.Targets[g]
			// The full observation (EmitUnpopulated), as live: an explicit
			// nearbyCreaturesComplete false reaches Lua.
			decide := func() { p.decide(p.observe(o)) }
			if name == "observed dead" {
				npc.X = 200
				decide()
				npc.Alive = proto.Bool(false)
			} else {
				npc.X = o.Players["4"].X + 8 // within remembered_gone_yards of this body
				decide()
				delete(o.Targets, g)
				o.NearbyCreaturesComplete = name == "spot empty"
			}
			decide()
			waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 3})
			plan := planOf(t, p.decide(p.observe(o)).Output)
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

// Grommash, review of 971: tries count per map visit, not per plan. A ghost
// (an enemy remembered whose spot the party never reaches) is walked toward
// at most remembered_tries times however many plans start; then they explore.
func TestLeaderPlanWalksTowardAGhostAFewTimesAVisit(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Players["3"].X = 12
	g := fallbackGUID(fallbackNPC)
	o.Targets[g].X = 200
	p.decide(observeSparseEncounter(t, p, o))
	delete(o.Targets, g)
	p.decide(observeSparseEncounter(t, p, o))
	walks, explored := 0, false
	for i := 0; i < 6; i++ {
		id := "ghost" + string(rune('0'+i))
		waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": id, "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 3})
		d := p.decide(observeSparseEncounter(t, p, o))
		plan := planOf(t, d.Output)
		if plan["id"] != id {
			t.Fatalf("fixture: plan %v still active, want %s: %+v", plan["id"], id, plan)
		}
		if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "instance_entry_status" {
			rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
		}
		if rememberedEvent(plan) != nil {
			walks++
		} else if planHistoryHas(plan, "explore", "") {
			explored = true
		}
		waitTaskCommand(t, p, map[string]any{"task": "cancel_plan", "id": id})
		for j := 0; j < 20; j++ {
			task, _ := decideSettling(t, p, o).Output["task"].(map[string]any)
			if task["plan"] == nil {
				break
			}
		}
	}
	if walks == 0 || walks > 3 || !explored {
		st, _ := p.host.State(context.Background())
		cs := fmt.Sprint(st.Checkpoint)
		if i := strings.Index(cs, "enemies:"); i >= 0 {
			cs = cs[i:]
		}
		t.Logf("%.400s", cs)
		t.Fatalf("want 1-3 walks toward the ghost in six plans, then explore: %d walks, explored %v", walks, explored)
	}
}

// Grommash, review of 971: on release 18 a still-present enemy can be
// missing from the observed targets. A walk toward its remembered spot must
// still stop outside its aggro range plus advance_clear_yards, not walk into
// it and body-pull its group.
func TestLeaderPlanRememberedWalkStopsOutsideItsAggroRange(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Players["3"].X = 12
	g := fallbackGUID(fallbackNPC)
	o.Targets[g].X = 80 // seen alive 70 yd away
	p.decide(observeSparseEncounter(t, p, o))
	delete(o.Targets, g) // present in game, missing from the targets
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 3})
	d := p.decide(observeSparseEncounter(t, p, o))
	if e := rememberedEvent(planOf(t, d.Output)); e == nil {
		t.Fatalf("fixture: want a remembered walk: %+v", planOf(t, d.Output)["history"])
	}
	plan := settleAdvanceRoute(t, p, o, d, [3]float64{10, 10, 10}, [3]float64{80, 10, 10})
	to, _ := plan["advanceTo"].(map[string]any)
	// The tightest aggro the plan uses is 5 yd plus its margin; with
	// advance_clear_yards (8) a stop must be at least 13 yd short.
	if to == nil || to["x"].(float64) > 80-13 {
		t.Fatalf("want the walk to stop outside the remembered enemy's aggro range: advanceTo %+v %+v", to, plan["history"])
	}
}

// Seen on a lower floor and no longer visible from above. Walking over
// the same horizontal coordinates cannot prove that room is empty.
func TestLeaderPlanRemembersEnemyOnAnotherFloor(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Players["3"].X = 12
	g := fallbackGUID(fallbackNPC)
	o.Targets[g].X, o.Targets[g].Z = 20, -48
	p.decide(observeSparseEncounter(t, p, o))
	delete(o.Targets, g)
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 3})
	d := p.decide(observeSparseEncounter(t, p, o))
	if e := rememberedEvent(planOf(t, d.Output)); e == nil || e["guid"] != g {
		t.Fatal("forgot the unseen enemy on a different floor")
	}
	plan := settleAdvanceRoute(t, p, o, d, [3]float64{10, 10, 10}, [3]float64{70, 10, -20}, [3]float64{20, 10, -48})
	for _, raw := range plan["history"].([]any) {
		h := raw.(map[string]any)
		if h["event"] == "advance_route" && h["otherFloor"] == true {
			return
		}
	}
	t.Fatalf("want a route to the lower floor: %+v", plan["history"])
}

func TestRememberedEnemiesBoundAnEntireObservation(t *testing.T) {
	host := urgencyModule(t, "encounter-tasks.lua", `
        module.plan_tuning.remembered_max=2
        local o={mapId=429,visitId="1",selfGuid="4",players={},targets={}}
        for i=1,6 do
            o.targets[tostring(100+i)]={present=true,aliveKnown=true,alive=true,attackable=true,
                factionTemplateHostileToSelf=true,positionKnown=true,mapKnown=true,mapId=429,x=10*i,y=0,z=0}
        end
        module.on_event({kind="encounter_observation",value=o})
        local n=0
        for _ in pairs(module.export_state().data.explored.enemies) do n=n+1 end
        return {count=n}`)
	d, err := host.Decide(context.Background(), map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if d.Output["count"] != float64(2) {
		t.Fatalf("remembered_max should apply on the first observation, got %v", d.Output)
	}
}
