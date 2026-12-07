package world

import (
	"context"
	"reflect"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

func emptyObjectiveGoalFixture(t *testing.T, mode string) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse, string) {
	t.Helper()
	p, o, source := ownerGoalPolicy(t)
	o.Party.Group.LeaderGuid = fallbackSelf
	o.NearbyCreaturesComplete = true
	for _, player := range o.Players {
		player.MapId = proto.Uint32(429)
		player.X, player.Y, player.Z = -92.0202, 203.288, -4.985802
		player.PositionKnown, player.MovementKnown, player.HealthKnown, player.PowerKnown, player.CombatKnown = true, true, true, true, true
		player.Health, player.MaxHealth, player.Power, player.MaxPower = 100, 100, 100, 100
		player.PositionRevision = 1
	}
	o.MapId = proto.Uint32(429)
	o.VisitId = 2
	o.Spells["3018"] = &actionsv1.EncounterSpell{Known: true, Ready: true, Available: true, MetadataKnown: true, MinRange: 5, MaxRange: 30}
	addFallbackTarget(o, fallbackNPC, 0, 1000)
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.MapId = proto.Uint32(429)
	npc.Entry = 11458
	npc.PositionRevision = 1
	// The retained incident's nearest matching body was 92.162yd from this
	// exact55yd objective. Its known position does not authorize expanding it.
	npc.X, npc.Y, npc.Z = -12.8258, 250.3, -8.44244
	if mode == "protected" || mode == "unattackable" || mode == "ordinary" || mode == "historical" || mode == "unknown_receipt" {
		npc.X, npc.Y, npc.Z = -70, 203.288, -4.985802
	}
	if mode == "protected" || mode == "historical" {
		npc.Protected = true
	}
	if mode == "unattackable" {
		npc.Attackable = false
	}
	if mode == "pose_unknown" {
		npc.PositionKnown = false
	}
	p.decide(observeRanged(t, p, o, true))
	g := registerOwnerGoal(t, p, o)
	v := ownerGoalCommand("goal_plan")
	v["plannerRequestId"] = g["plannerRequest"].(map[string]any)["id"]
	command := map[string]any{"task": "lead_objective", "id": "empty-area-child", "sessionId": fallbackSession, "selfGuid": "4", "groupGuid": "7", "visitId": "2", "mapId": 429,
		"anchor": map[string]any{"x": -92.0202, "y": 203.288, "z": -4.985802}, "radiusYards": 55, "entries": []any{11458, 11459, 14303, 11480, 11483}, "minHealthPercent": 90, "minManaPercent": 70,
		"pullSpellId": 3018, "pullMinRangeYards": 8}
	if mode == "melee" {
		delete(command, "pullSpellId")
		delete(command, "pullMinRangeYards")
	}
	v["command"] = command
	waitTaskCommand(t, p, v)
	return p, o, source
}

func TestOwnerGoalEmptyObjectiveRequestsOneFreshPlanWithoutChangingArea(t *testing.T) {
	for _, mode := range []string{"ranged", "melee", "historical"} {
		t.Run(mode, func(t *testing.T) {
			p, o, source := emptyObjectiveGoalFixture(t, mode)
			if mode == "historical" {
				p.decide(observeRanged(t, p, o, true))
				npc := o.Targets[fallbackGUID(fallbackNPC)]
				npc.X, npc.Y, npc.Z = -12.8258, 250.3, -8.44244
				npc.PositionRevision++
				npc.Protected = false
			}
			d := p.decide(observeRanged(t, p, o, true))
			out := d.Output
			objective, _ := out["leadObjective"].(map[string]any)
			goal, _ := out["goalIntent"].(map[string]any)
			request, _ := goal["plannerRequest"].(map[string]any)
			if objective["phase"] != "waiting_for_objective_candidates" || objective["reason"] != "no_observed_living_targets_in_objective_area" || objective["goalStatus"] != "blocked" || goal["phase"] != "planning" || request["reason"] != "child_navigation_blocked" || out["action"] != nil {
				t.Fatal("empty complete area remained silently playing or invented a pull", out)
			}
			child := goal["child"].(map[string]any)
			nonce := request["id"]
			before, err := p.host.State(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			original := before.Checkpoint["data"].(map[string]any)["commands"].(map[string]any)["data"].(map[string]any)["leadObjective"].(map[string]any)
			if original["radiusYards"] != float64(55) || original["selected"] != nil || original["operation"] != nil || original["ended"] != nil || child["id"] != "empty-area-child" || p.host.Status().Pending != 0 {
				t.Fatal("changed original objective/custody", original, child)
			}
			for range 2 {
				out = p.decide(observeRanged(t, p, o, true)).Output
				g := out["goalIntent"].(map[string]any)
				if g["plannerRequest"].(map[string]any)["id"] != nonce || !reflect.DeepEqual(g["child"], child) || out["action"] != nil {
					t.Fatal("unchanged condition replayed planner or changed child", out)
				}
			}
			if _, err = p.host.Reload(context.Background(), source, p.host.Status().Revision); err != nil {
				t.Fatal(err)
			}
			out = p.decide(observeRanged(t, p, o, true)).Output
			if out["goalIntent"].(map[string]any)["plannerRequest"].(map[string]any)["id"] != nonce {
				t.Fatal("reload invented another planner request", out)
			}
		})
	}
}

func TestOwnerGoalEmptyObjectiveDoesNotReplaceExistingWaitsOrUnknown(t *testing.T) {
	for _, mode := range []string{"incomplete", "protected", "unattackable", "pose_unknown", "party_unready", "current_fight", "ordinary", "unknown_receipt"} {
		t.Run(mode, func(t *testing.T) {
			p, o, _ := emptyObjectiveGoalFixture(t, mode)
			switch mode {
			case "incomplete":
				o.NearbyCreaturesComplete = false
			case "party_unready":
				o.Players["3"].Power = 10
			case "current_fight":
				addFallbackTarget(o, fallbackNPC+1, fallbackSelf, 1000)
				o.Targets[fallbackGUID(fallbackNPC+1)].MapId = proto.Uint32(429)
				o.Targets[fallbackGUID(fallbackNPC+1)].X, o.Targets[fallbackGUID(fallbackNPC+1)].Y, o.Targets[fallbackGUID(fallbackNPC+1)].Z = -90, 203.288, -4.985802
			}
			d := p.decide(observeRanged(t, p, o, true))
			if mode == "unknown_receipt" {
				d = p.decide(observeRanged(t, p, o, true))
				a, _ := d.Output["action"].(map[string]any)
				if a["capability"] != "approach_target" {
					t.Fatal("fixture did not enter real ranged approach", d.Output)
				}
				id, err := p.host.ReserveAction(d)
				if err != nil {
					t.Fatal(err)
				}
				_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionUnknown, Payload: map[string]any{"capability": "approach_target", "policy_request_id": d.Output["actionRequestId"], "target_guid": fallbackGUID(fallbackNPC), "transport_written": false, "phase": "transport_unconfirmed_no_retry"}}})
				if err != nil {
					t.Fatal(err)
				}
				delete(o.Targets, fallbackGUID(fallbackNPC))
				d = p.decide(observeRanged(t, p, o, true))
				if p.host.Status().Pending != 1 || d.Output["action"] != nil {
					t.Fatal("original UNKNOWN retired or replayed", d.Output, p.host.Status())
				}
			}
			objective, _ := d.Output["leadObjective"].(map[string]any)
			goal, _ := d.Output["goalIntent"].(map[string]any)
			if objective["goalStatus"] == "blocked" || objective["phase"] == "waiting_for_objective_candidates" || goal["plannerRequest"] != nil || goal["phase"] != "playing" {
				t.Fatal("existing wait/defense became empty-area block", mode, d.Output)
			}
		})
	}
}
