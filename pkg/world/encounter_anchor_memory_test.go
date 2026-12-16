package world

import (
	"context"
	"strings"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

func anchorMemoryPolicy(t *testing.T, tuning ...string) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	src := rangedRouteSource(t, "")
	for i := 0; i+1 < len(tuning); i += 2 {
		src = strings.Replace(src, tuning[i], tuning[i+1], 1)
	}
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	p.decide(observeSparseEncounter(t, p, o))
	o.Players["3"].X = 12
	return p, o
}

// Run decisions, settling the plan's signals, until want(plan, action) or n.
func runPlan(t *testing.T, p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse, n int, want func(map[string]any, map[string]any) bool) map[string]any {
	t.Helper()
	var plan map[string]any
	for i := 0; i < n; i++ {
		time.Sleep(3 * time.Millisecond)
		d := p.decide(observeSparseEncounter(t, p, o))
		a, _ := d.Output["action"].(map[string]any)
		if task, _ := d.Output["task"].(map[string]any); task != nil {
			if x, _ := task["plan"].(map[string]any); x != nil {
				plan = x
			}
		}
		if a != nil && (a["capability"] == "send_party_message" || a["capability"] == "set_raid_mark" || a["capability"] == "movement_owner") {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
		if want(plan, a) {
			return plan
		}
	}
	return plan
}

// Khadgar, DMW 16 Dec 15:20: each new plan in the pocket started with empty
// skips and re-failed the same packs. A target an earlier plan skipped from
// this anchor starts skipped, so the new plan advances at once.
func TestNewPlanStartsWithTheTargetsAnEarlierPlanFoundUnreachable(t *testing.T) {
	p, o := anchorMemoryPolicy(t, "pull_child_ms=45000", "pull_child_ms=0")
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "one", "spellId": 3018, "settleMs": 0})
	plan := runPlan(t, p, o, 80, func(pl, _ map[string]any) bool {
		return pl != nil && planHistoryHas(pl, "target_skipped_after_timeout", "")
	})
	if !planHistoryHas(plan, "target_skipped_after_timeout", "") {
		t.Fatalf("want the first plan to skip its target: %+v", plan)
	}
	waitTaskCommand(t, p, map[string]any{"task": "cancel_plan", "id": "one"})
	runPlan(t, p, o, 20, func(pl, _ map[string]any) bool { return pl != nil && pl["stage"] == "ended" })
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "two", "spellId": 3018, "settleMs": 0, "maxAdvances": 1})
	advanced := false
	plan = runPlan(t, p, o, 20, func(pl, a map[string]any) bool {
		if pl != nil && pl["id"] == "two" && planHistoryHas(pl, "pull_planned", "") {
			return true
		}
		advanced = a != nil && a["capability"] == "instance_entry_status"
		return advanced
	})
	if !advanced || !planHistoryHas(plan, "anchor_memory_read", "") {
		t.Fatalf("want the second plan to start with the remembered skip and advance: %+v", plan)
	}
}

// An anchor where a plan ran with no pull is dead: a later plan starting
// there advances first instead of retrying.
func TestNewPlanAtADeadAnchorAdvancesFirst(t *testing.T) {
	p, o := anchorMemoryPolicy(t, "dead_anchor_ms=120000", "dead_anchor_ms=0")
	delete(o.Targets, fallbackGUID(fallbackNPC)) // nothing in the area
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "one", "spellId": 3018, "settleMs": 0, "markIcon": 0})
	runPlan(t, p, o, 6, func(pl, _ map[string]any) bool { return pl != nil && pl["result"] != nil })
	waitTaskCommand(t, p, map[string]any{"task": "cancel_plan", "id": "one"})
	runPlan(t, p, o, 6, func(pl, _ map[string]any) bool { return false })
	// A pack is seen in the area now; the anchor is still dead.
	o2 := leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)] = o2.Targets[fallbackGUID(fallbackNPC)]
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "two", "spellId": 3018, "settleMs": 0, "markIcon": 0, "maxAdvances": 1})
	advanced := false
	plan := runPlan(t, p, o, 20, func(pl, a map[string]any) bool {
		if pl != nil && pl["id"] == "two" && planHistoryHas(pl, "pull_planned", "") {
			return true
		}
		advanced = a != nil && a["capability"] == "instance_entry_status"
		return advanced
	})
	if !advanced || !planHistoryHas(plan, "dead_anchor_advance", "") {
		t.Fatalf("want the plan at a dead anchor to advance first: %+v", plan)
	}
}

func wantPullNotDeadAdvance(t *testing.T, p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse, why string) {
	t.Helper()
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "two", "spellId": 3018, "settleMs": 0, "markIcon": 0, "maxAdvances": 1})
	plan := runPlan(t, p, o, 20, func(pl, a map[string]any) bool {
		return pl != nil && pl["id"] == "two" && (planHistoryHas(pl, "pull_planned", "") || planHistoryHas(pl, "dead_anchor_advance", ""))
	})
	if planHistoryHas(plan, "dead_anchor_advance", "") || !planHistoryHas(plan, "pull_planned", "") {
		t.Fatalf("%s: want the pull, not a dead-anchor advance: %+v", why, plan)
	}
}

// Grommash, review of 945: a fresh copy of the instance has the same
// creature guids. Entering the map from another map forgets what was
// learned in the old copy.
func TestEnteringTheMapAgainForgetsItsAnchorMemory(t *testing.T) {
	p, o := anchorMemoryPolicy(t, "dead_anchor_ms=120000", "dead_anchor_ms=0")
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	delete(o.Targets, fallbackGUID(fallbackNPC))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "one", "spellId": 3018, "settleMs": 0, "markIcon": 0})
	runPlan(t, p, o, 6, func(pl, _ map[string]any) bool { return pl != nil && pl["result"] != nil })
	// Out to another map and back in: a new copy.
	o.MapId = proto.Uint32(1)
	p.decide(observeSparseEncounter(t, p, o))
	o.MapId = proto.Uint32(0)
	p.decide(observeSparseEncounter(t, p, o))
	o.Targets[fallbackGUID(fallbackNPC)] = npc
	wantPullNotDeadAdvance(t, p, o, "fresh copy")
}

// Grommash, review of 945: time spent gathering (waiting for the party)
// is not "nothing to pull here".
func TestAPlanThatOnlyWaitedLeavesNoDeadAnchor(t *testing.T) {
	p, o := anchorMemoryPolicy(t, "dead_anchor_ms=120000", "dead_anchor_ms=0")
	o.Players["3"].X = 60 // the party is not here yet
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "one", "spellId": 3018, "settleMs": 0, "markIcon": 0})
	runPlan(t, p, o, 6, func(pl, _ map[string]any) bool { return false })
	waitTaskCommand(t, p, map[string]any{"task": "cancel_plan", "id": "one"})
	runPlan(t, p, o, 20, func(pl, _ map[string]any) bool { return pl != nil && pl["stage"] == "ended" })
	o.Players["3"].X = 12
	wantPullNotDeadAdvance(t, p, o, "waited only")
}
