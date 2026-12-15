package world

import (
	"context"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// K20: a lead's melee START that the realm never confirmed left the lead in
// waiting_for_action_receipt and the client's encounter melee owning the body
// for 25 minutes. The policy now presses the documented withdrawal STOP for
// that exact START as a new, distinct press, keeps the original START's result
// in custody, and never replays it.
func TestLeaderObjectiveWithdrawsUnconfirmedMeleeStart(t *testing.T) {
	for _, mode := range []string{"lead_active", "transport_unknown", "lead_canceled", "no_revision", "withdrawal_refused", "newer_start"} {
		t.Run(mode, func(t *testing.T) {
			p, obs := leadObjectiveFixture(t, fallbackSelf)
			target := fallbackGUID(fallbackNPC)
			npc := obs.Targets[target]
			npc.MeleeReady, npc.PositionRevision = true, 4
			obs.MeleeKnown, obs.Spells = true, nil
			obs.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: fallbackNPC, VisitId: 1, RangeYards: 3.5, RequireLos: true, Ready: true, Phase: "in_position"}
			objectiveTick(t, p, obs, "guardian_selected")
			d := objectiveTick(t, p, obs, "waiting_for_action_receipt")
			get := func(d behavior.Decision) map[string]any { a, _ := d.Output["action"].(map[string]any); return a }
			if a := get(d); a["capability"] != "melee_start" || a["targetGuid"] != target {
				t.Fatal("missing initial start", a)
			}
			startID, err := p.host.ReserveAction(d)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "lead_canceled" {
				waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": "west-one"})
			}
			start := map[string]any{"capability": "melee_start", "self_guid": "4", "visit_id": "1", "target_guid": target, "enabled": true,
				"effect_observed": false, "transport_written": true, "phase": "outcome_unconfirmed_no_retry", "policy_request_id": d.Output["actionRequestId"]}
			if mode != "no_revision" {
				start["operation_revision"] = "4242"
			}
			startOutcome := behavior.ActionSettledUnverified
			if mode == "transport_unknown" {
				// The START's own write was uncertain: UNKNOWN, never replayed.
				start["transport_written"], start["phase"] = false, "transport_unconfirmed_no_retry"
				startOutcome = behavior.ActionUnknown
			}
			if _, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: startID,
				Outcome: startOutcome, Payload: start}}); err != nil {
				t.Fatal(err)
			}
			if mode == "no_revision" {
				// Without the client's revision there is nothing exact to
				// withdraw. Report it; never replay the START or guess.
				for i := 0; i < 2; i++ {
					q := objectiveTick(t, p, obs, "waiting_for_melee_withdrawal")
					if get(q) != nil {
						t.Fatal("acted without the START's revision", get(q))
					}
				}
				return
			}
			q := p.decide(observeSparseEncounter(t, p, obs))
			stop := get(q)
			if stop["capability"] != "melee_stop" || stop["expectedStartRevision"] != "4242" || stop["targetGuid"] != target ||
				stop["visitId"] != "1" || q.Output["actionRequestId"] == nil || q.Output["actionRequestId"] == d.Output["actionRequestId"] {
				t.Fatalf("did not press a distinct withdrawal STOP: action=%v request=%v lead=%v", stop, q.Output["actionRequestId"], q.Output["leadObjective"])
			}
			stopID, err := p.host.ReserveAction(q)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "newer_start" {
				// buddy-actions withdraws only the newest START. A receipt naming
				// another own START seen later (a recreated module's new epoch can
				// make its revision numerically lower, as here) (here on this reservation; the policy reads
				// only its payload) retires the owed STOP instead of pressing a
				// STOP the client must refuse.
				newer := map[string]any{"capability": "melee_start", "self_guid": "4", "visit_id": "1", "target_guid": target, "enabled": true,
					"effect_observed": false, "transport_written": true, "phase": "transport_written", "operation_revision": "17"}
				if _, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: stopID,
					Outcome: behavior.ActionTransportAccepted, Payload: newer}}); err != nil {
					t.Fatal(err)
				}
				for i := 0; i < 2; i++ {
					r := p.decide(observeSparseEncounter(t, p, obs))
					if a := get(r); a != nil && a["capability"] == "melee_stop" {
						t.Fatal("pressed a STOP naming an older START", a)
					}
					if status, _ := r.Output["leadObjective"].(map[string]any); status["phase"] == "waiting_for_melee_withdrawal" {
						t.Fatal("lead still waits on a superseded withdrawal", status)
					}
				}
				state, err := p.host.State(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				w := state.Checkpoint["data"].(map[string]any)["commands"].(map[string]any)["data"].(map[string]any)["meleeWithdrawal"].(map[string]any)
				if w["phase"] != "superseded_by_newer_start" || w["start"].(map[string]any)["action_id"] != fallbackGUID(startID) {
					t.Fatal("superseded withdrawal lost its record", w)
				}
				return
			}
			withdrawal := map[string]any{"capability": "melee_stop", "self_guid": "4", "visit_id": "1", "target_guid": target, "enabled": false,
				"effect_observed": false, "transport_written": true, "phase": "client_withdrawal_written", "expected_start_revision": "4242"}
			outcome := behavior.ActionSettledUnverified
			if mode == "withdrawal_refused" {
				withdrawal["transport_written"], withdrawal["phase"] = false, "not_dispatched"
				withdrawal["policy_request_id"] = q.Output["actionRequestId"]
				outcome = behavior.ActionNotDispatched
			}
			if _, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: stopID,
				Outcome: outcome, Payload: withdrawal}}); err != nil {
				t.Fatal(err)
			}
			if mode == "withdrawal_refused" {
				// A definite refusal wrote nothing: a later distinct press is allowed.
				r := p.decide(observeSparseEncounter(t, p, obs))
				again := get(r)
				if again["capability"] != "melee_stop" || again["expectedStartRevision"] != "4242" || r.Output["actionRequestId"] == q.Output["actionRequestId"] {
					t.Fatal("refused withdrawal was not pressed anew", again, r.Output["actionRequestId"])
				}
				return
			}
			r := p.decide(observeSparseEncounter(t, p, obs))
			if a := get(r); a != nil && a["capability"] == "melee_stop" {
				t.Fatal("pressed the withdrawal twice", a)
			}
			status, _ := r.Output["leadObjective"].(map[string]any)
			if mode == "lead_canceled" {
				if status["phase"] != "canceled" || get(r) != nil {
					t.Fatal("canceled lead acted", status, get(r))
				}
			} else if status["phase"] == "waiting_for_action_receipt" && get(r) == nil || status["phase"] == "waiting_for_melee_withdrawal" {
				t.Fatal("lead still waits on the withdrawn START", status)
			} else if a := get(r); a != nil && a["capability"] == "melee_start" && r.Output["actionRequestId"] == d.Output["actionRequestId"] {
				t.Fatal("replayed the original START", a)
			}
			state, err := p.host.State(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			cmds := state.Checkpoint["data"].(map[string]any)["commands"].(map[string]any)["data"].(map[string]any)
			w, _ := cmds["meleeWithdrawal"].(map[string]any)
			kept, _ := w["start"].(map[string]any)
			if kept == nil || kept["action_id"] != fallbackGUID(startID) || w["phase"] != "client_withdrawal_written" {
				t.Fatal("lost the original START's result or the withdrawal's", w)
			}
		})
	}
}
