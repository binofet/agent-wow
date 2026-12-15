package world

import (
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// Live 14 Dec 19:13: the tank's cancelled ranged_pull held a return step whose
// receipt was settled_unverified with transport_written=false (the module ended
// the step when the body or authoritative position changed before any write).
// The task stayed in finishing_with_return_step_unsettled forever and blocked a
// queued go_to. A step that provably wrote nothing settles without a replay; an
// UNKNOWN step keeps its custody.
func TestRangedPullReturnStepNoWriteSettlesAndUnknownHolds(t *testing.T) {
	for _, mode := range []string{"no_write", "unknown", "write_uncertain"} {
		t.Run(mode, func(t *testing.T) {
			p, o := armedRangedReturn(t)
			prepareRangedRoute(t, p, o, straightRangedRoute(o, 10))
			d := pullAction(t, p, o, "move_body")
			id, err := p.host.ReserveAction(d)
			if err != nil {
				t.Fatal(err)
			}
			a := d.Output["action"].(map[string]any)
			outcome := behavior.ActionSettledUnverified
			payload := map[string]any{"capability": "move_body", "policy_request_id": d.Output["actionRequestId"], "self_guid": "4", "visit_id": "1",
				"sequence_id": a["sequenceId"], "phase": "body_or_authoritative_position_changed", "transport_written": false, "effect_observed": false}
			switch mode {
			case "unknown":
				outcome = behavior.ActionUnknown
			case "write_uncertain":
				payload["transport_outcome_unknown"] = true
			}
			if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: outcome, Payload: payload}}); err != nil {
				t.Fatal(err)
			}
			waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": "bow"})
			waitTaskCommand(t, p, map[string]any{"task": "go_to", "id": "walk", "mapId": float64(o.GetMapId()), "x": 60, "y": 10, "z": 10})
			// Live observation: motion confirmed, movement known, not moving.
			o.Navigation.MotionUnconfirmed = false
			o.Players["4"].MovementKnown, o.Players["4"].Moving = true, false
			if mode != "no_write" {
				for i := 0; i < 3; i++ {
					out := p.decide(observeSparseEncounter(t, p, o)).Output
					task := out["task"].(map[string]any)
					if task["id"] != "bow" || task["phase"] != "finishing_with_return_step_unsettled" {
						t.Fatal("uncertain return step lost custody", out)
					}
					if act, _ := out["action"].(map[string]any); act != nil && act["capability"] == "move_body" {
						t.Fatal("uncertain return step replayed", out)
					}
				}
				return
			}
			d = pullAction(t, p, o, "movement_owner")
			if act := d.Output["action"].(map[string]any); act["mode"] != "release" || act["token"] != "return-token" ||
				d.Output["task"].(map[string]any)["reason"] != "canceled" {
				t.Fatal("no-write step did not let the cancelled pull release", d.Output)
			}
			settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "release", "task:bow", "")
			o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
			var task map[string]any
			for i := 0; i < 3; i++ {
				out := p.decide(observeSparseEncounter(t, p, o)).Output
				if act, _ := out["action"].(map[string]any); act != nil && act["capability"] == "move_body" {
					t.Fatal("no-write return step was replayed", out)
				}
				if task = taskStatus(t, out); task != nil && task["id"] == "walk" {
					break
				}
			}
			if task == nil || task["id"] != "walk" || task["kind"] != "go_to" {
				t.Fatalf("queued go_to did not run after the no-write step settled: %+v", task)
			}
		})
	}
}

// Without a cancel, a no-write step must not wait for pose evidence that can
// never follow: the leg is replanned from the observed pose as a fresh step.
func TestRangedPullReturnStepNoWriteReplansInFlight(t *testing.T) {
	p, o := armedRangedReturn(t)
	prepareRangedRoute(t, p, o, straightRangedRoute(o, 10))
	d := pullAction(t, p, o, "move_body")
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	a := d.Output["action"].(map[string]any)
	if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id,
		Outcome: behavior.ActionSettledUnverified, Payload: map[string]any{"capability": "move_body", "policy_request_id": d.Output["actionRequestId"],
			"self_guid": "4", "visit_id": "1", "sequence_id": a["sequenceId"], "phase": "body_or_authoritative_position_changed",
			"transport_written": false, "effect_observed": false}}}); err != nil {
		t.Fatal(err)
	}
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if out["task"].(map[string]any)["phase"] == "waiting_for_return_step_evidence" {
		t.Fatal("no-write step waits for evidence that cannot arrive", out)
	}
	if act, _ := out["action"].(map[string]any); act == nil || act["capability"] != "instance_entry_status" {
		t.Fatal("no-write step did not replan the leg from the observed pose", out)
	}
}
