package world

import (
	"context"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"os"
	"strings"
	"testing"
)

func pullBackObservation() *actionsv1.EncounterObservationResponse {
	obs := waitTaskObservation()
	addFallbackTarget(obs, fallbackNPC, 0, 1000)
	npc := obs.Targets[fallbackGUID(fallbackNPC)]
	npc.X, npc.Y, npc.Z = 30, 10, 10
	npc.AttackObservation = &actionsv1.EncounterAttackObservation{}
	obs.Spells["585"] = &actionsv1.EncounterSpell{Known: true, Ready: true, Available: true, MetadataKnown: true, Capability: "offense", DirectDamage: 10, MaxRange: 30, CastTimeMs: 1000}
	return obs
}
func beginPullBack(t *testing.T) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	p, obs := newFallbackPolicyTest(t, ""), pullBackObservation()
	waitTaskCommand(t, p, map[string]any{"task": "pull_back", "id": "back", "targetGuid": fallbackGUID(fallbackNPC), "tankGuid": "3", "spellId": 585, "deadlineMonotonicMs": 999999999999})
	return p, obs
}

func boundedPullBack(t *testing.T) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	p, obs := newFallbackPolicyTest(t, ""), pullBackObservation()
	obs.Players["3"].X = 10
	obs.Players["4"].PositionRevision = 16
	waitTaskCommand(t, p, map[string]any{"task": "pull_back", "id": "back", "targetGuid": fallbackGUID(fallbackNPC),
		"tankGuid": "3", "spellId": 585, "responseYards": 7, "maxOutwardYards": 12, "deadlineMonotonicMs": 999999999999})
	return p, obs
}

func settlePullLaneAim(t *testing.T, p *fallbackPolicyTest, aim behavior.Decision, written bool, grpc string) {
	t.Helper()
	id, err := p.host.ReserveAction(aim)
	if err != nil {
		t.Fatal(err)
	}
	phase := "dispatch_unconfirmed_no_retry"
	if written {
		phase = "transport_written"
	}
	payload := map[string]any{"capability": "approach_target", "policy_request_id": aim.Output["actionRequestId"],
		"self_guid": "4", "target_guid": fallbackGUID(fallbackNPC), "visit_id": "1", "phase": phase, "transport_written": written}
	if grpc != "" {
		payload["grpc_status"] = grpc
	}
	_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
		SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionSettledUnverified, Payload: payload}})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPullBackBoundsPatrolApproachAtOriginalTank(t *testing.T) {
	for _, mode := range []string{"patrol_outside", "insufficient_step_room", "tank_relocated", "unresolved_aim", "stale_raw_after_write"} {
		t.Run(mode, func(t *testing.T) {
			p, obs := boundedPullBack(t)
			self, tank, npc := obs.Players["4"], obs.Players["3"], obs.Targets[fallbackGUID(fallbackNPC)]
			self.X, npc.X = 18, 48
			acquire := pullAction(t, p, obs, "movement_owner")
			settleWaitOwnership(t, p, acquire, behavior.ActionConfirmed, "acquire", "task:back", "aim-token")
			obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "task:back", RemainingMs: 3000}
			aim := pullAction(t, p, obs, "approach_target")
			if mode == "unresolved_aim" {
				settlePullLaneAim(t, p, aim, false, "DeadlineExceeded")
			} else {
				settlePullLaneAim(t, p, aim, true, "")
			}
			// The patrol moves between decisions; our last known stride moved
			// two yards. A reload must keep the same original tank location.
			self.PositionEstimated, self.PositionRevision, self.X = true, 17, 20
			npc.PositionRevision++
			npc.X = 49.5
			if mode == "patrol_outside" || mode == "unresolved_aim" {
				npc.X = 60
			} else if mode == "tank_relocated" {
				tank.X = 19
			} else if mode == "stale_raw_after_write" {
				self.PositionEstimated, self.PositionRevision, self.X = false, 16, 18
			}
			if _, err := p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)+"\n-- reload the armed patrol pull"), p.host.Status().Revision); err != nil {
				t.Fatal(err)
			}
			out := p.decide(observeSparseEncounter(t, p, obs)).Output
			action, _ := out["action"].(map[string]any)
			task := out["task"].(map[string]any)
			if mode == "stale_raw_after_write" {
				if action != nil || task["phase"] != "waiting_for_pull_position_after_aim" {
					t.Fatalf("another stride used the pre-write position: task=%v action=%v", task, action)
				}
				self.PositionRevision, self.X = 17, 20
				cleanup := pullAction(t, p, obs, "movement_owner")
				if a := cleanup.Output["action"].(map[string]any); a["mode"] != "release" || a["token"] != "aim-token" {
					t.Fatal("authoritative correction failed to retire the lane", a)
				}
				return
			}
			if mode == "unresolved_aim" {
				if action != nil || task["phase"] != "waiting_for_pull_aim_receipt" || task["cast"] != nil {
					t.Fatalf("unresolved aim lost custody: task=%v action=%v", task, action)
				}
				return
			}
			if action["capability"] != "movement_owner" || action["mode"] != "release" || action["token"] != "aim-token" ||
				task["reason"] != "pull_outward_lane_unavailable" || task["cast"] != nil {
				t.Fatalf("patrol chase did not retire its exact lease: task=%v action=%v", task, action)
			}
		})
	}
}

func TestPullBackBoundedLanePreservesOneSpellChild(t *testing.T) {
	for _, mode := range []string{"stable_target", "patrol_leaves_before_cast", "entered_cast_unknown"} {
		t.Run(mode, func(t *testing.T) {
			p, obs := boundedPullBack(t)
			self, npc := obs.Players["4"], obs.Targets[fallbackGUID(fallbackNPC)]
			npc.X = 39.5 // Target outside the 12-yard lane, within range after one two-yard stride.
			tank := obs.Players["3"]
			tank.MovementKnown = false
			p.expectNoAction(observeSparseEncounter(t, p, obs))
			tank.MovementKnown, tank.Moving = true, true
			p.expectNoAction(observeSparseEncounter(t, p, obs))
			tank.Moving, tank.PositionInferred = false, true
			p.expectNoAction(observeSparseEncounter(t, p, obs))
			tank.PositionInferred = false
			acquire := pullAction(t, p, obs, "movement_owner")
			settleWaitOwnership(t, p, acquire, behavior.ActionConfirmed, "acquire", "task:back", "aim-token")
			obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "task:back", RemainingMs: 3000}
			settlePullLaneAim(t, p, pullAction(t, p, obs, "approach_target"), true, "")
			// Own writes are normally not echoed. Actions supplies its actually
			// written XYZ; the encounter row retains the raw World revision.
			self.X, self.PositionEstimated = 12, true
			obs.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: fallbackNPC, VisitId: obs.VisitId, RangeYards: 28, RequireLos: true, Ready: true, Phase: "in_position"}
			// Check LOS at the new physical endpoint. Only the matching receipt
			// authorizes handing off the aim lease to the existing spell child.
			settlePullLaneAim(t, p, pullAction(t, p, obs, "approach_target"), false, "")
			if mode == "stable_target" {
				// A later no-write LOS check cannot make the old raw start
				// current again. The independent written endpoint can return.
				self.PositionEstimated, self.X = false, 10
				out := p.expectNoAction(observeSparseEncounter(t, p, obs))
				if task := out["task"].(map[string]any); task["phase"] != "waiting_for_pull_position_after_aim" {
					t.Fatal("used the raw start after the returned stride", task)
				}
				self.PositionEstimated, self.X = true, 12
			}
			release := pullAction(t, p, obs, "movement_owner")
			if a := release.Output["action"].(map[string]any); a["mode"] != "release" || a["token"] != "aim-token" {
				t.Fatal("wrong aim cleanup", a)
			}
			settleWaitOwnership(t, p, release, behavior.ActionConfirmed, "release", "task:back", "")
			obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
			child := pullAction(t, p, obs, "movement_owner")
			settleWaitOwnership(t, p, child, behavior.ActionConfirmed, "acquire", "spell:pull:back", "spell-token")
			obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "spell:pull:back", RemainingMs: 3000}
			if mode == "patrol_leaves_before_cast" {
				npc.X, npc.PositionRevision = 70, 19
				out := pullAction(t, p, obs, "movement_owner").Output
				if a := out["action"].(map[string]any); a["mode"] != "release" || a["token"] != "spell-token" {
					t.Fatal("armed child chased patrol or released another token", a)
				}
				return
			}
			cast := pullAction(t, p, obs, "cast_spell")
			if a := cast.Output["action"].(map[string]any); a["spellId"] != float64(585) ||
				a["targets"].(map[string]any)["objectGuid"] != fallbackGUID(fallbackNPC) {
				t.Fatal("cast changed the selected spell or creature", a)
			}
			if mode == "entered_cast_unknown" {
				settlePullCast(t, p, cast, behavior.ActionUnknown, false, fallbackNPC)
				tank.X, npc.X = 40, 70
				if _, err := p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)+"\n-- keep original spell"), p.host.Status().Revision); err != nil {
					t.Fatal(err)
				}
				out := p.expectNoAction(observeSparseEncounter(t, p, obs))
				if p.host.Status().Pending != 1 || out["task"].(map[string]any)["phase"] != "pull_cast_outcome_unknown" {
					t.Fatal("lane change retired the entered cast", out["task"])
				}
				return
			}
			settlePullCast(t, p, cast, behavior.ActionConfirmed, true, fallbackNPC)
			npc.AttackObservation = &actionsv1.EncounterAttackObservation{VictimKnown: true, VictimGuid: 3}
			releasePullSpell(t, p, obs)
			out := p.decide(observeSparseEncounter(t, p, obs)).Output
			if task := out["task"].(map[string]any); task["reason"] != "tank_handoff_observed" || task["contact"] == nil {
				t.Fatal("committed cast lost its observed tank handoff", task)
			}
		})
	}
}

func TestPullBackBoundedChildRechecksInitiallyReadyPatrol(t *testing.T) {
	p, obs := boundedPullBack(t)
	npc := obs.Targets[fallbackGUID(fallbackNPC)]
	obs.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: fallbackNPC, VisitId: obs.VisitId, RangeYards: 28, RequireLos: true, Ready: true, Phase: "in_position"}
	child := pullAction(t, p, obs, "movement_owner")
	settleWaitOwnership(t, p, child, behavior.ActionConfirmed, "acquire", "spell:pull:back", "spell-token")
	obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "spell:pull:back", RemainingMs: 3000}
	// The old native ready row does not carry endpoints. Even a small
	// still-in-range patrol move can change the line of sight.
	npc.Y, npc.PositionRevision = 12, 18
	recheck := pullAction(t, p, obs, "approach_target")
	settlePullLaneAim(t, p, recheck, false, "")
	cast := pullAction(t, p, obs, "cast_spell")
	if cast.Output["actionRequestId"] != "spell:cast:pull:back" {
		t.Fatal("recheck replaced the original child", cast.Output["actionRequestId"])
	}
}
func pullAction(t *testing.T, p *fallbackPolicyTest, obs *actionsv1.EncounterObservationResponse, capability string) behavior.Decision {
	t.Helper()
	d := p.decide(observeSparseEncounter(t, p, obs))
	a, _ := d.Output["action"].(map[string]any)
	// An ambush reads line of sight to its hit point before the press; an
	// unrelated test answers it clear.
	if a["capability"] == "line_of_sight" && capability != "line_of_sight" {
		settleSight(t, p, d, allClear)
		d = p.decide(observeSparseEncounter(t, p, obs))
		a, _ = d.Output["action"].(map[string]any)
	}
	if a["capability"] != capability {
		t.Fatalf("want %s, got %+v", capability, d.Output)
	}
	return d
}
func preparePullSpellLease(t *testing.T, p *fallbackPolicyTest, obs *actionsv1.EncounterObservationResponse) {
	t.Helper()
	d := pullAction(t, p, obs, "movement_owner")
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "acquire", "task:back", "aim-token")
	obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "task:back", RemainingMs: 3000}
	pullAction(t, p, obs, "approach_target")
	obs.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: fallbackNPC, VisitId: 1, RangeYards: 28, RequireLos: true, Ready: true}
	d = pullAction(t, p, obs, "movement_owner")
	if d.Output["action"].(map[string]any)["mode"] != "release" {
		t.Fatal(d.Output)
	}
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "release", "task:back", "")
	obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
	d = pullAction(t, p, obs, "movement_owner")
	if d.Output["action"].(map[string]any)["owner"] != "spell:pull:back" {
		t.Fatal("did not reuse exact spell request", d.Output)
	}
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "acquire", "spell:pull:back", "spell-token")
	obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "spell:pull:back", RemainingMs: 3000}
}
func preparePullCast(t *testing.T, p *fallbackPolicyTest, obs *actionsv1.EncounterObservationResponse) behavior.Decision {
	t.Helper()
	preparePullSpellLease(t, p, obs)
	return pullAction(t, p, obs, "cast_spell")
}
func settlePullCast(t *testing.T, p *fallbackPolicyTest, d behavior.Decision, outcome behavior.ActionOutcome, effect bool, target uint64) {
	t.Helper()
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: outcome,
		Payload: map[string]any{"capability": "cast_spell", "policy_request_id": d.Output["actionRequestId"], "spell_id": 585, "target_guid": fallbackGUID(target), "server_cast_go": outcome == behavior.ActionConfirmed, "transport_written": outcome != behavior.ActionNotDispatched, "effect_observed": effect, "phase": "fixture"}}}); err != nil {
		t.Fatal(err)
	}
}
func releasePullSpell(t *testing.T, p *fallbackPolicyTest, obs *actionsv1.EncounterObservationResponse) {
	t.Helper()
	d := pullAction(t, p, obs, "movement_owner")
	if d.Output["action"].(map[string]any)["owner"] != "spell:pull:back" || d.Output["action"].(map[string]any)["mode"] != "release" {
		t.Fatal(d.Output)
	}
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "release", "spell:pull:back", "")
	obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
	p.decide(observeSparseEncounter(t, p, obs)) // Existing spell lease cleanup observes the release.
}
func TestPullBackOneActualCastThenInCombatReturnAndTankHandoff(t *testing.T) {
	p, obs := beginPullBack(t)
	d := preparePullCast(t, p, obs)
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	// Pending cast is not another cast or movement.
	held := p.decide(observeSparseEncounter(t, p, obs)).Output
	if held["action"] != nil {
		t.Fatal("pending cast repeated", held)
	}
	if _, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionConfirmed,
		Payload: map[string]any{"capability": "cast_spell", "policy_request_id": d.Output["actionRequestId"], "spell_id": 585, "target_guid": fallbackGUID(fallbackNPC), "effect_observed": true, "server_cast_go": true, "transport_written": true}}}); err != nil {
		t.Fatal(err)
	}
	obs.Targets[fallbackGUID(fallbackNPC)].AttackObservation = &actionsv1.EncounterAttackObservation{VictimKnown: true, VictimGuid: fallbackSelf}
	releasePullSpell(t, p, obs)
	d = pullAction(t, p, obs, "movement_owner")
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "acquire", "task:back", "return-token")
	obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "task:back", RemainingMs: 3000}
	d = pullAction(t, p, obs, "approach_target")
	if d.Output["action"].(map[string]any)["targetGuid"] != "3" {
		t.Fatal("not returning to bound tank", d.Output)
	}
	obs.Targets[fallbackGUID(fallbackNPC)].AttackObservation.VictimGuid = 3
	d = pullAction(t, p, obs, "movement_owner")
	if d.Output["task"].(map[string]any)["reason"] != "tank_handoff_observed" {
		t.Fatal(d.Output)
	}
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "release", "task:back", "")
	obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
	out := p.decide(observeSparseEncounter(t, p, obs)).Output
	if out["task"].(map[string]any)["phase"] != "complete" {
		t.Fatal(out)
	}
	if _, err = p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)+"\n-- retain exact pull"), p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	waitTaskCommand(t, p, map[string]any{"task": "pull_back", "id": "back", "targetGuid": fallbackGUID(fallbackNPC), "tankGuid": "3", "spellId": 585, "deadlineMonotonicMs": 999999999999})
	if out = p.decide(observeSparseEncounter(t, p, obs)).Output; out["action"] != nil && out["action"].(map[string]any)["capability"] == "cast_spell" {
		t.Fatal("retired pull replayed", out)
	}
}

func TestPullBackUnknownCastPersistsWithoutRetry(t *testing.T) {
	p, obs := beginPullBack(t)
	d := preparePullCast(t, p, obs)
	settlePullCast(t, p, d, behavior.ActionUnknown, false, fallbackNPC)
	for i := 0; i < 3; i++ {
		out := p.decide(observeSparseEncounter(t, p, obs)).Output
		if out["action"] != nil {
			t.Fatal("UNKNOWN generated another action", out)
		}
	}
	if p.host.Status().Pending != 1 {
		t.Fatal("UNKNOWN was cleared", p.host.Status())
	}
	if _, err := p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)+"\n-- unknown remains"), p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": "back"})
	out := p.decide(observeSparseEncounter(t, p, obs)).Output
	if out["action"] != nil || p.host.Status().Pending != 1 {
		t.Fatal("cancel/reload replayed or cleared UNKNOWN", out, p.host.Status())
	}
}

func TestPullBackGoAndWrongTargetEffectAreNotContact(t *testing.T) {
	for _, target := range []uint64{fallbackNPC, fallbackNPC + 1} {
		t.Run(fallbackGUID(target), func(t *testing.T) {
			p, obs := beginPullBack(t)
			d := preparePullCast(t, p, obs)
			settlePullCast(t, p, d, behavior.ActionConfirmed, target != fallbackNPC, target)
			releasePullSpell(t, p, obs)
			for i := 0; i < 3; i++ {
				out := p.decide(observeSparseEncounter(t, p, obs)).Output
				if out["action"] != nil {
					t.Fatal("GO or other spawn authorized action", out)
				}
				task := out["task"].(map[string]any)
				if task["phase"] != "waiting_for_real_pull_contact" {
					t.Fatal(out)
				}
			}
		})
	}
}

func TestPullBackForeignLeaseAndInvalidSpellDoNotCast(t *testing.T) {
	t.Run("foreign lease", func(t *testing.T) {
		p, obs := beginPullBack(t)
		obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "foreign", RemainingMs: 3000}
		out := p.decide(observeSparseEncounter(t, p, obs)).Output
		if out["action"] != nil || out["task"].(map[string]any)["phase"] != "movement_owned_elsewhere" {
			t.Fatal(out)
		}
	})
	for _, kind := range []string{"unlearned", "weapon", "protected", "engaged"} {
		t.Run(kind, func(t *testing.T) {
			p, obs := beginPullBack(t)
			switch kind {
			case "unlearned":
				obs.Spells["585"].Known = false
			case "weapon":
				obs.Spells["585"].WeaponStrike = true
			case "protected":
				obs.Targets[fallbackGUID(fallbackNPC)].Protected = true
			case "engaged":
				obs.Targets[fallbackGUID(fallbackNPC)].AttackObservation = &actionsv1.EncounterAttackObservation{VictimKnown: true, VictimGuid: 3}
			}
			out := p.decide(observeSparseEncounter(t, p, obs)).Output
			if a, _ := out["action"].(map[string]any); a["spellId"] == float64(585) || out["task"].(map[string]any)["phase"] != "complete" {
				t.Fatal(out)
			}
		})
	}
}

func TestPullBackExplicitTaskYieldsOnlyExistingRangedLease(t *testing.T) {
	for _, modern := range []bool{false, true} {
		t.Run(map[bool]string{false: "legacy", true: "band"}[modern], func(t *testing.T) {
			p := newFallbackPolicyTest(t, "")
			obs := sludgePriorObservation()
			obs.Targets[fallbackGUID(fallbackNPC)].X = 30
			obs.Spells["585"] = &actionsv1.EncounterSpell{Known: true, Ready: true, Available: true, MetadataKnown: true, Capability: "offense", DirectDamage: 10, MaxRange: 30, CastTimeMs: 1000}
			// Current automatic priors intentionally leave distant unengaged
			// creatures passive. Establish a real explicit finite stance instead
			// of weakening that newer default just to obtain this fixture lease.
			waitTaskCommand(t, p, map[string]any{"task": "ranged_only", "id": "maraudon_sludge_backline",
				"creatureEntry": 12222, "mapId": 349, "visitId": "1", "minRangeYards": 14,
				"maxRangeYards": 36, "clearanceYards": 2, "durationMs": 600000})
			settlePriorLease(t, p, obs, modern)
			waitTaskCommand(t, p, map[string]any{"task": "pull_back", "id": "back", "targetGuid": fallbackGUID(fallbackNPC), "tankGuid": "3", "spellId": 585, "deadlineMonotonicMs": 999999999999})
			d := p.decide(observeRanged(t, p, obs, modern))
			a, _ := d.Output["action"].(map[string]any)
			if a["capability"] != "movement_owner" || a["mode"] != "release" || a["owner"] != "ranged:maraudon_sludge_backline" {
				t.Fatal("did not cooperatively release exact prior hold", d.Output)
			}
			id, err := p.host.ReserveAction(d)
			if err != nil {
				t.Fatal(err)
			}
			_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionConfirmed, Payload: map[string]any{"capability": "movement_owner", "mode": "release", "owner": "ranged:maraudon_sludge_backline", "result": map[string]any{"sessionId": fallbackSession, "selfGuid": "4"}}}})
			if err != nil {
				t.Fatal(err)
			}
			obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
			d = p.decide(observeRanged(t, p, obs, modern))
			a, _ = d.Output["action"].(map[string]any)
			if a["capability"] != "movement_owner" || a["owner"] != "task:back" || a["mode"] != "acquire" {
				t.Fatal("task failed normal lease acquisition", d.Output)
			}
			settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "acquire", "task:back", "own-task")
			obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "task:back", RemainingMs: 3000}
			d = p.decide(observeRanged(t, p, obs, modern))
			a, _ = d.Output["action"].(map[string]any)
			if a["capability"] != "approach_target" || d.Output["task"].(map[string]any)["phase"] == "complete" {
				t.Fatal("foreign hold release retired task", d.Output)
			}

		})
	}
}

func TestPullBackCancellationStopsOnlyOwnReturnThenWaitsForWitness(t *testing.T) {
	p, obs := beginPullBack(t)
	d := preparePullCast(t, p, obs)
	settlePullCast(t, p, d, behavior.ActionConfirmed, true, fallbackNPC)
	releasePullSpell(t, p, obs)
	d = pullAction(t, p, obs, "movement_owner")
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "acquire", "task:back", "return-token")
	obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "task:back", RemainingMs: 3000}
	pullAction(t, p, obs, "approach_target")
	obs.Players["4"].Moving = true
	obs.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: 3, VisitId: 1}
	waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": "back"})
	d = pullAction(t, p, obs, "stop_movement")
	// Merely choosing STOP is not a stopped witness; never repeat it or release.
	out := p.decide(observeSparseEncounter(t, p, obs)).Output
	if out["action"] != nil {
		t.Fatal("repeated STOP or released moving body", out)
	}
	obs.Players["4"].MovementKnown = false
	out = p.decide(observeSparseEncounter(t, p, obs)).Output
	if out["action"] != nil {
		t.Fatal("unknown motion released lease", out)
	}
	obs.Players["4"].MovementKnown = true
	obs.Players["4"].Moving = false
	d = pullAction(t, p, obs, "movement_owner")
	if d.Output["action"].(map[string]any)["mode"] != "release" {
		t.Fatal(d.Output)
	}
}

func TestPullBackKnownCastRefusalDoesNotRetry(t *testing.T) {
	p, obs := beginPullBack(t)
	d := preparePullCast(t, p, obs)
	settlePullCast(t, p, d, behavior.ActionNotDispatched, false, fallbackNPC)
	releasePullSpell(t, p, obs)
	for i := 0; i < 3; i++ {
		out := p.decide(observeSparseEncounter(t, p, obs)).Output
		if a, _ := out["action"].(map[string]any); a["capability"] == "cast_spell" {
			t.Fatal("refusal retried", out)
		}
		if out["task"].(map[string]any)["reason"] != "pull_cast_refused" {
			t.Fatal(out)
		}
	}
}

func TestPullBackRejectsPreexistingChildWithoutBorrowingItsEffect(t *testing.T) {
	for _, last := range []string{",last={id='pull:back',spellId=133,phase='transport_receipt',receipt={actionId='old-cast',outcome='confirmed',targetGuid='" + fallbackGUID(fallbackNPC) + "',effectObserved=true}}", ""} {
		t.Run(map[bool]string{true: "old_receipt", false: "retired_only"}[last != ""], func(t *testing.T) {
			source := strings.Replace(readEncounterBundle(t), "local function decide(frame)", "local seeded=encounter_spell_invocation.import_state({version=1,data={seen={['pull:back']='transport_receipt'}"+last+"}})\nlocal function decide(frame)", 1)
			host, err := behavior.NewSession(context.Background(), fallbackSession, withClassModules(source))
			if err != nil {
				t.Fatal(err)
			}
			defer host.Close()
			p := &fallbackPolicyTest{t: t, host: host}
			obs := pullBackObservation()
			waitTaskCommand(t, p, map[string]any{"task": "pull_back", "id": "back", "targetGuid": fallbackGUID(fallbackNPC), "tankGuid": "3", "spellId": 585, "deadlineMonotonicMs": 999999999999})
			for i := 0; i < 3; i++ {
				out := p.decide(observeSparseEncounter(t, p, obs)).Output
				task := out["task"].(map[string]any)
				if out["action"] != nil || task["contact"] != nil || task["reason"] != "pull_child_id_already_used" {
					t.Fatal("borrowed or replaced original child", out)
				}
			}
		})
	}
}

func TestPullBackCurrentTypedRequestMismatchCannotBorrowContact(t *testing.T) {
	p, obs := beginPullBack(t)
	d := preparePullCast(t, p, obs)
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
		SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionConfirmed,
		Payload: map[string]any{"capability": "cast_spell", "policy_request_id": "spell:cast:foreign",
			"spell_id": 585, "target_guid": fallbackGUID(fallbackNPC), "effect_observed": true, "transport_written": true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		out := p.decide(observeSparseEncounter(t, p, obs)).Output
		if out["action"] != nil || out["task"].(map[string]any)["contact"] != nil {
			t.Fatal("foreign request receipt authorized movement/contact", out)
		}
	}
}

func TestPullBackCheckpointCannotRetargetBoundGuide(t *testing.T) {
	raw, err := os.ReadFile("../../behaviors/encounter-tasks.lua")
	if err != nil {
		t.Fatal(err)
	}
	source := "local m=(function()\n" + string(raw) + "\nend)();return {on_event=function()return true end,export_state=function()return {version=1,data={}}end,import_state=function()return true end,decide=function(f)return {accepted=m.import_state(f.input.checkpoint)} end}"
	for _, kind := range []string{"valid", "guide", "destination", "child", "malformed_child_state"} {
		t.Run(kind, func(t *testing.T) {
			vm, err := behavior.NewSession(context.Background(), "pull-import", withClassModules(source))
			if err != nil {
				t.Fatal(err)
			}
			defer vm.Close()
			task := map[string]any{"id": "back", "kind": "pull_back", "targetGuid": fallbackGUID(fallbackNPC),
				"tankGuid": "3", "guideGuid": "3", "destinationGuid": "3", "spellId": 585, "childId": "pull:back",
				"deadline": 10000, "responseYards": 10}
			switch kind {
			case "guide":
				task["guideGuid"] = "8"
			case "destination":
				task["destinationGuid"] = "8"
			case "child":
				task["childId"] = "other"
			case "malformed_child_state":
				task["childQueued"] = "yes"
			}
			d, err := vm.Decide(context.Background(), map[string]any{"checkpoint": map[string]any{"version": 1, "data": map[string]any{"retired": map[string]any{}, "current": task}}})
			if err != nil || d.Output["accepted"] != (kind == "valid") {
				t.Fatal(kind, d.Output, err)
			}
		})
	}
}

func TestPullBackCastsOnceFromItsWrittenTurn(t *testing.T) {
	p, obs := newFallbackPolicyTest(t, ""), pullBackObservation()
	obs.Spells["10149"] = obs.Spells["585"]
	delete(obs.Spells, "585")
	target := fallbackGUID(fallbackNPC)
	waitTaskCommand(t, p, map[string]any{"task": "pull_back", "id": "back", "targetGuid": target,
		"tankGuid": "3", "spellId": 10149, "deadlineMonotonicMs": 999999999999})
	self := obs.Players[fallbackGUID(fallbackSelf)]
	self.Orientation = 3
	acquire := pullAction(t, p, obs, "movement_owner")
	settleWaitOwnership(t, p, acquire, behavior.ActionConfirmed, "acquire", "task:back", "aim-token")
	obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "task:back", RemainingMs: 3000}
	aim := pullAction(t, p, obs, "approach_target")
	aimID, err := p.host.ReserveAction(aim)
	if err != nil {
		t.Fatal(err)
	}
	self.PositionEstimated, self.PositionRevision, self.Orientation = true, 17, 0
	obs.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: fallbackNPC, VisitId: obs.VisitId, RangeYards: 28, RequireLos: true, Ready: true, Phase: "in_position"}
	p.expectNoAction(observeSparseEncounter(t, p, obs))
	_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
		SessionID: fallbackSession, ActionID: aimID, Outcome: behavior.ActionSettledUnverified,
		Payload: map[string]any{"capability": "approach_target", "policy_request_id": aim.Output["actionRequestId"],
			"phase": "transport_written", "transport_written": true, "self_guid": "4", "target_guid": target, "visit_id": "1"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	release := p.decide(observeSparseEncounter(t, p, obs))
	action, _ := release.Output["action"].(map[string]any)
	if action["capability"] != "movement_owner" || action["mode"] != "release" || action["owner"] != "task:back" {
		t.Fatalf("completed own turn did not release its aim lease: %v, %v", release.Output["task"], action)
	}
	settleWaitOwnership(t, p, release, behavior.ActionConfirmed, "release", "task:back", "")
	obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
	spellLease := pullAction(t, p, obs, "movement_owner")
	settleWaitOwnership(t, p, spellLease, behavior.ActionConfirmed, "acquire", "spell:pull:back", "spell-token")
	obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "spell:pull:back", RemainingMs: 3000}

	// Recheck the native target, LOS, actual facing and minimum range immediately
	// before dispatch, including after the ordinary child spell has its lease.
	obs.TargetMovement.RequireLos = false
	p.expectNoAction(observeSparseEncounter(t, p, obs))
	obs.TargetMovement.RequireLos, obs.TargetMovement.TargetGuid = true, fallbackNPC+1
	p.expectNoAction(observeSparseEncounter(t, p, obs))
	obs.TargetMovement.TargetGuid, self.Orientation = fallbackNPC, 3
	p.expectNoAction(observeSparseEncounter(t, p, obs))
	self.Orientation, self.X = 0, 28
	p.expectNoAction(observeSparseEncounter(t, p, obs))
	self.X, self.PositionInferred = 10, true
	p.expectNoAction(observeSparseEncounter(t, p, obs))
	self.PositionInferred = false
	if _, err = p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)+"\n-- retain exact aim"), p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}

	// Native targetMovement retains its ready row when another write moves the
	// caster or the target changes position. Recheck each changed LOS segment
	// using the existing spell lease and keep the same child through reload.
	npc := obs.Targets[target]
	for _, change := range []string{"caster", "target"} {
		if change == "caster" {
			self.X, self.PositionRevision = 11, 18
		} else {
			npc.X, npc.PositionRevision = 31, 19
		}
		recheck := pullAction(t, p, obs, "approach_target")
		check := recheck.Output["action"].(map[string]any)
		if check["targetGuid"] != target || check["requireLos"] != true || check["rangeYards"] != float64(28) ||
			recheck.Output["actionRequestId"] == aim.Output["actionRequestId"] {
			t.Fatal("changed endpoint reused the original check", change, recheck.Output)
		}
		checkID, err := p.host.ReserveAction(recheck)
		if err != nil {
			t.Fatal(err)
		}
		p.expectNoAction(observeSparseEncounter(t, p, obs))
		if _, err = p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)+"\n-- retain "+change+" check"), p.host.Status().Revision); err != nil {
			t.Fatal(err)
		}
		p.expectNoAction(observeSparseEncounter(t, p, obs))
		if _, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
			SessionID: fallbackSession, ActionID: checkID, Outcome: behavior.ActionSettledUnverified,
			Payload: map[string]any{"capability": "approach_target", "policy_request_id": recheck.Output["actionRequestId"],
				"phase": "dispatch_unconfirmed_no_retry", "transport_written": false,
				"self_guid": "4", "target_guid": target, "visit_id": "1"},
		}}); err != nil {
			t.Fatal(err)
		}
	}

	npc.Protected = true
	p.expectNoAction(observeSparseEncounter(t, p, obs))
	npc.Protected = false
	cast := pullAction(t, p, obs, "cast_spell")
	action = cast.Output["action"].(map[string]any)
	if action["spellId"] != float64(10149) || action["targets"].(map[string]any)["objectGuid"] != target {
		t.Fatal("changed directed spell", action)
	}
	castID, err := p.host.ReserveAction(cast)
	if err != nil {
		t.Fatal(err)
	}
	p.expectNoAction(observeSparseEncounter(t, p, obs))
	_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
		SessionID: fallbackSession, ActionID: castID, Outcome: behavior.ActionConfirmed,
		Payload: map[string]any{"capability": "cast_spell", "policy_request_id": cast.Output["actionRequestId"],
			"spell_id": 10149, "target_guid": target, "transport_written": true, "server_cast_go": true, "effect_observed": true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	obs.Targets[target].AttackObservation = &actionsv1.EncounterAttackObservation{VictimKnown: true, VictimGuid: 3}
	releasePullSpell(t, p, obs)
	out := p.decide(observeSparseEncounter(t, p, obs)).Output
	if task := out["task"].(map[string]any); task["phase"] != "complete" || task["reason"] != "tank_handoff_observed" {
		t.Fatal("known victim handoff did not complete the original pull", task)
	}
}

func TestPullBackKeepsNewEngagementAheadOfUnissuedChild(t *testing.T) {
	p, obs := beginPullBack(t)
	preparePullSpellLease(t, p, obs)
	obs.Targets[fallbackGUID(fallbackNPC)].AttackObservation = &actionsv1.EncounterAttackObservation{VictimKnown: true, VictimGuid: 3}
	out := p.expectNoAction(observeSparseEncounter(t, p, obs))
	if task := out["task"].(map[string]any); task["contact"] != nil {
		t.Fatal("credited a party attack to an unissued pull", task)
	}
}

func TestPullBackKeepsUncertainAimThroughReload(t *testing.T) {
	p, obs := beginPullBack(t)
	d := pullAction(t, p, obs, "movement_owner")
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "acquire", "task:back", "aim")
	obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "task:back", RemainingMs: 3000}
	aim := pullAction(t, p, obs, "approach_target")
	id, err := p.host.ReserveAction(aim)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
		SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionSettledUnverified,
		Payload: map[string]any{"capability": "approach_target", "policy_request_id": aim.Output["actionRequestId"],
			"self_guid": "4", "target_guid": fallbackGUID(fallbackNPC), "visit_id": "1",
			"phase": "dispatch_unconfirmed_no_retry", "transport_written": false, "grpc_status": "DeadlineExceeded"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	// The native position can still contain an older ready row for the same NPC.
	obs.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: fallbackNPC, VisitId: 1, RangeYards: 28, RequireLos: true, Ready: true, Phase: "in_position"}
	obs.Players["4"].PositionEstimated, obs.Players["4"].PositionRevision = true, 17
	for _, reload := range []bool{false, true} {
		if reload {
			if _, err = p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)+"\n-- retain uncertain aim"), p.host.Status().Revision); err != nil {
				t.Fatal(err)
			}
			obs.Players["4"].PositionEstimated = false
		}
		out := p.expectNoAction(observeSparseEncounter(t, p, obs))
		if task := out["task"].(map[string]any); task["phase"] != "waiting_for_pull_aim_receipt" || task["cast"] != nil {
			t.Fatal("ambiguous aim advanced or acquired a child", task)
		}
	}
}
