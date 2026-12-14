package world

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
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
	if _, err := p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)+"\n-- keep chosen guardian"), p.host.Status().Revision); err != nil {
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
	for _, mode := range []string{"written", "checked_without_write", "transport_unknown", "ready_no_write"} {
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
			phase := map[string]string{"written": "transport_written", "checked_without_write": "dispatch_unconfirmed_no_retry", "transport_unknown": "transport_unconfirmed_no_retry", "ready_no_write": "approach_ready_no_write"}[mode]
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
						if _, err := p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)+"\n-- retain unknown"), p.host.Status().Revision); err != nil {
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

func TestOrdinaryMeleePullRequiresCurrentRangeAndLOS(t *testing.T) {
	p, obs := leadObjectiveFixture(t, fallbackSelf)
	target := fallbackGUID(fallbackNPC)
	self, npc := obs.Players["4"], obs.Targets[target]
	self.X, self.Y, self.Z, self.Orientation = 31.5609, 159.45, -3.4777, 0.01
	npc.X, npc.Y, npc.Z, npc.Entry, npc.MeleeReady = -25.9732, 198.634, -3.4136, 14303, true
	obs.MeleeKnown, obs.Spells = true, nil
	p.decide(observeSparseEncounter(t, p, obs))
	waitTaskCommand(t, p, map[string]any{"task": "lead_objective", "id": "west-ghost", "sessionId": fallbackSession, "selfGuid": "4", "groupGuid": "7", "visitId": "1", "mapId": 0, "anchor": map[string]any{"x": 10, "y": 185, "z": -3.4756}, "radiusYards": 55, "entries": []any{14303}, "minHealthPercent": 80, "minManaPercent": 65})
	objectiveTick(t, p, obs, "guardian_selected")
	check := func(want string) behavior.Decision {
		t.Helper()
		d := objectiveTick(t, p, obs, "waiting_for_action_receipt")
		a, _ := d.Output["action"].(map[string]any)
		if a["capability"] != want || a["targetGuid"] != target || d.Output["actionRequestId"] == nil {
			t.Fatalf("wanted %s for selected target; got %+v", want, a)
		}
		return d
	}
	d := check("approach_target")
	a := d.Output["action"].(map[string]any)
	if a["rangeYards"] != 3.5 || a["requireLos"] != true {
		t.Fatalf("unbound approach %+v", a)
	}
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionSettledUnverified, Payload: map[string]any{"capability": "approach_target", "policy_request_id": d.Output["actionRequestId"], "target_guid": target, "transport_written": true, "phase": "transport_written"}}}); err != nil {
		t.Fatal(err)
	}
	// A formerly ready same-GUID report cannot replace the present distance.
	obs.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: fallbackNPC, VisitId: 1, RangeYards: 3.5, RequireLos: true, Ready: true, Phase: "in_position"}
	check("approach_target")
}

func TestLeaderKeepsConfirmedMeleePullUntilObservedEngagement(t *testing.T) {
	for _, mode := range []string{"active", "active_unresolved", "stopped", "stopped_in_reach", "stopped_then_moved", "ambiguous_idle"} {
		t.Run(mode, func(t *testing.T) {
			p, obs := leadObjectiveFixture(t, fallbackSelf)
			target := fallbackGUID(fallbackNPC)
			npc := obs.Targets[target]
			npc.MeleeReady, npc.PositionRevision = true, 4
			obs.MeleeKnown, obs.Spells = true, nil
			ready := &actionsv1.TargetMovementState{TargetGuid: fallbackNPC, VisitId: 1, RangeYards: 3.5, RequireLos: true, Ready: true, Phase: "in_position"}
			obs.TargetMovement = ready
			objectiveTick(t, p, obs, "guardian_selected")
			d := objectiveTick(t, p, obs, "waiting_for_action_receipt")
			get := func(d behavior.Decision) map[string]any { a, _ := d.Output["action"].(map[string]any); return a }
			if a := get(d); a["capability"] != "melee_start" || a["targetGuid"] != target {
				t.Fatal("missing checked initial start", a)
			}
			receipt := func(d behavior.Decision, outcome behavior.ActionOutcome, phase string) string {
				t.Helper()
				id, err := p.host.ReserveAction(d)
				if err != nil {
					t.Fatal(err)
				}
				cap := get(d)["capability"]
				info := map[string]any{"capability": cap, "self_guid": "4", "visit_id": "1", "target_guid": target, "enabled": cap == "melee_start", "effect_observed": outcome == behavior.ActionConfirmed, "transport_written": phase != "dispatch_unconfirmed_no_retry", "phase": phase, "policy_request_id": d.Output["actionRequestId"]}
				if _, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: outcome, Payload: info}}); err != nil {
					t.Fatal(err)
				}
				return fallbackGUID(id)
			}
			original := receipt(d, behavior.ActionConfirmed, "confirmed_attack_start")
			// It was possible for the old policy to receive exactly this START while
			// still far away. A moving target can create the same state today.
			npc.X = 10
			obs.TargetMovement = nil
			if mode == "stopped_in_reach" || mode == "stopped_then_moved" {
				npc.X, obs.TargetMovement = 1, ready
			}
			if mode == "active" || mode == "active_unresolved" {
				obs.ActiveMeleeTargetGuid = fallbackNPC
				npc.MeleeReady = false
			}
			if mode == "ambiguous_idle" {
				npc.MeleeReady = false
			}
			if _, err := p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)+"\n-- retain issued start"), p.host.Status().Revision); err != nil {
				t.Fatal(err)
			}
			if mode == "ambiguous_idle" {
				for i := 0; i < 2; i++ {
					q := p.decide(observeSparseEncounter(t, p, obs))
					if get(q) != nil {
						t.Fatal("acted without an acknowledged swing or a positively idle actuator", get(q))
					}
				}
				return
			}
			q := objectiveTick(t, p, obs, "waiting_for_action_receipt")
			if a := get(q); a["capability"] != "approach_target" || a["targetGuid"] != target || a["requireLos"] != true || q.Output["actionRequestId"] == nil {
				t.Fatal("did not approach the already authorized target", a)
			}
			if mode == "active_unresolved" {
				receipt(q, behavior.ActionSettledUnverified, "transport_unconfirmed_no_retry")
				for i := 0; i < 2; i++ {
					q = objectiveTick(t, p, obs, "waiting_for_action_receipt")
					if get(q) != nil {
						t.Fatal("uncertain approach emitted a new input", get(q))
					}
				}
				return
			}
			if mode == "stopped_in_reach" || mode == "stopped_then_moved" {
				receipt(q, behavior.ActionSettledUnverified, "dispatch_unconfirmed_no_retry")
				if mode == "stopped_then_moved" {
					npc.X = 10
					q = objectiveTick(t, p, obs, "waiting_for_checked_target_position")
					if get(q) != nil {
						t.Fatal("changed coordinates without a fresh revision authorized a repeat", get(q))
					}
					npc.PositionRevision++
					q = objectiveTick(t, p, obs, "waiting_for_action_receipt")
					if get(q)["capability"] != "approach_target" {
						t.Fatal("did not track positively displaced guardian", get(q))
					}
					receipt(q, behavior.ActionSettledUnverified, "transport_written")
				}
			} else {
				receipt(q, behavior.ActionSettledUnverified, "transport_written")
			}
			npc.X = 1
			obs.TargetMovement = ready
			if mode == "active" {
				q = objectiveTick(t, p, obs, "waiting_for_engagement")
				if get(q) != nil {
					t.Fatal("resent active swing or voluntarily stopped", get(q))
				}
			} else {
				q = objectiveTick(t, p, obs, "waiting_for_action_receipt")
				if a := get(q); a["capability"] != "melee_start" || q.Output["actionRequestId"] == d.Output["actionRequestId"] {
					t.Fatal("missing distinct new start after readiness", a)
				}
				receipt(q, behavior.ActionConfirmed, "confirmed_attack_start")
				obs.ActiveMeleeTargetGuid = fallbackNPC
				npc.MeleeReady = false
			}
			npc.Engaged = true
			obs.Engagement[target] = &actionsv1.EncounterEngagement{VictimGuid: fallbackSelf}
			q = objectiveTick(t, p, obs, "defending_current_encounter")
			if q.Output["actionRequestId"] != nil {
				t.Fatal("objective overrode actual combat")
			}
			state, err := p.host.State(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			obj := state.Checkpoint["data"].(map[string]any)["commands"].(map[string]any)["data"].(map[string]any)["leadObjective"].(map[string]any)
			if obj["firstMeleeStart"].(map[string]any)["action_id"] != original {
				t.Fatal("lost original confirmed START")
			}
		})
	}
}

func TestLeaderObjectiveOldIdleApproachDoesNotBlockCurrentStoppedBody(t *testing.T) {
	for _, mode := range []string{"old idle", "old stopped", "old completed", "old incomplete", "old completed unknown visit", "old approaching", "current approaching", "moving", "unknown movement", "uncertain transport", "completed but moving", "completed but unknown", "completed but owned", "completed but active"} {
		t.Run(mode, func(t *testing.T) {
			p, obs := leadObjectiveFixture(t, fallbackSelf)
			obs.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: 999, VisitId: 2, Phase: "awaiting_movement_decision"}
			want := "guardian_selected"
			switch mode {
			case "old stopped":
				obs.TargetMovement.Phase = "stopped"
			case "old completed", "old incomplete", "old completed unknown visit", "completed but moving", "completed but unknown", "completed but owned", "completed but active":
				obs.TargetMovement.Phase = "in_position"
				obs.TargetMovement.Ready = true
				switch mode {
				case "old incomplete":
					obs.TargetMovement.Ready = false
					want = "waiting_for_stopped_body"
				case "old completed unknown visit":
					obs.TargetMovement.VisitId = 0
					want = "waiting_for_stopped_body"
				case "completed but moving":
					obs.Players["4"].Moving = true
					want = "waiting_for_stopped_body"
				case "completed but unknown":
					obs.Players["4"].MovementKnown = false
					want = "waiting_for_stopped_body"
				case "completed but owned":
					obs.Navigation = &actionsv1.NavigationObservation{MovementOwner: &actionsv1.MovementOwnerState{Active: true, Owner: "other"}}
					want = "waiting_for_body"
				case "completed but active":
					obs.ActiveMeleeTargetGuid = 999
					want = "waiting_for_body"
				}
			case "old approaching":
				obs.TargetMovement.Phase = "approaching"
				want = "waiting_for_stopped_body"
			case "current approaching":
				obs.TargetMovement.VisitId = 1
				obs.TargetMovement.Phase = "approaching"
				want = "waiting_for_stopped_body"
			case "moving":
				obs.Players["4"].Moving = true
				want = "waiting_for_stopped_body"
			case "unknown movement":
				obs.Players["4"].MovementKnown = false
				want = "waiting_for_stopped_body"
			case "uncertain transport":
				obs.Navigation = &actionsv1.NavigationObservation{MotionUnconfirmed: true}
				want = "waiting_for_body"
			}
			d := objectiveTick(t, p, obs, want)
			if mode == "completed but active" {
				a, _ := d.Output["action"].(map[string]any)
				if a["capability"] != "melee_stop" || a["targetGuid"] != "999" || d.Output["actionRequestId"] != nil {
					t.Fatal("current active swing lost its ordinary cleanup", d.Output)
				}
			} else if d.Output["action"] != nil {
				t.Fatal("issued before selecting guardian", d.Output)
			}
			if want == "guardian_selected" {
				if _, err := p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)+"\n-- old idle approach"), p.host.Status().Revision); err != nil {
					t.Fatal(err)
				}
				d = objectiveTick(t, p, obs, "waiting_for_action_receipt")
				id, err := p.host.ReserveAction(d)
				if err != nil {
					t.Fatal(err)
				}
				pending := p.host.Status().Pending
				if pending != 1 || id == 0 {
					t.Fatal("missing actual reservation", pending)
				}
				if _, err := p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)+"\n-- retained reservation"), p.host.Status().Revision); err != nil {
					t.Fatal(err)
				}
				if d = objectiveTick(t, p, obs, "waiting_for_action_receipt"); d.Output["action"] != nil {
					t.Fatal("old idle row overrode pending request", d.Output)
				}
			}
		})
	}
}

func rangedObjectiveTick(t *testing.T, p *fallbackPolicyTest, obs *actionsv1.EncounterObservationResponse, phase string) behavior.Decision {
	t.Helper()
	d := p.decide(observeRanged(t, p, obs, true))
	v, _ := d.Output["leadObjective"].(map[string]any)
	if v["phase"] != phase {
		t.Fatalf("want %s, got %v action=%v queue=%v", phase, v, d.Output["action"], d.Output["queue"])
	}
	return d
}
func rangedLeadFixture(t *testing.T) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	p, obs := leadObjectiveFixture(t, fallbackSelf)
	obs.MeleeKnown = true
	obs.Players["4"].PositionRevision = 1
	obs.Spells = map[string]*actionsv1.EncounterSpell{"3018": {Known: true, Ready: true, Available: true, MetadataKnown: true, Capability: "generic", MinRange: 5, MaxRange: 35}}
	for i := uint64(0); i < 8; i++ {
		addFallbackTarget(obs, fallbackNPC+i, 0, 1000)
		n := obs.Targets[fallbackGUID(fallbackNPC+i)]
		n.Entry = 800
		n.PositionRevision = 1
		n.X = 152 // Outside the authored area, rather than merely outside bow range.
	}
	obs.Targets[fallbackGUID(fallbackNPC+1)].X = 29
	p.decide(observeRanged(t, p, obs, true))
	waitTaskCommand(t, p, map[string]any{"task": "lead_objective", "id": "ranged-pylon", "sessionId": fallbackSession, "selfGuid": "4", "groupGuid": "7", "visitId": "1", "mapId": 0, "anchor": map[string]any{"x": 0, "y": 0, "z": 0}, "radiusYards": 100, "entries": []any{800}, "minHealthPercent": 80, "minManaPercent": 65, "pullSpellId": 3018, "pullMinRangeYards": 8})
	return p, obs
}
func settleRangedAim(t *testing.T, p *fallbackPolicyTest, d behavior.Decision, target string, unknown bool) {
	t.Helper()
	reserveRangedAim(t, p, d, target, unknown)()
}
func reserveRangedAim(t *testing.T, p *fallbackPolicyTest, d behavior.Decision, target string, unknown bool) func() {
	t.Helper()
	a, _ := d.Output["action"].(map[string]any)
	if a["capability"] != "approach_target" || a["targetGuid"] != target || a["rangeYards"] != float64(35) || a["minRangeYards"] != float64(8) || a["requireLos"] != true {
		t.Fatal("not exact bounded ranged aim", a)
	}
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	outcome, phase := behavior.ActionSettledUnverified, "dispatch_unconfirmed_no_retry"
	payload := map[string]any{"capability": "approach_target", "policy_request_id": d.Output["actionRequestId"], "target_guid": target, "transport_written": false, "phase": phase}
	if unknown {
		outcome = behavior.ActionUnknown
		payload["phase"] = "transport_unconfirmed_no_retry"
	}
	return func() {
		t.Helper()
		if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: outcome, Payload: payload}}); err != nil {
			t.Fatal(err)
		}
	}
}
func rangedReady(obs *actionsv1.EncounterObservationResponse, target uint64) {
	obs.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: target, VisitId: 1, RangeYards: 35, MinRangeYards: 8, RequireLos: true, Ready: true, Phase: "in_position"}
}
func TestLeaderObjectiveRangedFirstUsesCheckedQueueAndObservedDeaths(t *testing.T) {
	p, obs := rangedLeadFixture(t)
	first := fallbackGUID(fallbackNPC + 1)
	d := rangedObjectiveTick(t, p, obs, "guardian_selected")
	if d.Output["leadObjective"].(map[string]any)["selectedGuid"] != first {
		t.Fatal("selected a queue remnant outside the authored area", d.Output)
	}
	d = rangedObjectiveTick(t, p, obs, "waiting_for_action_receipt")
	settleRangedAim(t, p, d, first, false)
	rangedReady(obs, fallbackNPC+1)
	d = rangedObjectiveTick(t, p, obs, "waiting_for_action_receipt")
	a := d.Output["action"].(map[string]any)
	if a["capability"] != "cast_spell" || a["spellId"] != float64(3018) || a["targets"].(map[string]any)["objectGuid"] != first {
		t.Fatal(a)
	}
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionConfirmed, Payload: map[string]any{"capability": "cast_spell", "policy_request_id": d.Output["actionRequestId"], "target_guid": first, "spell_id": 3018, "transport_written": true, "server_cast_go": true}}})
	if err != nil {
		t.Fatal(err)
	}
	if d = rangedObjectiveTick(t, p, obs, "waiting_for_engagement"); d.Output["action"] != nil {
		t.Fatal("GO repeated pull or retired target", d.Output)
	}
	if _, err = p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)+"\n-- ranged goal reload"), p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	rangedObjectiveTick(t, p, obs, "waiting_for_engagement")
	obs.Targets[first].Alive = proto.Bool(false)
	obs.Targets[fallbackGUID(fallbackNPC+2)].X = 29.1
	obs.Players["3"].Power = 20
	if d = rangedObjectiveTick(t, p, obs, "waiting_for_party_readiness"); d.Output["action"] != nil {
		t.Fatal(d.Output)
	}
	obs.Players["3"].Power = 100
	obs.TargetMovement = nil
	d = rangedObjectiveTick(t, p, obs, "guardian_selected")
	second := fallbackGUID(fallbackNPC + 2)
	if d.Output["leadObjective"].(map[string]any)["selectedGuid"] != second {
		t.Fatal(d.Output)
	}
	d = rangedObjectiveTick(t, p, obs, "waiting_for_action_receipt")
	settleRangedAim(t, p, d, second, false)
	rangedReady(obs, fallbackNPC+2)
	d = rangedObjectiveTick(t, p, obs, "waiting_for_action_receipt")
	if d.Output["action"].(map[string]any)["targets"].(map[string]any)["objectGuid"] != second {
		t.Fatal("second guardian did not get its own aim", d.Output)
	}
}
func TestLeaderObjectiveRangedFirstRechecksAndPreservesUnknown(t *testing.T) {
	for _, kind := range []string{"target moved", "self moved", "unknown"} {
		t.Run(kind, func(t *testing.T) {
			p, obs := rangedLeadFixture(t)
			first := fallbackGUID(fallbackNPC + 1)
			rangedObjectiveTick(t, p, obs, "guardian_selected")
			d := rangedObjectiveTick(t, p, obs, "waiting_for_action_receipt")
			settleRangedAim(t, p, d, first, kind == "unknown")
			rangedReady(obs, fallbackNPC+1)
			if kind == "target moved" {
				obs.Targets[first].X = 30
				obs.Targets[first].PositionRevision = 2
			}
			if kind == "self moved" {
				obs.Players["4"].X = 1
				obs.Players["4"].PositionRevision = 2
			}
			if _, err := p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)), p.host.Status().Revision); err != nil {
				t.Fatal(err)
			}
			if kind == "unknown" {
				for range 2 {
					d = rangedObjectiveTick(t, p, obs, "waiting_for_action_receipt")
					if d.Output["action"] != nil {
						t.Fatal("unknown aim replayed", d.Output)
					}
				}
				return
			}
			d = rangedObjectiveTick(t, p, obs, "waiting_for_action_receipt")
			if d.Output["action"].(map[string]any)["capability"] != "approach_target" {
				t.Fatal("stale endpoints authorized cast", d.Output)
			}
		})
	}
}

func TestLeaderObjectiveRangedRefusedLane(t *testing.T) {
	for _, mode := range []string{"unchanged", "view before receipt", "same XYZ new revision", "body moved", "patrol moved", "new range", "ready", "other refusal", "other shape", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			p, obs := rangedLeadFixture(t)
			target := fallbackGUID(fallbackNPC + 1)
			rangedObjectiveTick(t, p, obs, "guardian_selected")
			original := rangedObjectiveTick(t, p, obs, "waiting_for_action_receipt")
			settle := reserveRangedAim(t, p, original, target, mode == "unknown")
			obs.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: fallbackNPC + 1, VisitId: 1,
				Phase: "range_band_route_unavailable", RequireLos: true, RangeYards: 35, MinRangeYards: 8}
			switch mode {
			case "other refusal":
				obs.TargetMovement.Phase = "target_position_unavailable"
			case "other shape":
				obs.TargetMovement.RequireLos = false
			case "view before receipt":
				rangedObjectiveTick(t, p, obs, "waiting_for_action_receipt")
			}
			settle()
			if mode == "view before receipt" {
				obs.TargetMovement.Phase = "awaiting_movement_decision"
			}
			if d := p.decide(observeRanged(t, p, obs, true)); d.Output["action"] != nil {
				t.Fatal("action while observing original refusal", d.Output)
			}
			if _, err := p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)), p.host.Status().Revision); err != nil {
				t.Fatal(err)
			}
			// The native finite intent expires even while both units stand still.
			// Its visual phase changes without a different route or another write.
			obs.TargetMovement.Phase = "awaiting_movement_decision"
			want, maxRange := "", float64(35)
			switch mode {
			case "body moved":
				obs.Players["4"].X++
				obs.Players["4"].PositionRevision++
				want = "approach_target"
			case "patrol moved", "unknown":
				obs.Targets[target].Y++
				obs.Targets[target].PositionRevision++
				if mode == "patrol moved" {
					want = "approach_target"
				}
			case "same XYZ new revision":
				obs.Targets[target].PositionRevision++
			case "new range":
				maxRange = 32
				obs.Spells["3018"].MaxRange = 32
				want = "approach_target"
			case "ready":
				rangedReady(obs, fallbackNPC+1)
				want = "cast_spell"
			case "other refusal", "other shape":
				want = "approach_target"
			}
			d := p.decide(observeRanged(t, p, obs, true))
			action, _ := d.Output["action"].(map[string]any)
			request := d.Output["actionRequestId"]
			if want == "" {
				phase := "waiting_for_ranged_lane_change"
				if mode == "unknown" {
					phase = "waiting_for_action_receipt"
				}
				if action != nil || request != nil || d.Output["leadObjective"].(map[string]any)["phase"] != phase {
					t.Fatal("reissued or misclassified the original check", d.Output)
				}
				return
			}
			if request == nil || request == original.Output["actionRequestId"] || action["capability"] != want {
				t.Fatal("missing distinct authorized action", d.Output)
			}
			if want == "approach_target" && (action["targetGuid"] != target || action["rangeYards"] != maxRange || action["minRangeYards"] != float64(8) || action["requireLos"] != true) {
				t.Fatal("changed position check lost its target or geometry", action)
			}
			if want == "cast_spell" && (action["spellId"] != float64(3018) || action["targets"].(map[string]any)["objectGuid"] != target) {
				t.Fatal("fresh ready view authorized the wrong shot", action)
			}
		})
	}
}

func TestLeaderObjectiveRangedFirstWaitsForFreshSafeLane(t *testing.T) {
	for _, kind := range []string{"party readiness", "lost lane", "inside minimum", "unlearned", "wrong spell receipt", "uncertain aim"} {
		t.Run(kind, func(t *testing.T) {
			p, obs := rangedLeadFixture(t)
			target := fallbackGUID(fallbackNPC + 1)
			rangedObjectiveTick(t, p, obs, "guardian_selected")
			switch kind {
			case "party readiness":
				obs.Players["3"].Power = 20
			case "lost lane":
				obs.Targets[target].X = 152 // Leaving the objective is not an authorized approach.
			case "inside minimum":
				obs.Targets[target].X = 4
			case "unlearned":
				obs.Spells["3018"].Known = false
			}
			if kind == "party readiness" || kind == "lost lane" || kind == "inside minimum" || kind == "unlearned" {
				d := p.decide(observeRanged(t, p, obs, true))
				if d.Output["action"] != nil || d.Output["actionRequestId"] != nil {
					t.Fatal("unsafe lane fell back to ordinary melee", d.Output)
				}
				return
			}
			d := rangedObjectiveTick(t, p, obs, "waiting_for_action_receipt")
			if kind == "uncertain aim" {
				id, e := p.host.ReserveAction(d)
				if e != nil {
					t.Fatal(e)
				}
				_, e = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionSettledUnverified, Payload: map[string]any{"capability": "approach_target", "policy_request_id": d.Output["actionRequestId"], "target_guid": target, "phase": "dispatch_unconfirmed_no_retry", "transport_written": false, "grpc_status": "DeadlineExceeded"}}})
				if e != nil {
					t.Fatal(e)
				}
			} else {
				settleRangedAim(t, p, d, target, false)
				rangedReady(obs, fallbackNPC+1)
				d = rangedObjectiveTick(t, p, obs, "waiting_for_action_receipt")
				id, e := p.host.ReserveAction(d)
				if e != nil {
					t.Fatal(e)
				}
				_, e = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionConfirmed, Payload: map[string]any{"capability": "cast_spell", "policy_request_id": d.Output["actionRequestId"], "target_guid": target, "spell_id": 133, "transport_written": true}}})
				if e != nil {
					t.Fatal(e)
				}
			}
			rangedReady(obs, fallbackNPC+1)
			if _, e := p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)), p.host.Status().Revision); e != nil {
				t.Fatal(e)
			}
			for range 2 {
				d = rangedObjectiveTick(t, p, obs, "waiting_for_action_receipt")
				if d.Output["action"] != nil {
					t.Fatal("held original receipt released or replayed", d.Output)
				}
			}
		})
	}
}

func TestLeaderObjectiveRangedFirstReconsidersOnlyUnattemptedPatrol(t *testing.T) {
	for _, attempted := range []bool{false, true} {
		t.Run(map[bool]string{false: "unattempted", true: "returned aim"}[attempted], func(t *testing.T) {
			p, obs := rangedLeadFixture(t)
			first, next := fallbackGUID(fallbackNPC+1), fallbackGUID(fallbackNPC+2)
			rangedObjectiveTick(t, p, obs, "guardian_selected")
			if attempted {
				settleRangedAim(t, p, rangedObjectiveTick(t, p, obs, "waiting_for_action_receipt"), first, false)
				rangedReady(obs, fallbackNPC+1)
			}
			obs.Targets[first].X = 152 // Only an unentered choice leaving the area may yield.
			obs.Targets[first].PositionRevision = 2
			obs.Targets[next].X = 29
			obs.Targets[next].PositionRevision = 2
			if _, e := p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)), p.host.Status().Revision); e != nil {
				t.Fatal(e)
			}
			if attempted {
				// Leaving the authored area suppresses a new pull directive. It
				// must not release the returned aim or select another guardian.
				d := p.decide(observeRanged(t, p, obs, true))
				if d.Output["action"] != nil || d.Output["leadObjective"].(map[string]any)["selectedGuid"] != first {
					t.Fatal("retargeted a returned aim or pursued it outside the authored area", d.Output)
				}
				return
			}
			d := p.decide(observeRanged(t, p, obs, true))
			if d.Output["action"] != nil {
				t.Fatal("obsolete selection acted during reconsideration", d.Output)
			}
			if d.Output["leadObjective"].(map[string]any)["phase"] == "waiting_for_current_work" {
				d = rangedObjectiveTick(t, p, obs, "guardian_selected")
			}
			o := d.Output["leadObjective"].(map[string]any)
			if o["selectedGuid"] != next || o["defeated"].(map[string]any)[first] != nil || d.Output["action"] != nil {
				t.Fatal("patrol was retired or issued without fresh observation", d.Output)
			}
			d = rangedObjectiveTick(t, p, obs, "waiting_for_action_receipt")
			if d.Output["action"].(map[string]any)["targetGuid"] != next {
				t.Fatal(d.Output)
			}
		})
	}
}

func TestLeaderObjectiveRangedFirstHonorsNewlyApplicableMarkedControl(t *testing.T) {
	_, obs := rangedLeadFixture(t)
	p := newFallbackPolicyTest(t, "local encounter_intent={plan={id='cc',groupGuid='7',leaderGuid='4',killOrder={'skull','moon'},controls={{mark='moon',technique='polymorph',casterGuid='4',spellId=118}}}}\n")
	p.decide(observeRanged(t, p, obs, true))
	waitTaskCommand(t, p, map[string]any{"task": "lead_objective", "id": "marked-ranged", "sessionId": fallbackSession, "selfGuid": "4", "groupGuid": "7", "visitId": "1", "mapId": 0, "anchor": map[string]any{"x": 0, "y": 0, "z": 0}, "radiusYards": 100, "entries": []any{800}, "minHealthPercent": 80, "minManaPercent": 65, "pullSpellId": 3018, "pullMinRangeYards": 8})
	rangedObjectiveTick(t, p, obs, "guardian_selected")
	focus, cc := fallbackNPC+1, fallbackNPC+2
	obs.Targets[fallbackGUID(cc)].X = 25
	obs.Party.RaidTargets = &partyv1.RaidTargetState{GroupGuid: fallbackGroup, Complete: true, Revision: 10, Marks: []*partyv1.RaidTarget{{Icon: 8, TargetGuid: focus}, {Icon: 5, TargetGuid: cc}}}
	obs.ControlCapabilities = []*actionsv1.EncounterControlCapability{{Guid: fallbackSelf, Technique: "polymorph", Ready: true}}
	obs.Spells["118"] = &actionsv1.EncounterSpell{Known: true, Ready: true, Available: true, MetadataKnown: true, Capability: "polymorph", MaxRange: 30}
	d := p.decide(observeRanged(t, p, obs, true))
	a, _ := d.Output["action"].(map[string]any)
	if a["targetGuid"] != fallbackGUID(cc) || (a["capability"] != "approach_target" && a["capability"] != "polymorph") || d.Output["actionRequestId"] != nil {
		t.Fatalf("expected now-ready built-in marked control on Moon before beginning the optional shot on Skull; phase=%v selected=%v protected=%v action=%v request=%v", d.Output["phase"], d.Output["leadObjective"], d.Output["protected"], a, d.Output["actionRequestId"])
	}
}

func TestLeaderObjectiveRangedFirstNewMoonAfterReturnedAim(t *testing.T) {
	for _, caster := range []uint64{4, 3} {
		t.Run(fallbackGUID(caster), func(t *testing.T) {
			_, obs := rangedLeadFixture(t)
			script := fmt.Sprintf("local encounter_intent={plan={id='cc',groupGuid='7',leaderGuid='4',killOrder={'skull','moon'},controls={{mark='moon',technique='polymorph',casterGuid='%d',spellId=118}}}}\n", caster)
			p := newFallbackPolicyTest(t, script)
			p.decide(observeRanged(t, p, obs, true))
			waitTaskCommand(t, p, map[string]any{"task": "lead_objective", "id": "marked-ranged", "sessionId": fallbackSession, "selfGuid": "4", "groupGuid": "7", "visitId": "1", "mapId": 0, "anchor": map[string]any{"x": 0, "y": 0, "z": 0}, "radiusYards": 100, "entries": []any{800}, "minHealthPercent": 80, "minManaPercent": 65, "pullSpellId": 3018, "pullMinRangeYards": 8})
			target, skull := fallbackNPC+1, fallbackNPC+2
			rangedObjectiveTick(t, p, obs, "guardian_selected")
			d := rangedObjectiveTick(t, p, obs, "waiting_for_action_receipt")
			settleRangedAim(t, p, d, fallbackGUID(target), false)
			rangedReady(obs, target)
			obs.Targets[fallbackGUID(skull)].X = 26
			obs.Party.RaidTargets = &partyv1.RaidTargetState{GroupGuid: fallbackGroup, Complete: true, Revision: 10, Marks: []*partyv1.RaidTarget{{Icon: 8, TargetGuid: skull}, {Icon: 5, TargetGuid: target}}}
			obs.ControlCapabilities = []*actionsv1.EncounterControlCapability{{Guid: caster, Technique: "polymorph", Ready: true}}
			obs.Spells["118"] = &actionsv1.EncounterSpell{Known: true, Ready: true, Available: true, MetadataKnown: true, Capability: "polymorph", MaxRange: 30}
			d = p.decide(observeRanged(t, p, obs, true))
			a, _ := d.Output["action"].(map[string]any)
			request, _ := d.Output["actionRequestId"].(string)
			tgt, _ := a["targets"].(map[string]any)
			if a["capability"] == "cast_spell" && a["spellId"] == float64(3018) && tgt["objectGuid"] == fallbackGUID(target) {
				t.Fatalf("cast authorized on freshly marked and currently protected Moon: own=%v caster=%d target=%v protected=%v request=%v", fallbackSelf, caster, target, d.Output["protected"], request)
			}
			if caster == fallbackSelf {
				if a["targetGuid"] != fallbackGUID(target) || (a["capability"] != "approach_target" && a["capability"] != "polymorph") || a["capability"] == "approach_target" && a["rangeYards"] != float64(30) || strings.HasPrefix(request, "lead:") {
					t.Fatalf("actual local control lost or its positioning attributed to unrelated ranged objective: action=%v request=%v", a, request)
				}
			}
		})
	}
}

func TestLeaderObjectiveOldCompletedApproachRequiresNewRangedAim(t *testing.T) {
	p, obs := rangedLeadFixture(t)
	obs.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: 999, VisitId: 2, RangeYards: 3.5, RequireLos: true, Phase: "in_position", Ready: true}
	rangedObjectiveTick(t, p, obs, "guardian_selected")
	if _, e := p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)), p.host.Status().Revision); e != nil {
		t.Fatal(e)
	}
	d := rangedObjectiveTick(t, p, obs, "waiting_for_action_receipt")
	a := d.Output["action"].(map[string]any)
	if a["capability"] != "approach_target" || a["targetGuid"] != fallbackGUID(fallbackNPC+1) || a["visitId"] != "1" || a["rangeYards"] != float64(35) || a["requireLos"] != true {
		t.Fatal("old ready row was used as current aim", d.Output)
	}
	settleRangedAim(t, p, d, fallbackGUID(fallbackNPC+1), true)
	rangedReady(obs, fallbackNPC+1)
	if _, e := p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)), p.host.Status().Revision); e != nil {
		t.Fatal(e)
	}
	d = rangedObjectiveTick(t, p, obs, "waiting_for_action_receipt")
	if d.Output["action"] != nil || p.host.Status().Pending != 1 {
		t.Fatal("completed old approach overrode new UNKNOWN", d.Output)
	}
}

// Quest creatures such as Northshire's wolves and kobolds are not hostile to
// the party by faction. The lead's authored entries are the explicit request
// that lets those observed in its area into the queue; other neutral
// creatures stay out.
func TestLeaderObjectiveSelectsNeutralAuthorizedEntriesOnly(t *testing.T) {
	p, obs := leadObjectiveFixture(t, fallbackSelf)
	// NPC+2 has another entry inside the area; NPC+3 has the entry but is outside it.
	first, other, outside := fallbackGUID(fallbackNPC), fallbackGUID(fallbackNPC+2), fallbackGUID(fallbackNPC+3)
	for _, npc := range obs.Targets {
		npc.FactionTemplateHostileToSelf = proto.Bool(false)
	}
	d := objectiveTick(t, p, obs, "guardian_selected")
	if d.Output["leadObjective"].(map[string]any)["selectedGuid"] != first {
		t.Fatal(d.Output)
	}
	for _, row := range d.Output["queue"].([]any) {
		if id := row.(map[string]any)["targetGuid"]; id == other || id == outside {
			t.Fatal("neutral creature with another entry or outside the area entered the queue", d.Output["queue"])
		}
	}
	settleObjectiveAction(t, p, objectiveTick(t, p, obs, "waiting_for_action_receipt"), first, behavior.ActionConfirmed)
}

// Live: an approach press came back UNKNOWN (dispatch_unconfirmed_no_retry)
// and the lead waited on it for good. The UNKNOWN stays in custody (host
// ledger and Lua history) and is never replayed, but once the body is seen
// stopped over several fresh observations the objective presses anew.
func TestLeaderObjectiveUnknownApproachSettlesOnStoppedBodyAndPressesAnew(t *testing.T) {
	// "stopped": the press may never have run. "in_position": it ran and
	// arrived at its target in this visit. Both settle; neither is replayed.
	for _, mode := range []string{"stopped", "in_position"} {
		t.Run(mode, func(t *testing.T) { unknownApproachSettles(t, mode) })
	}
}

func unknownApproachSettles(t *testing.T, mode string) {
	p, obs := leadObjectiveFixture(t, fallbackSelf)
	first := fallbackGUID(fallbackNPC)
	obs.MeleeKnown, obs.Spells = true, nil
	objectiveTick(t, p, obs, "guardian_selected")
	d := objectiveTick(t, p, obs, "waiting_for_action_receipt")
	if a := d.Output["action"].(map[string]any); a["capability"] != "approach_target" || a["targetGuid"] != first {
		t.Fatal(a)
	}
	oldRequest := d.Output["actionRequestId"]
	oldID, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
		SessionID: fallbackSession, ActionID: oldID, Outcome: behavior.ActionUnknown, Payload: map[string]any{
			"policy_request_id": oldRequest, "target_guid": first, "capability": "approach_target",
			"phase": "dispatch_unconfirmed_no_retry", "transport_written": false,
		},
	}}); err != nil {
		t.Fatal(err)
	}
	obs.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: fallbackNPC, VisitId: 1, RangeYards: 3.5, RequireLos: true, Phase: "approaching"}
	obs.Players["4"].Moving = true
	for i := 0; i < 4; i++ { // A body still moving proves nothing: keep waiting, press nothing.
		if d := objectiveTick(t, p, obs, "waiting_for_action_receipt"); d.Output["action"] != nil {
			t.Fatal("pressed while the unknown approach may still be moving", d.Output)
		}
	}
	obs.Players["4"].Moving, obs.TargetMovement.Phase = false, mode
	if mode == "in_position" {
		obs.TargetMovement.TargetGuid, obs.TargetMovement.Ready = obs.Targets[first].Guid, true
		obs.Targets[first].MeleeReady = true
	}
	var fresh map[string]any
	for i := 0; i < 6 && fresh == nil; i++ {
		d = p.decide(observeSparseEncounter(t, p, obs))
		if a, _ := d.Output["action"].(map[string]any); a != nil && i < 2 {
			t.Fatal("settled before several stopped observations", d.Output)
		} else if a != nil {
			fresh = a
		}
	}
	if fresh == nil || (fresh["capability"] != "approach_target" && fresh["capability"] != "melee_start") ||
		fresh["targetGuid"] != first || d.Output["actionRequestId"] == nil || d.Output["actionRequestId"] == oldRequest {
		t.Fatal("expected a new press with a new request id", fresh, d.Output["actionRequestId"], oldRequest, d.Output["leadObjective"])
	}
	pending := p.host.Outstanding()
	if len(pending) != 1 || pending[0].ActionID != oldID || pending[0].Outcome != behavior.ActionUnknown {
		t.Fatal("the original UNKNOWN must stay in the host ledger", pending)
	}
	state, err := p.host.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	saved, _ := json.Marshal(state.Checkpoint)
	if !strings.Contains(string(saved), "unknownApproach") || !strings.Contains(string(saved), "dispatch_unconfirmed_no_retry") {
		t.Fatal("the unknown receipt must remain in exported Lua state", string(saved))
	}
}

// Live, UNKNOWN approaches recur every few seconds; the bounded history must
// keep working (newest 8) well past its bound without faulting the policy.
func TestLeaderObjectiveManyUnknownApproachesKeepNewestEight(t *testing.T) {
	p, obs := leadObjectiveFixture(t, fallbackSelf)
	first := fallbackGUID(fallbackNPC)
	obs.MeleeKnown, obs.Spells = true, nil
	objectiveTick(t, p, obs, "guardian_selected")
	obs.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: fallbackNPC, VisitId: 1, RangeYards: 3.5, RequireLos: true, Phase: "stopped"}
	var last any
	for round := 0; round < 11; round++ {
		var d behavior.Decision
		for i := 0; i < 6; i++ {
			d = p.decide(observeSparseEncounter(t, p, obs))
			if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "approach_target" {
				break
			}
		}
		if a, _ := d.Output["action"].(map[string]any); a == nil || a["capability"] != "approach_target" || d.Output["actionRequestId"] == last {
			t.Fatal("round", round, "expected a new approach press", d.Output)
		}
		last = d.Output["actionRequestId"]
		id, err := p.host.ReserveAction(d)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
			SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionUnknown, Payload: map[string]any{
				"policy_request_id": last, "target_guid": first, "capability": "approach_target",
				"phase": "dispatch_unconfirmed_no_retry", "transport_written": false,
			},
		}}); err != nil {
			t.Fatal(err)
		}
	}
	state, err := p.host.State(context.Background())
	if err != nil || state.Status.Fault != "" {
		t.Fatal("policy faulted", err, state.Status.Fault)
	}
	saved, _ := json.Marshal(state.Checkpoint)
	if n := strings.Count(string(saved), `"requestId"`); n != 8 {
		t.Fatal("want the newest 8 historical unknown approaches, got", n)
	}
}
