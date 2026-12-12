package world

import (
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// Live in Dire Maul West a healer's repeated presses of one heal stayed
// transport_accepted forever (their server results could not all be
// correlated), and every #frame.pending==0 gate held him: no follow
// formation, so the leader plan reverted its anchor for him again and again.
// A written spell press pending past any cast time is retained custody, never
// removed or replayed, and no longer locks following.
func TestStaleWrittenSpellPressStopsLockingFollowFormation(t *testing.T) {
	p, o := stationaryBuffPolicy(t), stationaryBuffObservation(t, false)
	d := stationaryBuffDecision(t, p, o, false, 1000)
	a, _ := d.Output["action"].(map[string]any)
	if a["capability"] != "buff" {
		t.Fatalf("want an instant buff press: %+v", d.Output)
	}
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id,
		Outcome: behavior.ActionTransportAccepted, Payload: map[string]any{"capability": "buff", "policy_request_id": d.Output["actionRequestId"], "transport_written": true}}}); err != nil {
		t.Fatal(err)
	}
	// The buff is now up and the leader walks away; no server result ever
	// arrives for the written press.
	o.Support.PlayerAuras[0].Auras = []*actionsv1.ObservedAura{{SpellId: 10951, Positive: true}}
	o.Players["3"].X, o.Navigation.FollowOwner.X = 40, 40
	if goal, _ := stationaryBuffDecision(t, p, o, false, 2000).Output["followFormation"].(map[string]any); goal != nil {
		t.Fatalf("a fresh written press must still hold the body: %+v", goal)
	}
	out := stationaryBuffDecision(t, p, o, false, 8000).Output
	if goal, _ := out["followFormation"].(map[string]any); goal == nil || goal["hold"] == true {
		t.Fatalf("a stale written press still locks following: %+v", out)
	}
	state, err := p.host.State(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Pending) != 1 || state.Pending[0].ActionID != id || state.Pending[0].Outcome != behavior.ActionTransportAccepted {
		t.Fatalf("the original press custody was altered: %+v", state.Pending)
	}
}
