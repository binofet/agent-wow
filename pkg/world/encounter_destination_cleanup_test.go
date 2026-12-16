package world

import (
	"context"
	"reflect"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
)

func TestOwnerGoalUncertainDestinationUsesDistinctStopAndRetainsOriginal(t *testing.T) {
	for _, mode := range []string{"written", "unknown", "refused"} {
		t.Run(mode, func(t *testing.T) {
			p, o, source := ownerGoalPolicy(t)
			g := registerOwnerGoal(t, p, o)
			plan := ownerGoalCommand("goal_plan")
			plan["plannerRequestId"] = g["plannerRequest"].(map[string]any)["id"]
			self := o.Players["4"]
			self.PositionRevision = 12
			self.MovementKnown = true
			plan["command"] = map[string]any{"task": "go_to", "id": "old-walk", "mapId": float64(o.GetMapId()), "x": float64(self.X + 20), "y": float64(self.Y), "z": float64(self.Z)}
			waitTaskCommand(t, p, plan)
			d := pullAction(t, p, o, "instance_entry_status")
			rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
			d = pullAction(t, p, o, "acquire_idle_interaction")
			state := rangedStatusReply(o)
			state["interactionOwner"] = "exploration"
			state["interactionLeaseRemainingMs"] = "30000"
			rangedReadReceipt(t, p, d, map[string]any{"token": "old-token", "state": state}, behavior.ActionConfirmed)
			d = pullAction(t, p, o, "plan_route_leg")
			rangedReadReceipt(t, p, d, rangedLegReply(o, [][3]float32{{self.X, self.Y, self.Z}, {self.X + 20, self.Y, self.Z}}), behavior.ActionConfirmed)
			d = pullAction(t, p, o, "travel_to")
			id, err := p.host.ReserveAction(d)
			if err != nil {
				t.Fatal(err)
			}
			old := map[string]any{"capability": "travel_to", "phase": "travel_to_returned", "transport_written": true, "reconciliationRequired": true,
				"result": map[string]any{"sessionId": fallbackSession, "selfGuid": "4", "motionUnconfirmed": true, "moving": false, "traveling": false,
					"lastTransportFailure": map[string]any{"sequence": "2130", "opcode": float64(183), "outcomeUnknown": false, "error": "ground STOP transport scope is absent or no longer current"}}}
			_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionSettledUnverified, Payload: old}})
			if err != nil {
				t.Fatal(err)
			}
			o.Navigation.MotionUnconfirmed = true
			out := p.decide(observeSparseEncounter(t, p, o)).Output
			if out["action"] != nil || out["task"].(map[string]any)["uncertain"] != true {
				t.Fatal("original uncertain travel lost", out)
			}
			before, err := p.host.State(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			taskState := func(s behavior.SessionState) map[string]any {
				return s.Checkpoint["data"].(map[string]any)["tasks"].(map[string]any)["data"].(map[string]any)
			}
			original := taskState(before)["current"].(map[string]any)
			waitTaskCommand(t, p, map[string]any{"task": "go_to", "id": "new-walk", "mapId": float64(o.GetMapId()), "x": float64(self.X + 30), "y": float64(self.Y), "z": float64(self.Z)})
			d = pullAction(t, p, o, "stop_movement")
			a := d.Output["action"].(map[string]any)
			if a["targetGuid"] != "4" || a["rangeYards"] != float64(0) || d.Output["actionRequestId"] != "old-walk:cleanup-stop" {
				t.Fatal("cleanup was not a distinct self STOP", d.Output)
			}
			stopID, err := p.host.ReserveAction(d)
			if err != nil {
				t.Fatal(err)
			}
			payload := map[string]any{"capability": "stop_movement", "phase": "transport_written", "transport_written": true, "effect_observed": false,
				"policy_request_id": d.Output["actionRequestId"], "self_guid": "4", "target_guid": "4", "visit_id": fallbackGUID(o.VisitId), "sequence_id": "0"}
			outcome := behavior.ActionSettledUnverified
			if mode != "written" {
				payload["phase"] = "transport_unconfirmed_no_retry"
				payload["transport_written"] = false
				if mode == "unknown" {
					outcome = behavior.ActionUnknown
				}
			}
			_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: stopID, Outcome: outcome, Payload: payload}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = p.host.Reload(context.Background(), source, p.host.Status().Revision); err != nil {
				t.Fatal(err)
			}
			o.Navigation.MotionUnconfirmed = false
			o.Recovery = &actionsv1.RecoveryState{}
			o.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: 4, VisitId: o.VisitId, Phase: "stopped", Ready: true}
			d = p.decide(observeSparseEncounter(t, p, o))
			out = d.Output
			if mode != "written" {
				task := out["task"].(map[string]any)
				if out["action"] != nil || task["goalStatus"] != "blocked" || task["uncertain"] != true {
					t.Fatal("unwritten STOP released or resent cleanup", out)
				}
				g = out["goalIntent"].(map[string]any)
				nonce := g["plannerRequest"].(map[string]any)["id"]
				for range 2 {
					out = p.decide(observeSparseEncounter(t, p, o)).Output
					if out["action"] != nil || out["goalIntent"].(map[string]any)["plannerRequest"].(map[string]any)["id"] != nonce {
						t.Fatal("uncertain cleanup replayed/notified repeatedly", out)
					}
				}
				return
			}
			if a, _ := out["action"].(map[string]any); a["capability"] != "instance_entry_status" {
				t.Fatal("written+fresh STOP did not permit lease cleanup", out)
			}
			rangedReadReceipt(t, p, d, state, behavior.ActionConfirmed)
			d = pullAction(t, p, o, "release_interaction")
			releaseID, err := p.host.ReserveAction(d)
			if err != nil {
				t.Fatal(err)
			}
			_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: releaseID, Outcome: behavior.ActionConfirmed, Payload: map[string]any{"capability": "release_interaction", "phase": "interaction_released"}}})
			if err != nil {
				t.Fatal(err)
			}
			p.decide(observeSparseEncounter(t, p, o))
			after, err := p.host.State(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			retired := taskState(after)["retired"].(map[string]any)["old-walk"].(map[string]any)["task"].(map[string]any)
			archived := retired["travelCleanup"].(map[string]any)["original"].(map[string]any)
			if !reflect.DeepEqual(original["history"], archived["history"]) || !reflect.DeepEqual(original["uncertain"], archived["uncertain"]) || archived["token"] != "old-token" {
				t.Fatal("cleanup rewrote original uncertainty", original, archived)
			}
			if _, err = p.host.Reload(context.Background(), source, p.host.Status().Revision); err != nil {
				t.Fatal(err)
			}
			d = pullAction(t, p, o, "instance_entry_status")
			if d.Output["task"].(map[string]any)["id"] != "new-walk" {
				t.Fatal("superseding task never resumed", d.Output)
			}
		})
	}
}

// DMW 15 Dec 21:23 and 21:27: the travel_to reply was movement_not_dispatched
// with motionUnconfirmed while the tank reached the goal; the go_to waited in
// reconcile_travel_to forever. A body observed settled at the goal closes the
// uncertain walk without replaying it; away from the goal it still waits.
func TestGoToUncertainTravelSettlesWhenObservedAtGoal(t *testing.T) {
	// moving: the receipt's own result said the body was still walking
	// (Grommash's review): at the goal, the walk stays uncertain.
	for _, tc := range []struct{ atGoal, cancel, moving bool }{{true, false, false}, {false, false, false}, {true, true, false}, {true, false, true}} {
		atGoal := tc.atGoal
		p, o, _ := ownerGoalPolicy(t)
		g := registerOwnerGoal(t, p, o)
		plan := ownerGoalCommand("goal_plan")
		plan["plannerRequestId"] = g["plannerRequest"].(map[string]any)["id"]
		self := o.Players["4"]
		self.PositionRevision = 12
		self.MovementKnown = true
		goalX := self.X + 20
		plan["command"] = map[string]any{"task": "go_to", "id": "walk", "mapId": float64(o.GetMapId()), "x": float64(goalX), "y": float64(self.Y), "z": float64(self.Z)}
		waitTaskCommand(t, p, plan)
		d := pullAction(t, p, o, "instance_entry_status")
		rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
		d = pullAction(t, p, o, "acquire_idle_interaction")
		state := rangedStatusReply(o)
		state["interactionOwner"] = "exploration"
		state["interactionLeaseRemainingMs"] = "30000"
		rangedReadReceipt(t, p, d, map[string]any{"token": "walk-token", "state": state}, behavior.ActionConfirmed)
		d = pullAction(t, p, o, "plan_route_leg")
		rangedReadReceipt(t, p, d, rangedLegReply(o, [][3]float32{{self.X, self.Y, self.Z}, {goalX, self.Y, self.Z}}), behavior.ActionConfirmed)
		d = pullAction(t, p, o, "travel_to")
		id, err := p.host.ReserveAction(d)
		if err != nil {
			t.Fatal(err)
		}
		_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionSettledUnverified,
			Payload: map[string]any{"capability": "travel_to", "phase": "travel_to_returned", "transport_written": true, "reconciliationRequired": true, "effect_observed": false,
				"result": map[string]any{"sessionId": fallbackSession, "selfGuid": "4", "motionUnconfirmed": true, "moving": tc.moving, "traveling": false, "reason": "movement_not_dispatched"}}}})
		if err != nil {
			t.Fatal(err)
		}
		if tc.cancel {
			// Live 21:31: the plan was cancelled while the walk was uncertain
			// and the body not yet seen at its goal; the cleanup STOP was
			// written but no stopped targetMovement ever proved it.
			self.X += 5
			self.PositionRevision++
			p.decide(observeSparseEncounter(t, p, o))
			waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": "walk"})
			d = pullAction(t, p, o, "stop_movement")
			stopID, err := p.host.ReserveAction(d)
			if err != nil {
				t.Fatal(err)
			}
			_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: stopID, Outcome: behavior.ActionSettledUnverified,
				Payload: map[string]any{"capability": "stop_movement", "phase": "transport_written", "transport_written": true, "effect_observed": false,
					"policy_request_id": d.Output["actionRequestId"], "self_guid": "4", "target_guid": "4", "visit_id": fallbackGUID(o.VisitId), "sequence_id": "0"}}})
			if err != nil {
				t.Fatal(err)
			}
			if s := p.decide(observeSparseEncounter(t, p, o)).Output["task"].(map[string]any); s["phase"] != "destination_cleanup_needs_reconciliation" {
				t.Fatal("fixture did not reach the live cleanup wait", s)
			}
			self.X, self.PositionEstimated = goalX, true
			self.PositionRevision++
			d = p.decide(observeSparseEncounter(t, p, o))
			if s, _ := d.Output["task"].(map[string]any); s != nil && (s["phase"] == "destination_cleanup_needs_reconciliation" || s["uncertain"] == true) {
				t.Fatal("cancelled walk settled at its goal still waits to reconcile", d.Output)
			}
			continue
		}
		if atGoal {
			self.X = goalX
			self.PositionEstimated = true // The client's own estimate, as live.
		} else {
			self.X += 5
		}
		self.PositionRevision++
		self.Moving = false
		d = p.decide(observeSparseEncounter(t, p, o))
		a, _ := d.Output["action"].(map[string]any)
		task := d.Output["task"].(map[string]any)
		if tc.moving {
			if a != nil || task["uncertain"] != true {
				t.Fatal("closed a walk whose receipt reported motion", d.Output)
			}
		} else if atGoal {
			if a["capability"] != "instance_entry_status" || task["uncertain"] == true {
				t.Fatal("settled at goal but still reconciling the walk", d.Output)
			}
		} else if a != nil || task["uncertain"] != true {
			t.Fatal("uncertain walk away from its goal was closed or replayed", d.Output)
		}
	}
}
