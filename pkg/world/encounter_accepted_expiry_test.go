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

// The live case (WSG 16 Dec, Grukmar): a written PvP-trinket fear_break
// (42292) whose result never arrived. It stops gating after the default
// control bound (6 s): the body is no longer held, and Lua's own next choice
// goes out as a distinct new press (whether it presses the trinket again is
// Lua's decision, not this gate's).
func TestAcceptedFearBreakWithoutAnOutcomeStopsGatingAfterItsBound(t *testing.T) {
	p, obs := controlBreakWarrior(t)
	delete(obs.Spells, "18499")
	obs.Players[fallbackGUID(fallbackSelf)].RaceKnown, obs.Players[fallbackGUID(fallbackSelf)].RaceId = true, 4
	selfControlAura(obs, 853, 12, 20000)
	pvpTrinket(obs, true)
	d := p.decide(p.observe(obs))
	if a, _ := d.Output["action"].(map[string]any); a["capability"] != "fear_break" || a["spellId"] != float64(42292) {
		t.Fatal("stunned body did not press its PvP trinket", d.Output)
	}
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id,
		Outcome: behavior.ActionTransportAccepted, Payload: map[string]any{"capability": "fear_break", "transport_written": true, "self_guid": "4"}}}); err != nil {
		t.Fatal(err)
	}
	if out, a := peelAction(t, p, obs); a != nil {
		t.Fatal("a fresh accepted fear_break should still hold the body", out)
	}
	time.Sleep(6200 * time.Millisecond)
	peelAction(t, p, obs) // first sight of the row's age past the bound
	out, a := peelAction(t, p, obs)
	if a == nil {
		t.Fatalf("an expired accepted fear_break still gates a new press: %+v", out)
	}
	found := false
	for _, r := range out["retainedUnknownActions"].([]any) {
		if m, _ := r.(map[string]any); m != nil && m["action_id"] == fallbackGUID(id) && m["custody"] == "expired_unverified" {
			found = true
		}
	}
	if !found {
		t.Fatalf("the expired fear_break is not retained as expired_unverified: %+v", out["retainedUnknownActions"])
	}
	if rows := p.host.Outstanding(); len(rows) != 1 || rows[0].ActionID != id || rows[0].Outcome != behavior.ActionTransportAccepted {
		t.Fatalf("the original custody was altered: %+v", rows)
	}
}

// Tyrande, review of 964: a resurrect is a 10 s cast. Its accepted row still
// holds the body at 8 s, so Lua never presses into a running cast.
func TestAcceptedResurrectStillGatesThroughItsCast(t *testing.T) {
	p, o, _ := automaticPriestResurrection(t)
	d := p.decide(observeSparseEncounter(t, p, o))
	if a, _ := d.Output["action"].(map[string]any); a["capability"] != "resurrect" {
		t.Fatal(d.Output)
	}
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id,
		Outcome: behavior.ActionTransportAccepted, Payload: map[string]any{"capability": "resurrect", "transport_written": true, "self_guid": "4", "target_guid": "3"}}}); err != nil {
		t.Fatal(err)
	}
	p.decide(observeSparseEncounter(t, p, o)) // start the row's age
	time.Sleep(8200 * time.Millisecond)
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if a, _ := out["action"].(map[string]any); a != nil {
		t.Fatalf("an 8 s old accepted resurrect stopped holding the body mid-cast: %+v", a)
	}
	rows, _ := out["retainedUnknownActions"].([]any)
	for _, r := range rows {
		if m, _ := r.(map[string]any); m != nil && m["custody"] == "expired_unverified" {
			t.Fatalf("the resurrect expired mid-cast: %+v", m)
		}
	}
}
