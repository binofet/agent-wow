package world

import (
	"testing"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

func TestOwnerGoalEntryNoSafePrefixReturnsToPlannerThroughCanonicalTask(t *testing.T) {
	p, o, _ := ownerGoalPolicy(t)
	g := registerOwnerGoal(t, p, o)
	original := g["plannerRequest"].(map[string]any)["id"]
	plan := ownerGoalCommand("goal_plan")
	plan["plannerRequestId"] = original
	plan["command"] = map[string]any{"task": "enter_instance", "id": "entry-child", "ownerGuid": "3", "destinationMapId": float64(429), "allowedTriggerIds": []any{float64(3186)}}
	waitTaskCommand(t, p, plan)
	d := pullAction(t, p, o, "instance_entry_status")
	rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
	d = pullAction(t, p, o, "area_trigger_reference")
	self := o.Players["4"]
	rangedReadReceipt(t, p, d, map[string]any{"sessionId": fallbackSession, "selfGuid": "4", "visitId": fallbackGUID(o.VisitId), "volumes": []any{map[string]any{
		"referenceOnly": true, "triggerId": float64(3186), "sourceMapId": float64(o.GetMapId()), "destinationMapId": float64(429), "x": float64(self.X + 100), "y": float64(self.Y), "z": float64(self.Z), "radius": float64(4),
	}}}, behavior.ActionConfirmed)
	d = pullAction(t, p, o, "area_trigger_observation")
	rangedReadReceipt(t, p, d, map[string]any{"sessionId": fallbackSession, "selfGuid": "4", "revision": "1", "pending": false}, behavior.ActionConfirmed)
	d = pullAction(t, p, o, "acquire_idle_interaction")
	state := rangedStatusReply(o)
	state["interactionOwner"] = "exploration"
	state["interactionLeaseRemainingMs"] = "30000"
	rangedReadReceipt(t, p, d, map[string]any{"token": "entry-token", "state": state}, behavior.ActionConfirmed)
	d = pullAction(t, p, o, "plan_route_leg")
	rangedReadReceipt(t, p, d, nil, behavior.ActionFailed)
	// The original lease is reconciled, not erased to unblock planning.
	d = pullAction(t, p, o, "instance_entry_status")
	rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	task, _ := out["task"].(map[string]any)
	goal, _ := out["goalIntent"].(map[string]any)
	request, _ := goal["plannerRequest"].(map[string]any)
	child, _ := goal["child"].(map[string]any)
	if task["id"] != "entry-child" || task["phase"] != "entry_refused_inspect_before_retry" || task["goalStatus"] != "blocked" || goal["phase"] != "planning" || request["reason"] != "child_navigation_blocked" || request["id"] == original || child["id"] != "entry-child" || out["action"] != nil {
		t.Fatal("canonical goal silently idled or retired the refused child", out)
	}
	nonce := request["id"]
	next := p.decide(observeSparseEncounter(t, p, o)).Output
	if next["goalIntent"].(map[string]any)["plannerRequest"].(map[string]any)["id"] != nonce {
		t.Fatal("same refusal minted repeated model requests", next)
	}
}
