package world

import (
	"context"
	"strings"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// Khadgar, DMW 16 Dec 09:46-10:01 (c1127-c1129): fifteen minutes with no
// pull. Every plan kept trying: shots refused for line of sight, advances
// refused at the Ironbark paths, plans ended at anchor_in_patrol_path. Past
// the idle budget the plan climbs the never-stop ladder; its first rung
// ambushes the nearest observed patrol wherever it walks, even one too far
// for an ordinary ambush, and the plan reports the rung.
func TestClearAreaPastTheIdleBudgetInterceptsAPatrol(t *testing.T) {
	src := strings.Replace(rangedRouteSource(t, ""), "idle_budget_ms=60000", "idle_budget_ms=0", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	delete(o.Targets, fallbackGUID(fallbackNPC))
	o.Players["3"].X = 12
	c := addPatrol(o, 30, 70)
	o.Players["4"].X = -60
	walkPatrol(t, p, o, c, 30, patrolLoop()...)
	// Seen last 150 yd out: too far for the ordinary ambush.
	c.X, c.Y = 10, 160
	c.PositionRevision++
	o.Players["4"].X = 10
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "ns", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 0})
	var child, plan map[string]any
	for i := 0; i < 12 && child == nil; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		if task, _ := d.Output["task"].(map[string]any); task["kind"] == "ranged_pull" {
			child = task
		} else if task["kind"] == "clear_area" {
			plan, _ = task["plan"].(map[string]any)
		}
		if a, _ := d.Output["action"].(map[string]any); a != nil && (a["capability"] == "send_party_message" || a["capability"] == "set_raid_mark") {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
	}
	if child == nil || child["targetGuid"] != fallbackGUID(clearPatrolNPC) {
		t.Fatalf("want the never-stop ladder to intercept the patrol: %+v", plan)
	}
	if ambush, _ := child["ambush"].(map[string]any); ambush == nil || ambush["closing"] != true {
		t.Fatalf("want a closing ambush: %+v", child)
	}
	if !planHistoryHas(plan, "never_stop", "") {
		t.Fatalf("want the rung reported: %+v", plan)
	}
	if l, _ := plan["ladder"].(map[string]any); l == nil || l["rung"] != "intercept" {
		t.Fatalf("want plan.ladder to name the intercept rung: %+v", plan["ladder"])
	}
}
