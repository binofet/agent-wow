package world

import (
	"context"
	"strings"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// DMW 16 Dec 16:33: the tank was revived at the entrance, 500 yd from the
// party; neither saw the other and the plan gathered at the entrance for
// ever. A leader that observes no party member for regroup_unseen_ms walks
// to where the party was last seen and anchors there.
func TestLeaderPlanWalksToThePartyItCannotSee(t *testing.T) {
	src := strings.Replace(rangedRouteSource(t, ""), "regroup_unseen_ms=20000", "regroup_unseen_ms=0", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	delete(o.Targets, fallbackGUID(fallbackNPC))
	o.Players["3"].X, o.Players["3"].Y = 12, 10
	p.decide(observeSparseEncounter(t, p, o)) // the party seen at (12,10)
	// Revived far away: the leader no longer sees any member.
	o.Players["4"].X, o.Players["4"].Y = 200, 10
	o.Players["3"].Present = false
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "rg", "spellId": 3018, "settleMs": 0, "markIcon": 0, "maxAdvances": 0})
	var walk, plan map[string]any
	for i := 0; i < 8 && walk == nil; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		task, _ := d.Output["task"].(map[string]any)
		if x, _ := task["plan"].(map[string]any); x != nil {
			plan = x
		}
		if task["kind"] == "go_to" {
			walk = task
		}
		if a, _ := d.Output["action"].(map[string]any); a != nil && (a["capability"] == "send_party_message" || a["capability"] == "set_raid_mark") {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
	}
	if walk == nil {
		t.Fatalf("want the leader to walk back to the unseen party: %+v", plan)
	}
	dest, _ := walk["destination"].(map[string]any)
	if x, _ := dest["x"].(float64); x < 11 || x > 13 {
		t.Fatalf("want the walk to the party's last-known spot (12,10): %v", walk)
	}
	if !planHistoryHas(plan, "regroup_walk", "") {
		t.Fatalf("want the regroup noted: %+v", plan)
	}
}

// A leader that still sees a member does not walk off: the ordinary gather
// handles stragglers.
func TestLeaderPlanSeeingAMemberDoesNotRegroupWalk(t *testing.T) {
	src := strings.Replace(rangedRouteSource(t, ""), "regroup_unseen_ms=20000", "regroup_unseen_ms=0", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	delete(o.Targets, fallbackGUID(fallbackNPC))
	o.Players["3"].X, o.Players["3"].Y = 60, 10
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "rg", "spellId": 3018, "settleMs": 0, "markIcon": 0, "maxAdvances": 0})
	for i := 0; i < 8; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		task, _ := d.Output["task"].(map[string]any)
		if x, _ := task["plan"].(map[string]any); x != nil && planHistoryHas(x, "regroup_walk", "") {
			t.Fatalf("want no regroup walk while a member is seen: %+v", x)
		}
		if a, _ := d.Output["action"].(map[string]any); a != nil && (a["capability"] == "send_party_message" || a["capability"] == "set_raid_mark") {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
	}
}
