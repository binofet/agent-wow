package world

import (
	"context"
	"encoding/json"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
)

func objectiveRouteRefusalFixture(t *testing.T, legacy, unknown bool, adjust ...func(*behavior.ActionReceipt)) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse, string, *behavior.ActionReceipt) {
	t.Helper()
	p, o, source := objectiveAreaNoticeFixture(t, true)
	o.MeleeKnown, o.Spells = true, nil
	d := p.decide(observeRanged(t, p, o, true))
	a, _ := d.Output["action"].(map[string]any)
	if a["capability"] != "approach_target" {
		t.Fatal("fixture lacks actual objective approach", d.Output)
	}
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	outcome, phase := behavior.ActionNotDispatched, "creature_clearance_route_unavailable"
	if legacy {
		outcome, phase = behavior.ActionSettledUnverified, "dispatch_unconfirmed_no_retry"
	}
	if unknown {
		outcome, phase = behavior.ActionUnknown, "transport_unconfirmed_no_retry"
	}
	payload := map[string]any{"capability": "approach_target", "self_guid": fallbackGUID(fallbackSelf), "target_guid": fallbackGUID(fallbackNPC),
		"visit_id": "2", "phase": phase, "transport_written": false, "effect_observed": false, "policy_request_id": d.Output["actionRequestId"]}
	if !legacy {
		payload["native_movement_phase"] = "creature_clearance_route_unavailable"
	}
	if unknown {
		payload["reconciliationRequired"], payload["transport_outcome_unknown"] = true, true
	}
	r := &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: outcome, Payload: payload}
	for _, change := range adjust {
		change(r)
	}
	if _, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: r}); err != nil {
		t.Fatal(err)
	}
	o.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: fallbackNPC, VisitId: 2, RangeYards: float32(a["rangeYards"].(float64)),
		RequireLos: a["requireLos"] == true, Phase: "creature_clearance_route_unavailable"}
	return p, o, source, r
}

func TestOwnerGoalObjectiveRouteRefusalPreservesUncertaintyAndCurrentWork(t *testing.T) {
	for _, mode := range []string{"unknown", "transport_unknown", "ambiguous", "reconciliation", "written", "wrong_visit", "wrong_target", "wrong_band", "moving", "motion_unconfirmed", "movement_owner", "party_rest", "changed_pair", "combat"} {
		t.Run(mode, func(t *testing.T) {
			p, o, source, receipt := objectiveRouteRefusalFixture(t, true, mode == "unknown", func(r *behavior.ActionReceipt) {
				switch mode {
				case "transport_unknown":
					r.Payload["transport_outcome_unknown"] = true
				case "ambiguous":
					r.Payload["correlation_ambiguous"] = true
				case "reconciliation":
					r.Payload["reconciliationRequired"] = true
				case "written":
					r.Payload["phase"], r.Payload["transport_written"] = "transport_written", true
				}
			})
			switch mode {
			case "wrong_visit":
				o.TargetMovement.VisitId++
			case "wrong_target":
				o.TargetMovement.TargetGuid++
			case "wrong_band":
				o.TargetMovement.RangeYards++
			case "moving":
				o.Players[fallbackGUID(fallbackSelf)].Moving = true
			case "motion_unconfirmed":
				o.Navigation.MotionUnconfirmed = true
			case "movement_owner":
				o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "independent-task", RemainingMs: 3000}
			case "party_rest":
				o.Players["3"].Power = 1
			case "changed_pair":
				o.Targets[fallbackGUID(fallbackNPC)].X++
				o.Targets[fallbackGUID(fallbackNPC)].PositionRevision++
			case "combat":
				addFallbackTarget(o, fallbackNPC+1, fallbackSelf, 1000)
				npc := o.Targets[fallbackGUID(fallbackNPC+1)]
				npc.MapId, npc.X, npc.Y, npc.Z = o.MapId, -90, 203.288, -4.985802
			}
			p.decide(observeRanged(t, p, o, true))
			out := p.decide(observeRanged(t, p, o, true)).Output
			objective := out["leadObjective"].(map[string]any)
			if objective["phase"] == "waiting_for_route_alternative" || objective["reason"] == "creature_clearance_route_unavailable" {
				t.Fatal("foreign, uncertain or busy context became route refusal", mode, out)
			}
			if mode == "unknown" {
				if p.host.Status().Pending != 1 || out["action"] != nil {
					t.Fatal("original UNKNOWN retired or replayed", out, p.host.Status())
				}
				if _, err := p.host.Reload(context.Background(), source, p.host.Status().Revision); err != nil {
					t.Fatal(err)
				}
				out = p.decide(observeRanged(t, p, o, true)).Output
				state, err := p.host.State(context.Background())
				if err != nil || p.host.Status().Pending != 1 || out["action"] != nil || !objectiveRetainsAction(state.Checkpoint, receipt.ActionID, "unknown") {
					t.Fatal("reload lost original uncertainty", out, state, err)
				}
			}
		})
	}
}

func TestOwnerGoalObjectiveRouteRefusalRequestsOnePlanWithoutRewritingReceipt(t *testing.T) {
	for _, legacy := range []bool{true, false} {
		t.Run(map[bool]string{true: "installed_receipt", false: "typed_refusal"}[legacy], func(t *testing.T) {
			p, o, source, receipt := objectiveRouteRefusalFixture(t, legacy, false)
			p.decide(observeRanged(t, p, o, true))
			out := p.decide(observeRanged(t, p, o, true)).Output
			obj := out["leadObjective"].(map[string]any)
			g := out["goalIntent"].(map[string]any)
			request, _ := g["plannerRequest"].(map[string]any)
			if obj["phase"] != "waiting_for_route_alternative" || obj["goalStatus"] != "blocked" || obj["reason"] != "creature_clearance_route_unavailable" ||
				g["phase"] != "planning" || request["reason"] != "child_navigation_blocked" || out["action"] != nil || p.host.Status().Pending != 0 {
				s, _ := p.host.State(context.Background())
				t.Fatal("known current route refusal silently held or replayed", out, s.Checkpoint["data"].(map[string]any)["commands"])
			}
			child := g["child"].(map[string]any)
			if child["id"] != "empty-area-child" || child["commandSequence"] == nil {
				t.Fatal("replaced original child", g)
			}
			state, err := p.host.State(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			objective := state.Checkpoint["data"].(map[string]any)["commands"].(map[string]any)["data"].(map[string]any)["leadObjective"].(map[string]any)
			old := objective["lastReceipt"].(map[string]any)
			got, _ := json.Marshal(map[string]any{"outcome": old["outcome"], "payload": old["payload"]})
			want, _ := json.Marshal(map[string]any{"outcome": receipt.Outcome, "payload": receipt.Payload})
			if string(got) != string(want) {
				t.Fatal("rewrote original receipt", old, receipt)
			}
			if legacy && objective["positionCheck"] == nil {
				t.Fatal("erased installed check custody", objective)
			}
			nonce := request["id"]
			for range 2 {
				out = p.decide(observeRanged(t, p, o, true)).Output
				if out["action"] != nil || out["goalIntent"].(map[string]any)["plannerRequest"].(map[string]any)["id"] != nonce {
					t.Fatal("repeated planner notice or movement", out)
				}
			}
			if _, err = p.host.Reload(context.Background(), source, p.host.Status().Revision); err != nil {
				t.Fatal(err)
			}
			out = p.decide(observeRanged(t, p, o, true)).Output
			if out["goalIntent"].(map[string]any)["plannerRequest"].(map[string]any)["id"] != nonce {
				t.Fatal("reload repeated planner notice", out)
			}
		})
	}
}
