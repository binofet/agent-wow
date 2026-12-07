package world

import (
	"context"
	"errors"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
)

func objectiveRejectedShotFixture(t *testing.T) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse, string, behavior.Decision) {
	t.Helper()
	p, obs := rangedLeadFixture(t)
	target := fallbackGUID(fallbackNPC + 1)
	rangedObjectiveTick(t, p, obs, "guardian_selected")
	aim := rangedObjectiveTick(t, p, obs, "waiting_for_action_receipt")
	settleRangedAim(t, p, aim, target, false)
	rangedReady(obs, fallbackNPC+1)
	shot := rangedObjectiveTick(t, p, obs, "waiting_for_action_receipt")
	a, _ := shot.Output["action"].(map[string]any)
	targets, _ := a["targets"].(map[string]any)
	if a["capability"] != "cast_spell" || a["spellId"] != float64(3018) || targets["objectGuid"] != target {
		t.Fatalf("fixture lacks exact initial Shoot press: %v", a)
	}
	return p, obs, target, shot
}

func rejectedObjectiveShotReceipt(t *testing.T, p *fallbackPolicyTest, shot behavior.Decision, target string) behavior.ActionReceipt {
	t.Helper()
	id, err := p.host.ReserveAction(shot)
	if err != nil {
		t.Fatal(err)
	}
	return behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionFailed,
		Payload: map[string]any{"capability": "cast_spell", "policy_request_id": shot.Output["actionRequestId"],
			"target_guid": target, "spell_id": 3018, "transport_written": true, "server_cast_go": false,
			"server_failure_known": true, "server_failure": 47, "phase": "server_rejected_no_replay"}}
}

func objectiveCheckpointRetainsRejectedPress(value any, failed behavior.ActionReceipt) bool {
	switch v := value.(type) {
	case map[string]any:
		p, _ := v["payload"].(map[string]any)
		if v["action_id"] == fallbackGUID(failed.ActionID) && v["outcome"] == "failed" &&
			p["policy_request_id"] == failed.Payload["policy_request_id"] && p["spell_id"] == float64(3018) &&
			p["target_guid"] == failed.Payload["target_guid"] && p["phase"] == "server_rejected_no_replay" &&
			p["server_failure_known"] == true && p["server_failure"] == float64(47) &&
			p["transport_written"] == true && p["server_cast_go"] == false {
			return true
		}
		for _, child := range v {
			if objectiveCheckpointRetainsRejectedPress(child, failed) {
				return true
			}
		}
	case []any:
		for _, child := range v {
			if objectiveCheckpointRetainsRejectedPress(child, failed) {
				return true
			}
		}
	}
	return false
}

func settleRejectedPairApproach(t *testing.T, p *fallbackPolicyTest, d behavior.Decision, target string) {
	t.Helper()
	a, _ := d.Output["action"].(map[string]any)
	maximum, _ := a["rangeYards"].(float64)
	if a["capability"] != "approach_target" || a["targetGuid"] != target || maximum <= 8 || maximum >= 29 || a["minRangeYards"] != float64(8) || a["requireLos"] != true {
		t.Fatal("same rejected LOS pair did not request real closer positioning within the legal band", d.Output)
	}
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
		SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionSettledUnverified,
		Payload: map[string]any{"capability": "approach_target", "target_guid": target,
			"policy_request_id": d.Output["actionRequestId"], "transport_written": false, "phase": "dispatch_unconfirmed_no_retry"},
	}})
	if err != nil {
		t.Fatal(err)
	}
}

func TestObjectiveRejectedRangedPullContinuesWithCorrectiveApproach(t *testing.T) {
	p, obs, target, shot := objectiveRejectedShotFixture(t)
	failed := rejectedObjectiveShotReceipt(t, p, shot, target)
	if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &failed}); err != nil {
		t.Fatal(err)
	}
	d := p.decide(observeRanged(t, p, obs, true))
	o, _ := d.Output["leadObjective"].(map[string]any)
	a, _ := d.Output["action"].(map[string]any)
	if o["phase"] == "pull_refused" || o["ended"] != nil || a["capability"] != "approach_target" || a["targetGuid"] != target {
		t.Fatalf("known rejected Shoot terminated or stalled active objective instead of corrective approach: objective=%v action=%v", o, a)
	}
	settleRejectedPairApproach(t, p, d, target)
	// The unchanged native ready view previously passed LOS while the realm
	// rejected this exact pair. It cannot authorize another Shoot by itself.
	d = rangedObjectiveTick(t, p, obs, "waiting_for_action_receipt")
	settleRejectedPairApproach(t, p, d, target)
	self := obs.Players["4"]
	self.X, self.PositionRevision = 1, self.PositionRevision+1
	rangedReady(obs, fallbackNPC+1)
	d = rangedObjectiveTick(t, p, obs, "waiting_for_action_receipt")
	settleRangedAim(t, p, d, target, false) // fresh endpoints require their own check
	d = rangedObjectiveTick(t, p, obs, "waiting_for_action_receipt")
	a, _ = d.Output["action"].(map[string]any)
	targets, _ := a["targets"].(map[string]any)
	if a["capability"] != "cast_spell" || a["spellId"] != float64(3018) || targets["objectGuid"] != target ||
		d.Output["actionRequestId"] == nil || d.Output["actionRequestId"] == shot.Output["actionRequestId"] {
		t.Fatalf("corrected lane did not produce a DISTINCT Shoot press: %v", d.Output)
	}
	newID, err := p.host.ReserveAction(d)
	if err != nil || newID == failed.ActionID {
		t.Fatal("distinct press lost its own reservation", newID, err)
	}
	_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
		SessionID: fallbackSession, ActionID: newID, Outcome: behavior.ActionTransportAccepted,
		Payload: map[string]any{"capability": "cast_spell", "policy_request_id": d.Output["actionRequestId"],
			"target_guid": target, "spell_id": 3018, "transport_written": true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	rangedObjectiveTick(t, p, obs, "waiting_for_action_receipt")
	// A delayed terminal duplicate is rejected by the Session before Lua. It
	// must not settle the new same-spell press or erase the retained old result.
	late := failed
	late.Payload = map[string]any{}
	for k, v := range failed.Payload {
		late.Payload[k] = v
	}
	delete(late.Payload, "policy_request_id")
	if _, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &late}); !errors.Is(err, behavior.ErrInvalidReceipt) {
		t.Fatal("old terminal receipt bypassed exact reservation custody", err)
	}
	d = rangedObjectiveTick(t, p, obs, "waiting_for_action_receipt")
	if d.Output["action"] != nil {
		t.Fatal("late rejected receipt released or replayed the new press", d.Output["action"])
	}
	state, err := p.host.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	newPending := false
	for _, receipt := range state.Pending {
		if receipt.ActionID == newID && receipt.Outcome == behavior.ActionTransportAccepted {
			newPending = true
		}
	}
	if !newPending || !objectiveCheckpointRetainsRejectedPress(state.Checkpoint, failed) {
		t.Fatal("new reservation or exact earlier failure custody was lost", newPending)
	}
}

func TestObjectiveKnownRejectionDoesNotUndoCancelOrVisitReplacement(t *testing.T) {
	for _, kind := range []string{"cancel", "visit"} {
		t.Run(kind, func(t *testing.T) {
			p, obs, target, shot := objectiveRejectedShotFixture(t)
			failed := rejectedObjectiveShotReceipt(t, p, shot, target)
			phase := "canceled"
			if kind == "cancel" {
				waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": "ranged-pylon"})
			} else {
				obs.VisitId, phase = 2, "scope_changed"
				p.decide(observeRanged(t, p, obs, true))
			}
			if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &failed}); err != nil {
				t.Fatal(err)
			}
			d := rangedObjectiveTick(t, p, obs, phase)
			if d.Output["action"] != nil || p.host.Status().Pending != 0 {
				t.Fatal("resolved old rejection restarted stopped/replaced goal or kept a false pending operation", d.Output)
			}
		})
	}
}

func TestObjectiveCorrectiveRejectionKeepsOriginalFailedPair(t *testing.T) {
	p, obs, target, shot := objectiveRejectedShotFixture(t)
	failed := rejectedObjectiveShotReceipt(t, p, shot, target)
	if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &failed}); err != nil {
		t.Fatal(err)
	}
	correction := p.decide(observeRanged(t, p, obs, true))
	id, err := p.host.ReserveAction(correction)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
		SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionNotDispatched,
		Payload: map[string]any{"capability": "approach_target", "policy_request_id": correction.Output["actionRequestId"],
			"target_guid": target, "transport_written": false, "phase": "positioning_route_unavailable"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	// The unchanged ready35 view must not erase the stronger realm rejection.
	d := p.decide(observeRanged(t, p, obs, true))
	a, _ := d.Output["action"].(map[string]any)
	maximum, _ := a["rangeYards"].(float64)
	if a["capability"] != "approach_target" || maximum <= 8 || maximum >= 29 || a["targetGuid"] != target {
		t.Fatal("movement refusal erased the cast's failed pair and authorized its old aim/shot", d.Output)
	}
	state, err := p.host.State(context.Background())
	if err != nil || !objectiveCheckpointRetainsRejectedPress(state.Checkpoint, failed) || !objectiveRetainsAction(state.Checkpoint, id, "not_dispatched") {
		t.Fatal("cast or corrective movement refusal lost its separate outcome", err)
	}
}

func TestObjectiveUnknownRangedPullRemainsHeldAcrossReload(t *testing.T) {
	p, obs, target, shot := objectiveRejectedShotFixture(t)
	id, err := p.host.ReserveAction(shot)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
		SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionUnknown,
		Payload: map[string]any{"capability": "cast_spell", "policy_request_id": shot.Output["actionRequestId"],
			"target_guid": target, "spell_id": 3018, "transport_written": true, "server_cast_go": false,
			"phase": "outcome_unconfirmed_no_retry"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	rangedObjectiveTick(t, p, obs, "waiting_for_action_receipt")
	if _, err = p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)), p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	obs.Players["4"].X, obs.Players["4"].PositionRevision = 1, obs.Players["4"].PositionRevision+1
	rangedReady(obs, fallbackNPC+1)
	for range 2 {
		d := rangedObjectiveTick(t, p, obs, "waiting_for_action_receipt")
		if d.Output["action"] != nil || d.Output["leadObjective"].(map[string]any)["selectedGuid"] != target {
			t.Fatal("replayed or replaced original UNKNOWN pull", d.Output)
		}
	}
	state, err := p.host.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, receipt := range state.Pending {
		if receipt.ActionID == id && receipt.Outcome == behavior.ActionUnknown {
			return
		}
	}
	t.Fatal("reload erased original UNKNOWN cast custody")
}
