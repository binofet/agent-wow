package world

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// Live in Dire Maul West a ranged_pull child sat for minutes after a confirmed
// cast GO whose target never came, and the clear plan waited on it forever.
// The plan cancels its own stuck pull child and keeps going; that is not an
// owner cancel, so the plan does not end.
func TestLeaderPlanCancelsAStuckPullChildAndContinues(t *testing.T) {
	source := strings.Replace(readEncounterBundle(t), "pull_child_ms=45000", "pull_child_ms=1", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, withClassModules(source))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "clear1", "spellId": 3018, "settleMs": 0})
	o.Players["3"].X = 12
	settleSignal(t, p, p.decide(observeSparseEncounter(t, p, o)), behavior.ActionSettledUnverified) // mark
	settleSignal(t, p, p.decide(observeSparseEncounter(t, p, o)), behavior.ActionSettledUnverified) // pull announcement
	p.decide(observeSparseEncounter(t, p, o))
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if task, _ := out["task"].(map[string]any); task == nil || task["kind"] != "ranged_pull" {
		t.Fatalf("want the pull child: %+v", out)
	}
	// The child never finishes; the plan's watchdog cancels it.
	var plan map[string]any
	for i := 0; i < 6; i++ {
		time.Sleep(5 * time.Millisecond)
		out = p.decide(observeSparseEncounter(t, p, o)).Output
		if plan = planOf(t, out); plan["child"] == nil {
			break
		}
	}
	fired := false
	for _, h := range plan["history"].([]any) {
		if e, _ := h.(map[string]any); e["event"] == "pull_child_watchdog" {
			fired = true
		}
	}
	if !fired || plan["child"] != nil || plan["stage"] == "end" || plan["result"] != nil {
		t.Fatalf("stuck pull child was not canceled, or the plan ended: %+v", plan)
	}
}
