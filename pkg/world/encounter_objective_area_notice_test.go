package world

import (
	"context"
	"reflect"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
)

func objectiveAreaNoticeFixture(t *testing.T, melee bool) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse, string) {
	t.Helper()
	mode := "ordinary"
	if melee {
		mode = "melee"
	}
	p, o, source := emptyObjectiveGoalFixture(t, mode)
	target := o.Targets[fallbackGUID(fallbackNPC)]
	target.X, target.Y, target.Z = -70, 203.288, -4.985802
	d := p.decide(observeRanged(t, p, o, true))
	if d.Output["leadObjective"].(map[string]any)["selectedGuid"] != fallbackGUID(fallbackNPC) || d.Output["action"] != nil {
		t.Fatal("fixture did not select unentered objective", d.Output)
	}
	return p, o, source
}
func leaveObjectiveArea(o *actionsv1.EncounterObservationResponse) {
	for _, p := range o.Players {
		p.X = -150
		p.PositionRevision++
	}
}
func TestOwnerGoalObjectiveAreaHoldRequestsOneContextPlan(t *testing.T) {
	for _, melee := range []bool{false, true} {
		t.Run(map[bool]string{false: "ranged", true: "melee"}[melee], func(t *testing.T) {
			p, o, source := objectiveAreaNoticeFixture(t, melee)
			before, err := p.host.State(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			oldChild := before.Checkpoint["data"].(map[string]any)["goalIntent"].(map[string]any)["goal"].(map[string]any)["child"]
			leaveObjectiveArea(o)
			d := p.decide(observeRanged(t, p, o, true))
			out := d.Output
			objective, _ := out["leadObjective"].(map[string]any)
			g, _ := out["goalIntent"].(map[string]any)
			request, _ := g["plannerRequest"].(map[string]any)
			if objective["phase"] != "waiting_for_objective_area" || objective["goalStatus"] != "blocked" || objective["reason"] != "leader_outside_authorized_objective_area" || g["phase"] != "planning" || request["reason"] != "child_navigation_blocked" || out["action"] != nil {
				t.Fatal("stopped out-of-area child silently held or moved", out)
			}
			child := g["child"].(map[string]any)
			old := oldChild.(map[string]any)
			if child["id"] != old["id"] || child["commandSequence"] != old["commandSequence"] || objective["selectedGuid"] != fallbackGUID(fallbackNPC) || p.host.Status().Pending != 0 {
				t.Fatal("replaced child/target or custody", out)
			}
			nonce := request["id"]
			for range 2 {
				out = p.decide(observeRanged(t, p, o, true)).Output
				if out["goalIntent"].(map[string]any)["plannerRequest"].(map[string]any)["id"] != nonce || out["action"] != nil {
					t.Fatal("repeated notice or action", out)
				}
			}
			after, err := p.host.State(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			objectiveState := func(s behavior.SessionState) map[string]any {
				return s.Checkpoint["data"].(map[string]any)["commands"].(map[string]any)["data"].(map[string]any)["leadObjective"].(map[string]any)
			}
			if !reflect.DeepEqual(objectiveState(before), objectiveState(after)) {
				t.Fatal("notification changed the original objective", objectiveState(before), objectiveState(after))
			}
			if _, err = p.host.Reload(context.Background(), source, p.host.Status().Revision); err != nil {
				t.Fatal(err)
			}
			out = p.decide(observeRanged(t, p, o, true)).Output
			if out["goalIntent"].(map[string]any)["plannerRequest"].(map[string]any)["id"] != nonce {
				t.Fatal("reload minted a notice", out)
			}
		})
	}
}
func TestOwnerGoalObjectiveAreaNoticePreservesWorkAndUnknown(t *testing.T) {
	for _, mode := range []string{"moving", "active_approach", "unknown_receipt", "unknown_pose", "inferred_pose", "unknown_movement", "party_rest", "combat", "movement_lease", "explicit_wait"} {
		t.Run(mode, func(t *testing.T) {
			p, o, _ := objectiveAreaNoticeFixture(t, false)
			if mode == "active_approach" || mode == "unknown_receipt" {
				d := p.decide(observeRanged(t, p, o, true))
				a, _ := d.Output["action"].(map[string]any)
				if a["capability"] != "approach_target" {
					t.Fatal("fixture lacks actual approach", d.Output)
				}
				id, err := p.host.ReserveAction(d)
				if err != nil {
					t.Fatal(err)
				}
				outcome, phase := behavior.ActionSettledUnverified, "transport_written"
				written := true
				if mode == "unknown_receipt" {
					outcome, phase, written = behavior.ActionUnknown, "transport_unconfirmed_no_retry", false
				}
				_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: outcome, Payload: map[string]any{"capability": "approach_target", "policy_request_id": d.Output["actionRequestId"], "target_guid": fallbackGUID(fallbackNPC), "transport_written": written, "phase": phase}}})
				if err != nil {
					t.Fatal(err)
				}
				o.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: fallbackNPC, VisitId: o.VisitId, RangeYards: 30, MinRangeYards: 8, RequireLos: true, Phase: "approaching"}
			}
			leaveObjectiveArea(o)
			switch mode {
			case "moving":
				o.Players["4"].Moving = true
			case "unknown_pose":
				o.Players["4"].PositionKnown = false
			case "inferred_pose":
				o.Players["4"].PositionInferred = true
			case "unknown_movement":
				o.Players["4"].MovementKnown = false
			case "party_rest":
				o.Players["3"].Power = 10
			case "combat":
				addFallbackTarget(o, fallbackNPC+1, fallbackSelf, 1000)
				npc := o.Targets[fallbackGUID(fallbackNPC+1)]
				npc.MapId = o.MapId
				npc.X, npc.Y, npc.Z = -148, 203.288, -4.985802
			case "movement_lease":
				o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "existing-rest", RemainingMs: 10000}
			case "explicit_wait":
				waitTaskCommand(t, p, map[string]any{"task": "wait_for_pull", "id": "intentional-wait"})
			}
			d := p.decide(observeRanged(t, p, o, true))
			objective, _ := d.Output["leadObjective"].(map[string]any)
			g, _ := d.Output["goalIntent"].(map[string]any)
			if objective["goalStatus"] == "blocked" || objective["reason"] == "leader_outside_authorized_objective_area" {
				t.Fatal("active/unknown/intentional work became area block", mode, d.Output)
			}
			if mode != "explicit_wait" && g["plannerRequest"] != nil {
				t.Fatal("work or unknown triggered parent", mode, d.Output)
			}
			if mode == "active_approach" && objective["phase"] != "waiting_for_objective_area" {
				t.Fatal("did not exercise cached approach bypass", d.Output)
			}
			if mode == "unknown_receipt" && (p.host.Status().Pending != 1 || d.Output["action"] != nil) {
				t.Fatal("retired or replayed original UNKNOWN", d.Output, p.host.Status())
			}
		})
	}
}
