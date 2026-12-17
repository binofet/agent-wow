package world

import (
	"context"
	"os"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

func TestRangedPullKnownReplacementCannotHideBehindMissingContext(t *testing.T) {
	module, err := os.ReadFile("../../behaviors/encounter-tasks.lua")
	if err != nil {
		t.Fatal(err)
	}
	// Exercise this module boundary itself: the full encounter scheduler can
	// suppress malformed samples before their task status becomes visible.
	source := `local encounter_spell_invocation={pending=function()return true end}
local tasks=(function()
` + string(module) + `
end)()
local current
return {on_event=function(e)if e.kind=='encounter_observation' then current=e.value end;return tasks.on_event(e)end,
decide=function(f)local v=tasks.step(current,f,'99',{},false,false);return {task=v.status}end,
export_state=tasks.export_state,import_state=tasks.import_state}`
	for _, mode := range []string{"body_visit_missing", "session_self_missing", "visit_self_missing", "map_visit_missing", "only_missing"} {
		t.Run(mode, func(t *testing.T) {
			h, err := behavior.NewSession(context.Background(), fallbackSession, source)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(h.Close)
			p := &fallbackPolicyTest{t: t, host: h}
			o := pullBackObservation()
			o.Players["4"].PositionRevision = 11
			o.Navigation.BodyMovementSupported = true
			o.Spells["3018"] = &actionsv1.EncounterSpell{Known: true, Ready: true, Available: true, MetadataKnown: true}
			p.decide(observeSparseEncounter(t, p, o))
			waitTaskCommand(t, p, map[string]any{"task": "ranged_pull", "id": "bow", "spellId": 3018, "targetGuid": fallbackGUID(fallbackNPC),
				"anchor": map[string]any{"sessionId": fallbackSession, "selfGuid": "4", "visitId": "1", "mapId": 0, "positionRevision": "11", "x": 10, "y": 10, "z": 10}})
			switch mode {
			case "body_visit_missing":
				o.SelfGuid = 5
				o.VisitId = 0
			case "session_self_missing":
				o.SessionId = "replacement"
				o.SelfGuid = 0
			case "visit_self_missing":
				o.VisitId = 2
				o.SelfGuid = 0
			case "map_visit_missing":
				o.MapId = proto.Uint32(1)
				o.VisitId = 0
			case "only_missing":
				o.SelfGuid = 0
			}
			out := p.decide(observeSparseEncounter(t, p, o)).Output
			task := out["task"].(map[string]any)
			want := "body_changed"
			if mode == "visit_self_missing" || mode == "map_visit_missing" {
				want = "visit_changed"
			}
			if mode == "only_missing" {
				if task["reason"] != nil || task["phase"] != "waiting_for_ranged_pull_context" {
					t.Fatal(out)
				}
			} else if task["reason"] != want {
				t.Fatal("known replacement was masked", out)
			}
			o.SelfGuid, o.SessionId, o.VisitId, o.MapId = 4, fallbackSession, 1, proto.Uint32(0)
			out = p.decide(observeSparseEncounter(t, p, o)).Output
			task = out["task"].(map[string]any)
			if mode == "only_missing" {
				if task["phase"] != "waiting_for_spell_custody" {
					t.Fatal("same context failed to resume", out)
				}
			} else if task["reason"] != want {
				t.Fatal("replacement resumed retired task", out)
			}
		})
	}
}

// The generic Shoot row deliberately has no offense/direct-damage classifier.
// Ground geometry is a synthetic local lane, not a recorded dungeon route.
func rangedPull(t *testing.T) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	p, o := newRangedRoutePolicy(t, ""), pullBackObservation()
	o.Players["4"].PositionRevision = 11
	o.Players["4"].GroundRunSpeed = proto.Float32(7)
	o.Navigation.BodyMovementSupported, o.Navigation.CreatureClearancesSupported = true, true
	o.Spells["3018"] = &actionsv1.EncounterSpell{Known: true, Ready: true, Available: true, MetadataKnown: true, MinRange: 5, MaxRange: 30}
	p.decide(observeSparseEncounter(t, p, o)) // Own stopped anchor witness.
	waitTaskCommand(t, p, map[string]any{"task": "ranged_pull", "id": "bow", "spellId": 3018, "targetGuid": fallbackGUID(fallbackNPC),
		"anchor": map[string]any{"sessionId": fallbackSession, "selfGuid": "4", "visitId": "1", "mapId": 0,
			"positionRevision": "11", "x": 10, "y": 10, "z": 10}})
	o.Players["4"].X, o.Players["4"].PositionRevision = 15, 12
	return p, o
}

func rangedPullCast(t *testing.T, p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse) behavior.Decision {
	t.Helper()
	d := pullAction(t, p, o, "movement_owner")
	if a := d.Output["action"].(map[string]any); a["owner"] != "spell:ranged:bow" || a["mode"] != "acquire" {
		t.Fatal("shot did not use existing invocation preparation", d.Output)
	}
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "acquire", "spell:ranged:bow", "shot-token")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "spell:ranged:bow", RemainingMs: 3000}
	d = pullAction(t, p, o, "cast_spell")
	if a := d.Output["action"].(map[string]any); a["spellId"] != float64(3018) || d.Output["actionRequestId"] != "spell:cast:ranged:bow" {
		t.Fatal("wrong generic shot", d.Output)
	}
	return d
}

func rangedShotReceipt(t *testing.T, p *fallbackPolicyTest, d behavior.Decision, outcome behavior.ActionOutcome, goSeen bool) {
	t.Helper()
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: outcome,
		Payload: map[string]any{"capability": "cast_spell", "policy_request_id": d.Output["actionRequestId"], "spell_id": 3018,
			"target_guid": fallbackGUID(fallbackNPC), "server_cast_go": goSeen, "transport_written": true, "effect_observed": false}}})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRangedPullNativeGOPromptlyReturnsWithoutDamageOrModelInput(t *testing.T) {
	p, o := rangedPull(t)
	rangedShotReceipt(t, p, rangedPullCast(t, p, o), behavior.ActionSettledUnverified, true)
	// The invocation releases only its finite preparation token, then the task
	// acquires its own token and returns without another structured command.
	d := pullAction(t, p, o, "movement_owner")
	if a := d.Output["action"].(map[string]any); a["mode"] != "release" || a["token"] != "shot-token" {
		t.Fatal(d.Output)
	}
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "release", "spell:ranged:bow", "")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
	p.decide(observeSparseEncounter(t, p, o)) // Existing invocation observes its release.
	d = pullAction(t, p, o, "movement_owner")
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "acquire", "task:bow", "return-token")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "task:bow", RemainingMs: 3000}
	prepareRangedRoute(t, p, o, straightRangedRoute(o, 10))
	d = pullAction(t, p, o, "move_body")
	a := d.Output["action"].(map[string]any)
	if a["respectCreatureClearances"] != true || a["durationMs"].(float64) > 2500 || d.Output["task"].(map[string]any)["contact"] != nil {
		t.Fatal("return lost native clearances or invented contact", d.Output)
	}
	settleRangedBody(t, p, d, behavior.ActionSettledUnverified)
	// An unchanged received start cannot prove that the bounded write arrived.
	if out := p.decide(observeSparseEncounter(t, p, o)).Output; out["action"] != nil || out["task"].(map[string]any)["phase"] != "waiting_for_return_step_evidence" {
		t.Fatal(out)
	}
	if _, err := p.host.Reload(context.Background(), rangedRouteSource(t, "")+"\n-- return checkpoint", p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	advanceRangedPose(t, o, d, false)
	d = driveRangedRoute(t, p, o, p.decide(observeSparseEncounter(t, p, o)), false, false)
	arrival := d.Output["task"].(map[string]any)["arrival"].(map[string]any)
	if arrival["positionSource"] != "client_written" || arrival["realmArrivalConfirmed"] != false || d.Output["queue"] == nil || d.Output["encounterOwnership"] == nil {
		t.Fatal(d.Output)
	}
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "release", "task:bow", "")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if task := out["task"].(map[string]any); task["reason"] != "anchor_arrival_observed" {
		t.Fatal(out)
	}
}

func settleRangedBody(t *testing.T, p *fallbackPolicyTest, d behavior.Decision, outcome behavior.ActionOutcome) {
	t.Helper()
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	a := d.Output["action"].(map[string]any)
	_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: outcome,
		Payload: map[string]any{"capability": "move_body", "policy_request_id": d.Output["actionRequestId"], "self_guid": "4", "visit_id": "1",
			"sequence_id": a["sequenceId"], "phase": "body_input_written", "transport_written": true, "effect_observed": false}}})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRangedPullUnknownShotNeverRetriesOrMovesAndSurvivesReload(t *testing.T) {
	p, o := rangedPull(t)
	rangedShotReceipt(t, p, rangedPullCast(t, p, o), behavior.ActionUnknown, false)
	for i := 0; i < 3; i++ {
		if i == 1 {
			if _, err := p.host.Reload(context.Background(), rangedRouteSource(t, "")+"\n-- unknown shot", p.host.Status().Revision); err != nil {
				t.Fatal(err)
			}
			waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": "bow"})
		}
		out := p.decide(observeSparseEncounter(t, p, o)).Output
		if out["action"] != nil || out["task"] == nil {
			t.Fatal("UNKNOWN lost custody or replayed", out)
		}
	}
}

func TestRangedPullWithoutGONeverWithdrawsAsIfShotSucceeded(t *testing.T) {
	p, o := rangedPull(t)
	rangedShotReceipt(t, p, rangedPullCast(t, p, o), behavior.ActionNotDispatched, false)
	d := pullAction(t, p, o, "movement_owner")
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "release", "spell:ranged:bow", "")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
	p.decide(observeSparseEncounter(t, p, o))
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if out["action"] != nil || out["task"].(map[string]any)["reason"] != "pull_cast_without_observed_go" {
		t.Fatal(out)
	}
}

func TestRangedPullOutboundAndReturnUseBoundedGroundInput(t *testing.T) {
	p, o := newRangedRoutePolicy(t, "local encounter_intent={role='tank'}\n"), pullBackObservation()
	o.Players["4"].ClassId = 1
	o.Players["4"].PositionRevision = 11
	o.Players["4"].GroundRunSpeed = proto.Float32(7)
	o.Navigation.BodyMovementSupported, o.Navigation.CreatureClearancesSupported = true, true
	o.Spells["3018"] = &actionsv1.EncounterSpell{Known: true, Ready: true, Available: true, MetadataKnown: true}
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "ranged_pull", "id": "bow", "spellId": 3018, "targetGuid": fallbackGUID(fallbackNPC),
		"anchor":      map[string]any{"sessionId": fallbackSession, "selfGuid": "4", "visitId": "1", "mapId": 0, "positionRevision": "11", "x": 10, "y": 10, "z": 10},
		"firingPoint": map[string]any{"x": 20, "y": 10, "z": 10}})
	d := pullAction(t, p, o, "movement_owner")
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "acquire", "task:bow", "outbound-token")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "task:bow", RemainingMs: 3000}
	prepareRangedRoute(t, p, o, straightRangedRoute(o, 20))
	d = pullAction(t, p, o, "move_body")
	if a := d.Output["action"].(map[string]any); a["durationMs"].(float64) > 2500 || a["targetGuid"] != nil {
		t.Fatal("unbounded target chase", d.Output)
	}
	settleRangedBody(t, p, d, behavior.ActionSettledUnverified)
	advanceRangedPose(t, o, d, false)
	d = driveRangedRoute(t, p, o, p.decide(observeSparseEncounter(t, p, o)), false, false)
	if a := d.Output["action"].(map[string]any); a["mode"] != "release" || a["token"] != "outbound-token" {
		t.Fatal(d.Output)
	}
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "release", "task:bow", "")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
	rangedShotReceipt(t, p, rangedPullCast(t, p, o), behavior.ActionSettledUnverified, true)
	d = pullAction(t, p, o, "movement_owner")
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "release", "spell:ranged:bow", "")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
	p.decide(observeSparseEncounter(t, p, o))
	d = pullAction(t, p, o, "movement_owner")
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "acquire", "task:bow", "return-token")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "task:bow", RemainingMs: 3000}
	prepareRangedRoute(t, p, o, straightRangedRoute(o, 10))
	d = pullAction(t, p, o, "move_body")
	if a := d.Output["task"].(map[string]any)["anchor"].(map[string]any); a["x"] != float64(10) {
		t.Fatal("outbound overwrote return anchor", d.Output)
	}
	settleRangedBody(t, p, d, behavior.ActionUnknown)
	for i := 0; i < 2; i++ {
		if out := p.decide(observeSparseEncounter(t, p, o)).Output; out["action"] != nil {
			t.Fatal("UNKNOWN return replayed", out)
		}
	}
}

func armedRangedReturn(t *testing.T) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	p, o := rangedPull(t)
	rangedShotReceipt(t, p, rangedPullCast(t, p, o), behavior.ActionSettledUnverified, true)
	d := pullAction(t, p, o, "movement_owner")
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "release", "spell:ranged:bow", "")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
	p.decide(observeSparseEncounter(t, p, o))
	d = pullAction(t, p, o, "movement_owner")
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "acquire", "task:bow", "return-token")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "task:bow", RemainingMs: 3000}
	return p, o
}

func TestRangedPullCleanupDoesNotClearQueueOrChangeStandingFollow(t *testing.T) {
	for _, why := range []string{"canceled", "dead", "visit_changed"} {
		t.Run(why, func(t *testing.T) {
			p, o := armedRangedReturn(t)
			switch why {
			case "canceled":
				waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": "bow"})
			case "dead":
				o.Players["4"].Alive = proto.Bool(false)
			case "visit_changed":
				o.VisitId = 2
			}
			d := pullAction(t, p, o, "movement_owner")
			a := d.Output["action"].(map[string]any)
			if a["mode"] != "release" || a["token"] != "return-token" || d.Output["task"].(map[string]any)["reason"] != why || !o.Navigation.Following || len(d.Output["queue"].([]any)) != 1 {
				t.Fatal(d.Output)
			}
		})
	}
}

func TestRangedPullKeepsHealingAndRejectsForeignMovementOrUnknownPose(t *testing.T) {
	for _, mode := range []string{"heal", "foreign", "unknown_pose", "missing_navigation", "missing_identity"} {
		t.Run(mode, func(t *testing.T) {
			p, o := armedRangedReturn(t)
			switch mode {
			case "heal":
				h := positionedHealObservation()
				h.Navigation = o.Navigation
				h.Players["4"].X = 15
				h.Players["4"].PositionRevision = 12
				d := pullAction(t, p, h, "heal")
				if a := d.Output["action"].(map[string]any); a["targetGuid"] != "8" {
					t.Fatal(d.Output)
				}
				return
			case "foreign":
				o.Navigation.MovementOwner.Owner = "other-task"
			case "unknown_pose":
				o.Players["4"].PositionKnown = false
			case "missing_navigation":
				o.Navigation = nil
			case "missing_identity":
				o.SelfGuid = 0
			}
			if out := p.decide(observeSparseEncounter(t, p, o)).Output; out["action"] != nil {
				t.Fatal("moved without owned known body", out)
			}
		})
	}
}

func TestRangedPullRequiresActualLearnedReadyAvailableRankAndProtectsCC(t *testing.T) {
	for _, mode := range []string{"unknown", "unready", "unavailable", "protected"} {
		t.Run(mode, func(t *testing.T) {
			p, o := rangedPull(t)
			switch mode {
			case "unknown":
				o.Spells["3018"].Known = false
			case "unready":
				o.Spells["3018"].Ready = false
			case "unavailable":
				o.Spells["3018"].Available = false
			case "protected":
				o.Targets[fallbackGUID(fallbackNPC)].Protected = true
			}
			out := p.decide(observeSparseEncounter(t, p, o)).Output
			if out["action"] != nil {
				t.Fatal("cast unavailable/protected pull", out)
			}
		})
	}
}

func TestRangedPullRejectsUnwitnessedOrDifferentAnchor(t *testing.T) {
	for _, mode := range []string{"revision", "body", "visit", "position", "inferred", "moving", "unknown_movement"} {
		t.Run(mode, func(t *testing.T) {
			p, o := newRangedRoutePolicy(t, ""), pullBackObservation()
			o.Players["4"].PositionRevision = 11
			o.Navigation.BodyMovementSupported = true
			if mode == "inferred" {
				o.Players["4"].PositionInferred = true
			}
			if mode == "moving" {
				o.Players["4"].Moving = true
			}
			if mode == "unknown_movement" {
				o.Players["4"].MovementKnown = false
			}
			if d := p.decide(observeSparseEncounter(t, p, o)); mode == "inferred" {
				// The proactive witness_pose press for an inferred pose: refused
				// here, so the pose stays inferred and the anchor unwitnessed.
				if a, _ := d.Output["action"].(map[string]any); a == nil || a["witnessPose"] != true {
					t.Fatalf("want the proactive witness press: %+v", d.Output)
				}
				settleRangedBody(t, p, d, behavior.ActionNotDispatched)
				p.decide(observeSparseEncounter(t, p, o))
			}
			a := map[string]any{"sessionId": fallbackSession, "selfGuid": "4", "visitId": "1", "mapId": 0, "positionRevision": "11", "x": 10, "y": 10, "z": 10}
			switch mode {
			case "revision":
				a["positionRevision"] = "12"
			case "body":
				a["selfGuid"] = "5"
			case "visit":
				a["visitId"] = "2"
			case "position":
				a["x"] = 12
			}
			waitTaskCommand(t, p, map[string]any{"task": "ranged_pull", "id": "bad", "spellId": 3018, "targetGuid": fallbackGUID(fallbackNPC), "anchor": a})
			out := p.decide(observeSparseEncounter(t, p, o)).Output
			if out["task"].(map[string]any)["phase"] != "invalid_ranged_pull_intent" {
				t.Fatal(out)
			}
		})
	}
}
