package world

import (
	"context"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

func leadObjectiveFixture(t *testing.T, leader uint64) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	p, obs := newFallbackPolicyTest(t, ""), fallbackObservation()
	obs.Party = &actionsv1.EncounterParty{Group: fallbackRoster(true)}
	obs.Party.Group.LeaderGuid = leader
	obs.Players["3"] = fallbackPlayer(fallbackLeader)
	for _, player := range obs.Players {
		player.PositionKnown, player.HealthKnown, player.CombatKnown, player.PowerKnown, player.MovementKnown = true, true, true, true, true
		player.Health, player.MaxHealth, player.Power, player.MaxPower = 100, 100, 100, 100
	}
	obs.NearbyCreaturesComplete = true
	for i := uint64(0); i < 4; i++ {
		addFallbackTarget(obs, fallbackNPC+i, 0, 1000)
		npc := obs.Targets[fallbackGUID(fallbackNPC+i)]
		npc.X, npc.Entry = float32(i+1), 800
	}
	obs.Targets[fallbackGUID(fallbackNPC+2)].Entry = 900
	obs.Targets[fallbackGUID(fallbackNPC+3)].X = 40
	p.decide(observeSparseEncounter(t, p, obs))
	commandLeadObjective(t, p, "west-one")
	return p, obs
}

func commandLeadObjective(t *testing.T, p *fallbackPolicyTest, id string) {
	t.Helper()
	waitTaskCommand(t, p, map[string]any{
		"task": "lead_objective", "id": id, "sessionId": fallbackSession, "selfGuid": "4", "groupGuid": "7",
		"visitId": "1", "mapId": 0, "anchor": map[string]any{"x": 0, "y": 0, "z": 0}, "radiusYards": 12,
		"entries": []any{800}, "minHealthPercent": 80, "minManaPercent": 65,
	})
}

func objectiveTick(t *testing.T, p *fallbackPolicyTest, obs *actionsv1.EncounterObservationResponse, phase string) behavior.Decision {
	t.Helper()
	d := p.decide(observeSparseEncounter(t, p, obs))
	status, _ := d.Output["leadObjective"].(map[string]any)
	if status["phase"] != phase {
		t.Fatalf("want %s, got status=%v action=%v focus=%v queue=%v", phase, status, d.Output["action"], d.Output["focusGuid"], d.Output["queue"])
	}
	return d
}

func settleObjectiveAction(t *testing.T, p *fallbackPolicyTest, d behavior.Decision, target string, outcome behavior.ActionOutcome) {
	t.Helper()
	action, _ := d.Output["action"].(map[string]any)
	if action["capability"] != "offense" || action["targetGuid"] != target || d.Output["actionRequestId"] == nil {
		t.Fatalf("unexpected objective action %v with request %v", action, d.Output["actionRequestId"])
	}
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{"capability": "offense", "policy_request_id": d.Output["actionRequestId"], "target_guid": target, "transport_written": true}
	// Runtime echoes the Lua request on transport. A subsequent native effect
	// names the original reservation and target without echoing the Lua request.
	steps := []behavior.ActionOutcome{outcome}
	if outcome == behavior.ActionConfirmed {
		steps = []behavior.ActionOutcome{behavior.ActionTransportAccepted, outcome}
	}
	for _, step := range steps {
		if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
			SessionID: fallbackSession, ActionID: id, Outcome: step, Payload: payload,
		}}); err != nil {
			t.Fatal(err)
		}
		delete(payload, "policy_request_id")
	}
}

func TestLeaderObjectivePullsSuccessiveObservedGuardians(t *testing.T) {
	p, obs := leadObjectiveFixture(t, fallbackSelf)
	first, second := fallbackGUID(fallbackNPC), fallbackGUID(fallbackNPC+1)
	obs.Players["3"].Power = 25
	if d := objectiveTick(t, p, obs, "waiting_for_party_readiness"); d.Output["action"] != nil {
		t.Fatal(d.Output["action"])
	}
	obs.Players["3"].Power = 100
	obs.Targets[second].Protected = true
	d := objectiveTick(t, p, obs, "guardian_selected")
	if d.Output["leadObjective"].(map[string]any)["selectedGuid"] != first || d.Output["action"] != nil {
		t.Fatal(d.Output)
	}
	if _, err := p.host.Reload(context.Background(), readEncounterBundle(t)+"\n-- keep chosen guardian", p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	// A separately engaged add attacking our party outranks the staged pull.
	other := fallbackGUID(fallbackNPC + 2)
	addFallbackTarget(obs, fallbackNPC+2, fallbackLeader, 400)
	d = objectiveTick(t, p, obs, "defending_current_encounter")
	if d.Output["action"].(map[string]any)["targetGuid"] != other || d.Output["actionRequestId"] != nil {
		t.Fatal(d.Output)
	}
	add := obs.Targets[other]
	delete(obs.Targets, other)
	delete(obs.Engagement, other)
	if d = objectiveTick(t, p, obs, "defending_current_encounter"); d.Output["action"] != nil {
		t.Fatal("disappearance of a known add admitted a future pull", d.Output)
	}
	obs.Targets[other] = add
	add.Alive = proto.Bool(false)
	d = objectiveTick(t, p, obs, "waiting_for_action_receipt")
	settleObjectiveAction(t, p, d, first, behavior.ActionConfirmed)
	if d = objectiveTick(t, p, obs, "waiting_for_engagement"); d.Output["action"] != nil {
		t.Fatal("repeated first pull", d.Output)
	}
	old := obs.Targets[first]
	delete(obs.Targets, first)
	if d = objectiveTick(t, p, obs, "waiting_for_engagement"); d.Output["action"] != nil {
		t.Fatal("lost sight advanced the objective", d.Output)
	}
	obs.Targets[first] = old
	old.Alive = proto.Bool(false)
	if d = objectiveTick(t, p, obs, "waiting_for_authorized_guardians"); d.Output["action"] != nil {
		t.Fatal("broke crowd control", d.Output)
	}
	obs.Targets[second].Protected = false
	objectiveTick(t, p, obs, "guardian_selected")
	d = objectiveTick(t, p, obs, "waiting_for_action_receipt")
	settleObjectiveAction(t, p, d, second, behavior.ActionConfirmed)
	obs.Targets[second].Alive = proto.Bool(false)
	d = objectiveTick(t, p, obs, "observed_guardians_defeated_pylon_unverified")
	dead := d.Output["leadObjective"].(map[string]any)["defeated"].(map[string]any)
	if len(dead) != 2 || dead[first] != true || dead[second] != true || d.Output["action"] != nil {
		t.Fatal(d.Output)
	}
	commandLeadObjective(t, p, "west-one")
	objectiveTick(t, p, obs, "observed_guardians_defeated_pylon_unverified")
}

func TestLeaderObjectiveWaitsForVisibleGuardianWithUnknownAttackability(t *testing.T) {
	p, obs := leadObjectiveFixture(t, fallbackSelf)
	first, second := fallbackGUID(fallbackNPC), fallbackGUID(fallbackNPC+1)
	obs.Targets[second].Attackable = false
	objectiveTick(t, p, obs, "guardian_selected")
	settleObjectiveAction(t, p, objectiveTick(t, p, obs, "waiting_for_action_receipt"), first, behavior.ActionConfirmed)
	obs.Targets[first].Alive = proto.Bool(false)
	if d := objectiveTick(t, p, obs, "waiting_for_authorized_guardians"); d.Output["action"] != nil {
		t.Fatal("incomplete attack flags admitted movement", d.Output)
	}
	obs.Targets[second].Attackable = true
	objectiveTick(t, p, obs, "guardian_selected")
	settleObjectiveAction(t, p, objectiveTick(t, p, obs, "waiting_for_action_receipt"), second, behavior.ActionConfirmed)
}

func TestLeaderObjectiveBindsAnApproachToItsTarget(t *testing.T) {
	for _, mode := range []string{"written", "checked_without_write", "transport_unknown"} {
		t.Run(mode, func(t *testing.T) {
			p, obs := leadObjectiveFixture(t, fallbackSelf)
			first, second := fallbackGUID(fallbackNPC), fallbackGUID(fallbackNPC+1)
			obs.MeleeKnown, obs.Spells = true, nil
			objectiveTick(t, p, obs, "guardian_selected")
			d := objectiveTick(t, p, obs, "waiting_for_action_receipt")
			a := d.Output["action"].(map[string]any)
			if a["capability"] != "approach_target" || a["targetGuid"] != first {
				t.Fatal(a)
			}
			id, err := p.host.ReserveAction(d)
			if err != nil {
				t.Fatal(err)
			}
			phase := map[string]string{"written": "transport_written", "checked_without_write": "dispatch_unconfirmed_no_retry", "transport_unknown": "transport_unconfirmed_no_retry"}[mode]
			if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
				SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionSettledUnverified, Payload: map[string]any{
					"policy_request_id": d.Output["actionRequestId"], "target_guid": first, "capability": "approach_target",
					"phase": phase, "transport_written": mode == "written",
				},
			}}); err != nil {
				t.Fatal(err)
			}
			obs.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: fallbackNPC, VisitId: 1, RangeYards: 3.5, RequireLos: true}
			target := first
			switch mode {
			case "written":
				obs.Players["4"].Moving = true
				obs.TargetMovement.Phase = "approaching"
				obs.Targets[first].Alive = proto.Bool(false)
				if d := objectiveTick(t, p, obs, "waiting_for_stopped_body"); d.Output["action"] != nil {
					t.Fatal(d.Output)
				}
				obs.Players["4"].Moving = false
				obs.TargetMovement.Phase = "stopped"
				target = second
				objectiveTick(t, p, obs, "guardian_selected")
			case "checked_without_write":
				if d := objectiveTick(t, p, obs, "waiting_for_checked_target_position"); d.Output["action"] != nil {
					t.Fatal("repeated a range check", d.Output)
				}
				obs.TargetMovement.Ready, obs.TargetMovement.Phase, obs.TargetMovement.RangeYards = true, "in_position", 30
				obs.Targets[first].MeleeReady = true
				if d := objectiveTick(t, p, obs, "waiting_for_checked_target_position"); d.Output["action"] != nil {
					t.Fatal("a different range check advanced the original pull", d.Output)
				}
				obs.TargetMovement.RangeYards = 3.5
			}
			obs.TargetMovement.TargetGuid = obs.Targets[target].Guid
			obs.TargetMovement.Ready, obs.TargetMovement.Phase = true, "in_position"
			obs.Targets[target].MeleeReady = true
			d = objectiveTick(t, p, obs, "waiting_for_action_receipt")
			action, _ := d.Output["action"].(map[string]any)
			if mode == "transport_unknown" {
				if action != nil {
					t.Fatal("advanced actual uncertain movement", d.Output)
				}
			} else if action["capability"] != "melee_start" || action["targetGuid"] != target || d.Output["actionRequestId"] == nil {
				t.Fatal("expected fresh melee reservation", d.Output)
			}
		})
	}
}

func TestLeaderObjectiveScopeCancelAndUnknown(t *testing.T) {
	for _, change := range []string{"wrong_leader", "visit", "roster", "cancel", "new_command", "unknown"} {
		t.Run(change, func(t *testing.T) {
			leader := fallbackSelf
			if change == "wrong_leader" {
				leader = fallbackLeader
			}
			p, obs := leadObjectiveFixture(t, leader)
			phase := "not_current_group_leader"
			if change == "wrong_leader" {
				// A promotion after the request cannot authorize the old command.
				obs.Party.Group.LeaderGuid = fallbackSelf
			} else {
				objectiveTick(t, p, obs, "guardian_selected")
				switch change {
				case "visit":
					obs.VisitId, phase = 2, "scope_changed"
				case "roster":
					obs.Party.Group.Members[1].Guid, phase = 9, "roster_changed"
				case "new_command":
					waitTaskCommand(t, p, map[string]any{"task": "kill_order", "targets": []any{"skull"}})
					phase = "superseded"
				default:
					toCancel := "west-one"
					if change == "unknown" {
						d := objectiveTick(t, p, obs, "waiting_for_action_receipt")
						target := d.Output["leadObjective"].(map[string]any)["selectedGuid"].(string)
						settleObjectiveAction(t, p, d, target, behavior.ActionUnknown)
						if _, err := p.host.Reload(context.Background(), readEncounterBundle(t)+"\n-- retain unknown", p.host.Status().Revision); err != nil {
							t.Fatal(err)
						}
						objectiveTick(t, p, obs, "waiting_for_action_receipt")
						toCancel = "west-two"
						commandLeadObjective(t, p, toCancel)
						commandLeadObjective(t, p, "west-one")
						d = objectiveTick(t, p, obs, "waiting_for_action_receipt")
						if d.Output["leadObjective"].(map[string]any)["id"] != toCancel || d.Output["action"] != nil {
							t.Fatal("replacement or replay lost original UNKNOWN", d.Output)
						}
					}
					waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": toCancel})
					phase = "canceled"
				}
			}
			d := objectiveTick(t, p, obs, phase)
			if d.Output["action"] != nil || change == "unknown" && p.host.Status().Pending != 1 {
				t.Fatal(d.Output, p.host.Status())
			}
		})
	}
}
