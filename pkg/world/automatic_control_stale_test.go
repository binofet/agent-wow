package world

import (
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// A server refusal of automatic control on one exact target is an observed fact
// about that target, not a standing order to press the same spell at it again.
// After the realm rejects the polymorph, the mage must not re-press it at the
// rejected target even though the add remains a live threat.
func TestAutomaticControlDoesNotRetryServerRejectedTarget(t *testing.T) {
	p, o, _ := automaticControlFixture(t)
	o.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: fallbackNPC + 1, VisitId: 1, RangeYards: 30, RequireLos: true, Ready: true, Phase: "in_position"}
	d := p.decide(p.observe(o))
	a, _ := d.Output["action"].(map[string]any)
	if a["capability"] != "polymorph" {
		t.Fatal("no current control cast", d.Output)
	}
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	// The realm refuses the control press on this exact target (a terminal
	// failed outcome, e.g. an immune target). This is the code-12 case.
	_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionFailed,
		Payload: map[string]any{"capability": "polymorph", "target_guid": fallbackGUID(fallbackNPC + 1), "spell_id": 118}}})
	if err != nil {
		t.Fatal(err)
	}
	// The add is still attacking the party and in range. Automatic control must
	// not re-issue control at the refused target: neither re-bind to it nor act
	// on it (approach or cast). A refusal is a fact about the target, not an
	// order to keep pressing.
	out := p.decide(p.observe(o)).Output
	a, _ = out["action"].(map[string]any)
	if a != nil && a["targetGuid"] == fallbackGUID(fallbackNPC+1) &&
		(a["capability"] == "polymorph" || a["capability"] == "approach_target") {
		t.Fatal("automatic control re-acted on the server-rejected target", out)
	}
	status, _ := out["controlStatus"].(map[string]any)
	if status["targetGuid"] == fallbackGUID(fallbackNPC+1) {
		t.Fatal("automatic control re-bound the server-rejected target", out)
	}
}
