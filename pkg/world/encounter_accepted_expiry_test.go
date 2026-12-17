package world

import (
	"strings"
	"testing"
	"time"

	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// Khadgar, 16 Dec (943's stuck-heal lesson in a new place): an own
// transport_accepted row whose result never arrives must not gate the body
// forever. After its capability's bound it is retained custody
// "expired_unverified" (not success, not failure, never replayed), and Lua
// decides a distinct new press. The host ledger row is left as it was.
func TestAcceptedApproachWithoutAnOutcomeStopsGatingAfterItsBound(t *testing.T) {
	intent := strings.Replace(patrolPullIntent, `return {role="tank",`, `return {acceptedExpiryMs={approach_target=300},role="tank",`, 1)
	p, o := patrolPullFixtureIntent(t, intent)
	waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": "patrol-first-pull"})
	target := fallbackGUID(fallbackNPC + 1)
	delete(o.Targets, fallbackGUID(fallbackNPC))
	o.Targets[target].X = 90
	o.Targets[target].Trajectory = &worldv1.CreatureTrajectory{Known: true, Stopped: true}
	waitTaskCommand(t, p, map[string]any{"task": "engage", "id": "approach-owner", "targetGuid": target})
	d := p.decide(observeRanged(t, p, o, true))
	if a, _ := d.Output["action"].(map[string]any); a["capability"] != "approach_target" {
		t.Fatal(d.Output)
	}
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id,
		Outcome: behavior.ActionTransportAccepted, Payload: map[string]any{"capability": "approach_target", "transport_written": true,
			"self_guid": "4", "target_guid": target, "visit_id": "1"}}}); err != nil {
		t.Fatal(err)
	}
	// Within the bound the accepted approach is still in flight.
	if a, _ := p.decide(observeRanged(t, p, o, true)).Output["action"].(map[string]any); a["capability"] == "approach_target" {
		t.Fatal("a fresh accepted approach should still be in flight", a)
	}
	time.Sleep(400 * time.Millisecond)
	p.decide(observeRanged(t, p, o, true)) // first sight of the row's age past the bound
	next := p.decide(observeRanged(t, p, o, true))
	a, _ := next.Output["action"].(map[string]any)
	if a["capability"] != "approach_target" || a["targetGuid"] != target {
		t.Fatalf("an expired accepted approach still gates a new press: %+v", next.Output)
	}
	rows, _ := next.Output["retainedUnknownActions"].([]any)
	found := false
	for _, r := range rows {
		if m, _ := r.(map[string]any); m != nil && m["action_id"] == fallbackGUID(id) && m["custody"] == "expired_unverified" {
			found = true
		}
	}
	if !found {
		t.Fatalf("the expired row is not retained as expired_unverified: %+v", rows)
	}
	// The original reservation is neither removed nor replayed.
	out := p.host.Outstanding()
	if len(out) != 1 || out[0].ActionID != id || out[0].Outcome != behavior.ActionTransportAccepted {
		t.Fatalf("the original custody was altered: %+v", out)
	}
}
