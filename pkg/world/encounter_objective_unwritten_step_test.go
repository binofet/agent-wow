package world

import (
	"context"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
)

func objectiveRetainsAction(value any, id uint64, outcome string) bool {
	switch v := value.(type) {
	case map[string]any:
		if v["action_id"] == fallbackGUID(id) && v["outcome"] == outcome {
			return true
		}
		for _, x := range v {
			if objectiveRetainsAction(x, id, outcome) {
				return true
			}
		}
	case []any:
		for _, x := range v {
			if objectiveRetainsAction(x, id, outcome) {
				return true
			}
		}
	}
	return false
}

func TestObjectiveUnwrittenExpiredMovementRequestsFreshStep(t *testing.T) {
	for _, kind := range []string{"known_no_write", "unknown", "transport_outcome_unknown", "ambiguous", "wrong_visit", "wrong_band"} {
		t.Run(kind, func(t *testing.T) {
			p, obs := leadObjectiveFixture(t, fallbackSelf)
			obs.MeleeKnown, obs.Spells = true, nil
			target := fallbackGUID(fallbackNPC)
			objectiveTick(t, p, obs, "guardian_selected")
			first := objectiveTick(t, p, obs, "waiting_for_action_receipt")
			id, err := p.host.ReserveAction(first)
			if err != nil {
				t.Fatal(err)
			}
			outcome, phase := behavior.ActionSettledUnverified, "dispatch_unconfirmed_no_retry"
			if kind == "unknown" {
				outcome, phase = behavior.ActionUnknown, "transport_unconfirmed_no_retry"
			}
			payload := map[string]any{"capability": "approach_target", "target_guid": target,
				"policy_request_id": first.Output["actionRequestId"], "transport_written": false, "phase": phase}
			if kind == "transport_outcome_unknown" {
				payload["transport_outcome_unknown"] = true
			}
			if kind == "ambiguous" {
				payload["correlation_ambiguous"] = true
			}
			_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
				SessionID: fallbackSession, ActionID: id, Outcome: outcome,
				Payload: payload,
			}})
			if err != nil {
				t.Fatal(err)
			}
			obs.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: fallbackNPC, VisitId: 1, RangeYards: 3.5, RequireLos: true}
			d := p.decide(observeSparseEncounter(t, p, obs))
			if d.Output["action"] != nil {
				t.Fatal("unresolved check was replayed before native expiry", d.Output)
			}
			obs.TargetMovement.Phase = "awaiting_movement_decision"
			if kind == "wrong_visit" {
				obs.TargetMovement.VisitId = 2
			}
			if kind == "wrong_band" {
				obs.TargetMovement.RangeYards = 30
			}
			d = p.decide(observeSparseEncounter(t, p, obs))
			a, _ := d.Output["action"].(map[string]any)
			if kind != "known_no_write" {
				if a != nil {
					t.Fatal("uncertain or foreign movement state authorized a repeat", d.Output)
				}
				return
			}
			if a["capability"] != "approach_target" || a["targetGuid"] != target || a["rangeYards"] != float64(3.5) || a["requireLos"] != true ||
				d.Output["actionRequestId"] == nil || d.Output["actionRequestId"] == first.Output["actionRequestId"] {
				t.Fatal("known unwritten expired intent waited for an impossible future completion", d.Output)
			}
			newID, err := p.host.ReserveAction(d)
			if err != nil || newID == id {
				t.Fatal("new movement decision lost its distinct reservation", newID, err)
			}
			state, err := p.host.State(context.Background())
			if err != nil || !objectiveRetainsAction(state.Checkpoint, id, "settled_unverified") {
				t.Fatal("known old no-write result was discarded", err)
			}
			if next := p.decide(observeSparseEncounter(t, p, obs)); next.Output["action"] != nil {
				t.Fatal("new reserved step replayed without its own result", next.Output)
			}
		})
	}
}
