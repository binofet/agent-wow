package world

import (
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"testing"
)

// Same actual custody shape as616: standalone approach, native phase approaching,
// no observed transport, UNKNOWN/reconciliationRequired. This fixture never
// treats that as proof of no write and never removes the original reservation.
func TestPendingApproachCannotStarveDistinctInstantSelfPress(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		name := "without_pending_control"
		if unknown {
			name = "original_approach_unknown_retained"
		}
		t.Run(name, func(t *testing.T) {
			p, o := patrolPullFixture(t)
			waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": "patrol-first-pull"})
			target := fallbackGUID(fallbackNPC + 1)
			delete(o.Targets, fallbackGUID(fallbackNPC))
			o.Targets[target].X = 90
			o.Targets[target].Trajectory = &worldv1.CreatureTrajectory{Known: true, Stopped: true}
			waitTaskCommand(t, p, map[string]any{"task": "engage", "id": "original-independent-engage", "targetGuid": target})
			d := p.decide(observeRanged(t, p, o, true))
			a, _ := d.Output["action"].(map[string]any)
			if a["capability"] != "approach_target" || a["targetGuid"] != target || d.Output["actionRequestId"] != nil {
				t.Fatal("did not enter ordinary standalone approach", d.Output)
			}
			var original uint64
			if unknown {
				var err error
				original, err = p.host.ReserveAction(d)
				if err != nil {
					t.Fatal(err)
				}
				_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: original, Outcome: behavior.ActionUnknown, Payload: map[string]any{"capability": "approach_target", "phase": "dispatch_unconfirmed_no_retry", "native_movement_phase": "approaching", "transport_written": false, "reconciliationRequired": true, "self_guid": "4", "target_guid": target, "visit_id": "1"}}})
				if err != nil {
					t.Fatal(err)
				}
			}
			// An independent new request, not a replay of the original movement.
			o.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: fallbackNPC + 1, VisitId: 1, RangeYards: 3.5, RequireLos: true, Phase: "awaiting_movement_decision"}
			o.Spells["2687"] = &actionsv1.EncounterSpell{Known: true, MetadataKnown: true, Available: true, Ready: true, Capability: "generic", TargetRule: "self"}
			waitTaskCommand(t, p, map[string]any{"task": "lead_objective", "id": "new-independent-objective-F", "sessionId": fallbackSession, "selfGuid": "4", "groupGuid": "7", "visitId": "1", "mapId": 0, "anchor": map[string]any{"x": 0, "y": 0, "z": 0}, "radiusYards": 100, "entries": []any{800}, "minHealthPercent": 60, "minManaPercent": 30})
			waitTaskCommand(t, p, map[string]any{"task": "cast_spell", "id": "new-distinct-instant-self-defense", "spellId": 2687, "requirements": map[string]any{"stationary": false}})
			next := p.decide(observeRanged(t, p, o, true))
			if unknown {
				state, err := p.host.State(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if len(state.Pending) != 1 || state.Pending[0].ActionID != original || state.Pending[0].Outcome != behavior.ActionUnknown {
					t.Fatal("original UNKNOWN was altered", state.Pending)
				}
				objective, _ := next.Output["leadObjective"].(map[string]any)
				t.Log("original UNKNOWN retained; distinct objective status", objective)
			}
			a, _ = next.Output["action"].(map[string]any)
			if a["capability"] != "cast_spell" || a["spellId"] != float64(2687) || next.Output["actionRequestId"] == nil {
				t.Fatalf("independent new self press starved by unrelated movement custody: action=%v spell=%v objective=%v", a, next.Output["spellInvocation"], next.Output["leadObjective"])
			}
		})
	}
}

func pendingApproachFixture(t *testing.T, outcome behavior.ActionOutcome) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse, uint64) {
	t.Helper()
	p, o := patrolPullFixture(t)
	waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": "patrol-first-pull"})
	target := fallbackGUID(fallbackNPC + 1)
	delete(o.Targets, fallbackGUID(fallbackNPC))
	o.Targets[target].X = 90
	o.Targets[target].Trajectory = &worldv1.CreatureTrajectory{Known: true, Stopped: true}
	waitTaskCommand(t, p, map[string]any{"task": "engage", "id": "old-approach-owner", "targetGuid": target})
	d := p.decide(observeRanged(t, p, o, true))
	if (d.Output["action"].(map[string]any))["capability"] != "approach_target" {
		t.Fatal(d.Output)
	}
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: outcome, Payload: map[string]any{"capability": "approach_target", "phase": "dispatch_unconfirmed_no_retry", "native_movement_phase": "approaching", "transport_written": false, "reconciliationRequired": true, "self_guid": "4", "target_guid": target, "visit_id": "1"}}})
	if err != nil {
		t.Fatal(err)
	}
	return p, o, id
}

func TestRetainedApproachUnknownAllowsFreshObjectiveAndIndependentMovement(t *testing.T) {
	p, o, id := pendingApproachFixture(t, behavior.ActionUnknown)
	waitTaskCommand(t, p, map[string]any{"task": "lead_objective", "id": "new-F", "sessionId": fallbackSession, "selfGuid": "4", "groupGuid": "7", "visitId": "1", "mapId": 0, "anchor": map[string]any{"x": 0, "y": 0, "z": 0}, "radiusYards": 100, "entries": []any{800}, "minHealthPercent": 60, "minManaPercent": 30})
	waitTaskCommand(t, p, map[string]any{"task": "engage", "id": "new-distinct-engage", "targetGuid": fallbackGUID(fallbackNPC + 1)})
	d := p.decide(observeRanged(t, p, o, true))
	if (d.Output["action"].(map[string]any))["capability"] != "approach_target" || len(d.Output["retainedUnknownActions"].([]any)) != 1 {
		t.Fatal("new movement or retained custody missing", d.Output)
	}
	rows := p.host.Outstanding()
	if len(rows) != 1 || rows[0].ActionID != id || rows[0].Outcome != behavior.ActionUnknown {
		t.Fatal(rows)
	}
}

func TestRetainedApproachUnknownAllowsHealingAndEngagedDefense(t *testing.T) {
	for _, mode := range []string{"healing", "defense"} {
		t.Run(mode, func(t *testing.T) {
			p, o, id := pendingApproachFixture(t, behavior.ActionUnknown)
			if mode == "healing" {
				o = standingHealObservation()
			} else {
				addFallbackTarget(o, fallbackNPC+2, fallbackSelf, 100)
				o.Targets[fallbackGUID(fallbackNPC+2)].X = 2
				o.Targets[fallbackGUID(fallbackNPC+2)].MeleeReady = true
			}
			d := p.decide(p.observe(o))
			a, _ := d.Output["action"].(map[string]any)
			if mode == "healing" && a["capability"] != "heal" || mode == "defense" && (a == nil || a["targetGuid"] != fallbackGUID(fallbackNPC+2)) {
				t.Fatal("independent role action suppressed", d.Output)
			}
			rows := p.host.Outstanding()
			if len(rows) != 1 || rows[0].ActionID != id || rows[0].Outcome != behavior.ActionUnknown {
				t.Fatal(rows)
			}
		})
	}
}

func TestEnteredApproachStillRetainsCurrentTransportCustody(t *testing.T) {
	p, o, id := pendingApproachFixture(t, behavior.ActionTransportAccepted)
	o.Spells["2687"] = &actionsv1.EncounterSpell{Known: true, MetadataKnown: true, Available: true, Ready: true, Capability: "generic", TargetRule: "self"}
	waitTaskCommand(t, p, map[string]any{"task": "cast_spell", "id": "independent-after-entered", "spellId": 2687, "requirements": map[string]any{"stationary": false}})
	d := p.decide(observeRanged(t, p, o, true))
	if d.Output["action"] != nil || d.Output["retainedUnknownActions"] != nil {
		t.Fatal("entered transport was relabeled historical", d.Output)
	}
	rows := p.host.Outstanding()
	if len(rows) != 1 || rows[0].ActionID != id || rows[0].Outcome != behavior.ActionTransportAccepted {
		t.Fatal(rows)
	}
}

func TestObjectiveKnownCheckpointContinuesWithoutClaimingArrival(t *testing.T) {
	p, o := leadObjectiveFixture(t, fallbackSelf)
	o.MeleeKnown = true
	o.Spells = nil
	objectiveTick(t, p, o, "guardian_selected")
	d := objectiveTick(t, p, o, "waiting_for_action_receipt")
	target := d.Output["leadObjective"].(map[string]any)["selectedGuid"].(string)
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionSettledUnverified, Payload: map[string]any{"capability": "approach_target", "policy_request_id": d.Output["actionRequestId"], "target_guid": target, "phase": "movement_checkpoint_pending", "native_movement_phase": "approaching", "transport_written": false, "effect_observed": false}}})
	if err != nil {
		t.Fatal(err)
	}
	o.Players["4"].Moving = true
	o.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: o.Targets[target].Guid, VisitId: 1, RangeYards: 3.5, RequireLos: true, Phase: "approaching"}
	next := p.decide(observeSparseEncounter(t, p, o))
	a, _ := next.Output["action"].(map[string]any)
	if a["capability"] != "approach_target" || next.Output["actionRequestId"] == d.Output["actionRequestId"] {
		t.Fatal("known checkpoint did not continue with a distinct movement decision", next.Output)
	}
	state, err := p.host.State(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	data := state.Checkpoint["data"].(map[string]any)["commands"].(map[string]any)["data"].(map[string]any)["leadObjective"].(map[string]any)
	if data["positionCheck"] != nil || data["rangedAim"] != nil || data["issued"] == true {
		t.Fatal("checkpoint fabricated position/shot readiness", data)
	}
	nextID, err := p.host.ReserveAction(next)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: nextID, Outcome: behavior.ActionSettledUnverified, Payload: map[string]any{"capability": "approach_target", "policy_request_id": next.Output["actionRequestId"], "target_guid": target, "phase": "transport_written", "transport_written": true}}})
	if err != nil {
		t.Fatal(err)
	}
	o.Players["4"].Moving = false
	o.TargetMovement.Phase = "in_position"
	o.TargetMovement.Ready = true
	o.Targets[target].MeleeReady = true
	final := p.decide(observeSparseEncounter(t, p, o))
	if final.Output["action"].(map[string]any)["capability"] != "melee_start" {
		t.Fatal("fresh actual readiness failed to permit next button", final.Output)
	}
}

func TestPullBackKnownCheckpointContinuesAimWithoutCasting(t *testing.T) {
	p, o := beginPullBack(t)
	acquire := pullAction(t, p, o, "movement_owner")
	settleWaitOwnership(t, p, acquire, behavior.ActionConfirmed, "acquire", "task:back", "checkpoint-aim")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "task:back", RemainingMs: 3000}
	aim := pullAction(t, p, o, "approach_target")
	id, err := p.host.ReserveAction(aim)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionSettledUnverified, Payload: map[string]any{"capability": "approach_target", "policy_request_id": aim.Output["actionRequestId"], "self_guid": "4", "target_guid": fallbackGUID(fallbackNPC), "visit_id": "1", "phase": "movement_checkpoint_pending", "native_movement_phase": "approaching", "transport_written": false, "effect_observed": false}}})
	if err != nil {
		t.Fatal(err)
	}
	o.Players["4"].PositionEstimated = true
	o.Players["4"].PositionRevision = 17
	o.Players["4"].Moving = true
	o.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: fallbackNPC, VisitId: 1, RangeYards: 28, RequireLos: true, Phase: "approaching"}
	next := p.decide(observeSparseEncounter(t, p, o))
	a, _ := next.Output["action"].(map[string]any)
	if a["capability"] != "approach_target" || next.Output["task"].(map[string]any)["cast"] != nil {
		t.Fatal("checkpoint froze aim or authorized a shot", next.Output)
	}
}

func TestNewControlDoesNotInheritUnrelatedApproachUnknown(t *testing.T) {
	p, o, id := pendingApproachFixture(t, behavior.ActionUnknown)
	target := fallbackGUID(fallbackNPC + 1)
	waitTaskCommand(t, p, map[string]any{"task": "engage", "id": "old-approach-owner", "enabled": false})
	addFallbackTarget(o, fallbackNPC+2, fallbackSelf, 100)
	o.Spells["118"] = &actionsv1.EncounterSpell{Known: true, Ready: true, Available: true, Capability: "polymorph", Rank: 1, MaxRange: 30}
	waitTaskCommand(t, p, map[string]any{"task": "control", "id": "new-independent-control", "technique": "polymorph", "targetGuid": target})
	d := p.decide(p.observe(o))
	a, _ := d.Output["action"].(map[string]any)
	if a["capability"] != "approach_target" || a["targetGuid"] != target || a["requestId"] == nil {
		t.Fatal("new control inherited another producer's UNKNOWN", d.Output)
	}
	rows := p.host.Outstanding()
	if len(rows) != 1 || rows[0].ActionID != id || rows[0].Outcome != behavior.ActionUnknown {
		t.Fatal("new control erased original movement", rows)
	}
}
