package world

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

func waitTaskObservation() *actionsv1.EncounterObservationResponse {
	o := fallbackObservation()
	o.Party = &actionsv1.EncounterParty{Group: fallbackRoster(true)}
	o.Players["3"] = fallbackPlayer(3)
	for _, player := range o.Players {
		player.PositionKnown, player.MovementKnown = true, true
		player.X, player.Y, player.Z = 10, 10, 10
	}
	o.Players["3"].X = 50
	o.Navigation = &actionsv1.NavigationObservation{Following: true, OwnerGuid: 3, MovementOwner: &actionsv1.MovementOwnerState{}}
	return o
}

func waitTaskCommand(t *testing.T, p *fallbackPolicyTest, value map[string]any) {
	t.Helper()
	if _, err := p.host.Enqueue(behavior.Event{Kind: "command", Value: value}); err != nil {
		t.Fatal(err)
	}
}

func settleWaitOwnership(t *testing.T, p *fallbackPolicyTest, decision behavior.Decision, outcome behavior.ActionOutcome, mode, owner, token string) {
	t.Helper()
	id, err := p.host.ReserveAction(decision)
	if err != nil {
		t.Fatal(err)
	}
	result := map[string]any{}
	if token != "" {
		result["token"] = token
	}
	if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
		SessionID: fallbackSession, ActionID: id, Outcome: outcome,
		Payload: map[string]any{"capability": "movement_owner", "mode": mode, "owner": owner, "result": result},
	}}); err != nil {
		t.Fatal(err)
	}
}

func beginWaitTask(t *testing.T) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	p, obs := newFallbackPolicyTest(t, ""), waitTaskObservation()
	waitTaskCommand(t, p, map[string]any{"task": "wait_for_pull", "id": "pull-1"})
	decision := p.decide(observeSparseEncounter(t, p, obs))
	action := decision.Output["action"].(map[string]any)
	if action["capability"] != "movement_owner" || action["mode"] != "acquire" || action["owner"] != "task:pull-1" {
		t.Fatal("wait task did not acquire finite movement ownership", decision.Output)
	}
	settleWaitOwnership(t, p, decision, behavior.ActionConfirmed, "acquire", "task:pull-1", "exact-token")
	obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "task:pull-1", RemainingMs: 3000, Revision: 1}
	out := p.decide(observeSparseEncounter(t, p, obs)).Output
	if out["action"] != nil || out["task"].(map[string]any)["phase"] != "waiting_for_owner_pull" || !obs.Navigation.Following {
		t.Fatal("wait changed standing follow intent or failed to hold", out)
	}
	return p, obs
}

func TestEncounterTemporaryWaitPreservesQueueAndDefendsActualIncomingAttack(t *testing.T) {
	p, obs := beginWaitTask(t)
	addFallbackTarget(obs, fallbackNPC, 3, 500)
	obs.Targets[fallbackGUID(fallbackNPC)].X, obs.Targets[fallbackGUID(fallbackNPC)].Y, obs.Targets[fallbackGUID(fallbackNPC)].Z = 40, 10, 10
	addFallbackTarget(obs, fallbackNPC+1, 0, 1)
	obs.ObservedOwnerFocus = fallbackNPC
	out := p.decide(observeSparseEncounter(t, p, obs)).Output
	if out["action"] != nil || out["focusGuid"] != fallbackGUID(fallbackNPC) || len(out["queue"].([]any)) != 2 {
		t.Fatal("wait chased the owner pull or discarded the shared queue", out)
	}
	obs.Engagement[fallbackGUID(fallbackNPC)].VictimGuid = fallbackSelf
	p.expectOffense(observeSparseEncounter(t, p, obs), "engaged_defense", fallbackNPC, 133)
}

func TestEncounterTemporaryWaitKeepsRealHealingAndReloadState(t *testing.T) {
	p, obs := beginWaitTask(t)
	if _, err := p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)+"\n-- task reload"), p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	if out := p.decide(observeSparseEncounter(t, p, obs)).Output; out["action"] != nil || out["task"].(map[string]any)["phase"] != "waiting_for_owner_pull" {
		t.Fatal("reload lost the active task or private ownership token", out)
	}
	heal := positionedHealObservation()
	heal.Navigation = obs.Navigation
	out := p.decide(observeSparseEncounter(t, p, heal)).Output
	action, _ := out["action"].(map[string]any)
	if action["capability"] != "heal" || action["targetGuid"] != "8" || action["spellId"] != float64(6063) {
		t.Fatal("temporary wait disabled ordinary healing", out)
	}
}

func TestEncounterTemporaryWaitAllowsHealingRouteRecovery(t *testing.T) {
	p, obs := beginWaitTask(t)
	heal := positionedHealObservation()
	heal.Navigation = obs.Navigation
	heal.Navigation.BodyMovementSupported = true
	heal.Healing.Patients[0].Distance = float64Pointer(45)
	heal.Players["8"].X = 55
	heal.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: 8, VisitId: 1, RangeYards: 40,
		RequireLos: true, Phase: "follow_navigation_unavailable"}
	for i := 0; i < 3; i++ {
		out := p.decide(observeSparseEncounter(t, p, heal)).Output
		action, _ := out["action"].(map[string]any)
		want := "approach_target"
		if i == 2 {
			want = "move_body"
		}
		if action["capability"] != want {
			t.Fatal("temporary hold blocked selected healing movement/recovery", i, out)
		}
	}
}

func TestEncounterTemporaryWaitReleasesOnArrivalAndNeverReplaysRetiredIntent(t *testing.T) {
	for _, reason := range []string{"pull_arrived", "owner_rooted_join", "canceled", "visit_changed", "dead"} {
		t.Run(reason, func(t *testing.T) {
			p, obs := beginWaitTask(t)
			switch reason {
			case "pull_arrived":
				addFallbackTarget(obs, fallbackNPC, 3, 500)
				npc := obs.Targets[fallbackGUID(fallbackNPC)]
				npc.X, npc.Y, npc.Z = 15, 10, 10
				obs.ObservedOwnerFocus = fallbackNPC
			case "owner_rooted_join":
				// The owner is rooted (Entangling Roots 28858, undispellable)
				// far short of the anchor while his pull is engaged on him.
				addFallbackTarget(obs, fallbackNPC, 3, 500)
				npc := obs.Targets[fallbackGUID(fallbackNPC)]
				npc.X, npc.Y, npc.Z = 60, 10, 10
				obs.Support = &actionsv1.EncounterSupport{PlayerAuras: []*actionsv1.PlayerAuras{{TargetGuid: 3, Complete: true,
					Auras: []*actionsv1.ObservedAura{{Slot: 8, SpellId: 28858, Negative: true, MetadataKnown: true, Revision: 1, AuraTypes: []uint32{26, 3}}}}}}
			case "canceled":
				waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": "pull-1"})
			case "visit_changed":
				obs.VisitId++
			case "dead":
				obs.Players["4"].Alive = boolPointer(false)
			}
			decision := p.decide(observeSparseEncounter(t, p, obs))
			action, _ := decision.Output["action"].(map[string]any)
			if action["mode"] != "release" || action["token"] != "exact-token" || decision.Output["task"].(map[string]any)["reason"] != reason {
				t.Fatal("task did not release only its exact ownership", reason, decision.Output)
			}
			settleWaitOwnership(t, p, decision, behavior.ActionConfirmed, "release", "task:pull-1", "")
			obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Revision: 2}
			out := p.decide(observeSparseEncounter(t, p, obs)).Output
			if out["task"].(map[string]any)["phase"] != "complete" || out["task"].(map[string]any)["reason"] != reason {
				t.Fatal("task did not pop after release", out)
			}
			waitTaskCommand(t, p, map[string]any{"task": "wait_for_pull", "id": "pull-1"})
			out = p.decide(observeSparseEncounter(t, p, obs)).Output
			if a, ok := out["action"].(map[string]any); ok && a["capability"] == "movement_owner" {
				t.Fatal("late old intent reactivated a completed task", out)
			}
		})
	}
}

func TestEncounterTemporaryWaitHoldsForFarPullWithoutOwnerRoot(t *testing.T) {
	p, obs := beginWaitTask(t)
	addFallbackTarget(obs, fallbackNPC, 3, 500)
	npc := obs.Targets[fallbackGUID(fallbackNPC)]
	npc.X, npc.Y, npc.Z = 60, 10, 10
	// A harmless or positive aura on the owner is not a root.
	obs.Support = &actionsv1.EncounterSupport{PlayerAuras: []*actionsv1.PlayerAuras{{TargetGuid: 3, Complete: true,
		Auras: []*actionsv1.ObservedAura{{Slot: 1, SpellId: 5302, Positive: true, MetadataKnown: true, Revision: 1, AuraTypes: []uint32{26}}}}}}
	out := p.decide(observeSparseEncounter(t, p, obs)).Output
	if out["action"] != nil || out["task"].(map[string]any)["phase"] != "waiting_for_owner_pull" {
		t.Fatal("unrooted owner pull released the hold", out)
	}
}

func TestEncounterTemporaryWaitSupersedingTaskCleansOldOwnerFirst(t *testing.T) {
	p, obs := beginWaitTask(t)
	waitTaskCommand(t, p, map[string]any{"task": "wait_for_pull", "id": "pull-2"})
	decision := p.decide(observeSparseEncounter(t, p, obs))
	action := decision.Output["action"].(map[string]any)
	if action["mode"] != "release" || action["owner"] != "task:pull-1" {
		t.Fatal("new task replaced old custody without cleanup", decision.Output)
	}
	settleWaitOwnership(t, p, decision, behavior.ActionConfirmed, "release", "task:pull-1", "")
	obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Revision: 2}
	p.decide(observeSparseEncounter(t, p, obs))
	out := p.decide(observeSparseEncounter(t, p, obs)).Output
	action = out["action"].(map[string]any)
	if action["mode"] != "acquire" || action["owner"] != "task:pull-2" || action["token"] != nil {
		t.Fatal("replacement reused the retired owner's token", out)
	}
}

func TestEncounterTemporaryWaitCanceledQueuedIntentCannotStartLater(t *testing.T) {
	p, obs := beginWaitTask(t)
	waitTaskCommand(t, p, map[string]any{"task": "wait_for_pull", "id": "pull-2"})
	waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": "pull-2"})
	decision := p.decide(observeSparseEncounter(t, p, obs))
	if decision.Output["action"].(map[string]any)["owner"] != "task:pull-1" {
		t.Fatal("queued cancellation changed current cleanup owner", decision.Output)
	}
	settleWaitOwnership(t, p, decision, behavior.ActionConfirmed, "release", "task:pull-1", "")
	obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Revision: 2}
	p.decide(observeSparseEncounter(t, p, obs))
	waitTaskCommand(t, p, map[string]any{"task": "wait_for_pull", "id": "pull-2"})
	if out := p.decide(observeSparseEncounter(t, p, obs)).Output; out["action"] != nil {
		t.Fatal("canceled queued intent later acquired movement", out)
	}
}

func boolPointer(value bool) *bool          { return &value }
func float64Pointer(value float64) *float64 { return &value }

func TestEncounterWaitHereHoldsThroughPullAndKeepsReachableHealing(t *testing.T) {
	p, obs := newFallbackPolicyTest(t, ""), waitTaskObservation()
	const owner = "task:here"
	obs.Navigation.FollowRevision = 5
	obs.Spells["133"].Available, obs.Spells["133"].MaxRange = true, 30
	addFallbackTarget(obs, fallbackNPC, 3, 500)
	npc := obs.Targets[fallbackGUID(fallbackNPC)]
	npc.X, npc.Y, npc.Z = 11, 10, 10
	obs.ObservedOwnerFocus = fallbackNPC
	waitTaskCommand(t, p, map[string]any{"task": "wait_here", "id": "here"})
	turn := p.decide(p.observe(obs))
	action, _ := turn.Output["action"].(map[string]any)
	if action["mode"] != "acquire" || action["owner"] != owner || action["leaseMs"] != float64(3000) {
		t.Fatal("ongoing pull prevented finite wait acquisition", turn.Output)
	}
	settleWaitOwnership(t, p, turn, behavior.ActionConfirmed, "acquire", owner, "here-token")
	obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: owner, RemainingMs: 3000, Revision: 1}
	obs.Engagement[fallbackGUID(fallbackNPC)].VictimGuid = fallbackSelf
	turn = p.expectOffense(p.observe(obs), "engaged_defense", fallbackNPC, 133)
	if turn.Output["task"].(map[string]any)["phase"] != "waiting_here" {
		t.Fatal("a nearby pull released the anchor", turn.Output)
	}
	heal := positionedHealObservation()
	heal.Navigation = obs.Navigation
	heal.Players["3"] = fallbackPlayer(3)
	heal.Players["3"].X, heal.Players["3"].PositionKnown = 65, true
	heal.Healing.Patients = append(heal.Healing.Patients, &actionsv1.HealingPatient{
		Guid: 3, Health: 1, MaxHealth: 100, UnderAttack: true, Distance: float64Pointer(55)})
	observe := func() map[string]any { return p.decide(observeSparseEncounter(t, p, heal)).Output }
	out := observe()
	action, _ = out["action"].(map[string]any)
	if action["capability"] != "heal" || action["targetGuid"] != "8" {
		t.Fatal("unreachable owner displaced the reachable patient", out)
	}
	heal.Healing.Patients = heal.Healing.Patients[1:]
	out = observe()
	if out["action"] != nil || out["followFormation"] != nil || out["task"].(map[string]any)["phase"] != "waiting_here" {
		t.Fatal("wait chased an injured owner", out)
	}
	if _, err := p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)+"\n-- held task"), p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	heal.Players[fallbackGUID(fallbackSelf)].X += 20
	heal.Navigation.MovementOwner.RemainingMs = 500
	out = observe()
	s := out["task"].(map[string]any)
	action, _ = out["action"].(map[string]any)
	if s["phase"] != "displaced_from_anchor" || s["anchor"].(map[string]any)["x"] != float64(10) ||
		action["mode"] != "renew" || action["token"] != "here-token" || out["followFormation"] != nil {
		t.Fatal("displacement or reload lost the anchor or renewal", out)
	}
}

func TestEncounterWaitHereWithoutAssistance(t *testing.T) {
	p, obs := newFallbackPolicyTest(t, ""), waitTaskObservation()
	const owner = "task:observer"
	obs.Spells["133"].Available, obs.Spells["133"].MaxRange = true, 30
	addFallbackTarget(obs, fallbackNPC, fallbackSelf, 500)
	npc := obs.Targets[fallbackGUID(fallbackNPC)]
	npc.X, npc.Y, npc.Z = 11, 10, 10
	waitTaskCommand(t, p, map[string]any{"task": "wait_here", "id": "observer", "assist": false})
	turn := p.decide(p.observe(obs))
	action, _ := turn.Output["action"].(map[string]any)
	if action["mode"] != "acquire" || action["owner"] != owner {
		t.Fatal("first decision did not acquire the observer hold", turn.Output)
	}
	settleWaitOwnership(t, p, turn, behavior.ActionConfirmed, "acquire", owner, "held")
	obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: owner, RemainingMs: 3000, Revision: 1}
	requireQuiet := func(out map[string]any) {
		task, _ := out["task"].(map[string]any)
		if task["phase"] != "waiting_here" || task["assist"] != false || out["action"] != nil ||
			out["followFormation"] != nil || out["portalCatchup"] != nil {
			t.Fatal("stationary observer assisted", out)
		}
	}
	requireQuiet(p.decide(p.observe(obs)).Output)
	obs.ActiveMeleeTargetGuid = fallbackNPC
	turn = p.decide(p.observe(obs))
	action, _ = turn.Output["action"].(map[string]any)
	if action["capability"] != "melee_stop" || action["targetGuid"] != fallbackGUID(fallbackNPC) {
		t.Fatal("existing attack did not stop", turn.Output)
	}
	obs.ActiveMeleeTargetGuid = 0
	heal := positionedHealObservation()
	heal.Navigation = obs.Navigation
	requireQuiet(p.decide(observeSparseEncounter(t, p, heal)).Output)
	if _, err := p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)+"\n-- observer hold"), p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	heal.Navigation.MovementOwner.RemainingMs = 500
	turn = p.decide(observeSparseEncounter(t, p, heal))
	action, _ = turn.Output["action"].(map[string]any)
	if action["mode"] != "renew" || action["token"] != "held" {
		t.Fatal("lost the observer's finite lease", turn.Output)
	}
	settleWaitOwnership(t, p, turn, behavior.ActionConfirmed, "renew", owner, "held")
	waitTaskCommand(t, p, map[string]any{"task": "resume_follow"})
	turn = p.decide(observeSparseEncounter(t, p, heal))
	settleWaitOwnership(t, p, turn, behavior.ActionConfirmed, "release", owner, "")
	heal.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Revision: 2}
	turn = p.decide(observeSparseEncounter(t, p, heal))
	action, _ = turn.Output["action"].(map[string]any)
	if action["capability"] != "heal" || action["targetGuid"] != "8" {
		t.Fatal("normal healing did not resume after release", turn.Output)
	}
}

func TestEncounterWaitHereResumesOnlyOnLaterIntentAfterOwnedCleanup(t *testing.T) {
	for _, via := range []string{"command", "native_revision"} {
		t.Run(via, func(t *testing.T) {
			p, obs := newFallbackPolicyTest(t, ""), waitTaskObservation()
			obs.Navigation.FollowRevision = 5
			waitTaskCommand(t, p, map[string]any{"task": "wait_here", "id": "stay"})
			d := p.decide(p.observe(obs))
			settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "acquire", "task:stay", "stay-token")
			obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "task:stay", RemainingMs: 3000}
			if out := p.decide(p.observe(obs)).Output; out["task"].(map[string]any)["phase"] != "waiting_here" {
				t.Fatal(out)
			}
			if via == "command" {
				waitTaskCommand(t, p, map[string]any{"task": "resume_follow"})
			} else {
				obs.Navigation.FollowRevision++
			}
			d = p.decide(p.observe(obs))
			action, _ := d.Output["action"].(map[string]any)
			if action["mode"] != "release" || action["token"] != "stay-token" || d.Output["followFormation"] != nil {
				t.Fatal(d.Output)
			}
			if via == "command" {
				settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "release", "task:stay", "")
				obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
				out := p.decide(p.observe(obs)).Output
				if task := out["task"].(map[string]any); task["phase"] != "complete" || task["reason"] != "follow_requested" {
					t.Fatal("confirmed token release did not retire the original wait", out)
				}
				return
			}
			settleWaitOwnership(t, p, d, behavior.ActionSettledUnverified, "release", "task:stay", "")
			out := p.decide(p.observe(obs)).Output
			if out["action"] != nil || out["followFormation"] != nil || out["task"].(map[string]any)["phase"] != "reconciling_movement_ownership" {
				t.Fatal("ambiguous release replayed or resumed follow", out)
			}
		})
	}
}

func TestEncounterRallyWalksToVisibleGuideUntilDestinationIsObserved(t *testing.T) {
	p, obs := newFallbackPolicyTest(t, ""), waitTaskObservation()
	obs.Players["87"] = fallbackPlayer(87)
	guide := obs.Players["87"]
	guide.PositionKnown, guide.MovementKnown = true, true
	guide.X, guide.Y, guide.Z = 35, 10, 10
	task := map[string]any{"task": "rally_to", "id": "walk-back", "guideGuid": "87", "destinationGuid": "3", "deadlineMonotonicMs": 999999999999}
	waitTaskCommand(t, p, task)
	d := p.decide(observeSparseEncounter(t, p, obs))
	proposed, _ := d.Output["action"].(map[string]any)
	if proposed["mode"] != "acquire" || proposed["owner"] != "task:walk-back" {
		t.Fatal("rally should acquire its own lease", d.Output)
	}
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "acquire", "task:walk-back", "lease")
	obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "task:walk-back", RemainingMs: 3000, Revision: 1}
	if _, err := p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)+"\n-- retain rally"), p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	out := p.decide(observeSparseEncounter(t, p, obs)).Output
	a, _ := out["action"].(map[string]any)
	if a["capability"] != "approach_target" || a["targetGuid"] != "87" || a["rangeYards"] != float64(5) {
		t.Fatal("rally must walk toward the observed guide", out)
	}
	guide.X = 12
	out = p.decide(observeSparseEncounter(t, p, obs)).Output
	if out["action"] != nil || out["task"].(map[string]any)["phase"] != "waiting_with_guide" {
		t.Fatal("guide proximity alone completed an escort", out)
	}
	obs.Players["3"].X = 13
	self := obs.Players[fallbackGUID(fallbackSelf)]
	self.PositionEstimated = true
	out = p.decide(observeSparseEncounter(t, p, obs)).Output
	if out["action"] != nil || out["task"].(map[string]any)["phase"] != "waiting_for_position_witness" {
		t.Fatal("estimated own position claimed arrival", out)
	}
	self.PositionEstimated = false
	obs.Players["3"].PositionInferred = true
	out = p.decide(observeSparseEncounter(t, p, obs)).Output
	if out["action"] != nil || out["task"].(map[string]any)["phase"] != "waiting_with_guide" {
		t.Fatal("inferred destination claimed arrival", out)
	}
	obs.Players["3"].PositionInferred = false
	d = p.decide(observeSparseEncounter(t, p, obs))
	if d.Output["action"].(map[string]any)["mode"] != "release" || d.Output["task"].(map[string]any)["reason"] != "rendezvous_observed" {
		t.Fatal("current destination observation should finish the task", d.Output)
	}
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "release", "task:walk-back", "")
	obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Revision: 2}
	p.decide(observeSparseEncounter(t, p, obs))
	waitTaskCommand(t, p, task)
	out = p.decide(observeSparseEncounter(t, p, obs)).Output
	if out["action"] != nil || out["task"].(map[string]any)["phase"] != "complete" || !obs.Navigation.Following {
		t.Fatal("finished rally replayed or toggled follow", out)
	}
}

func TestEncounterRallyRequiresVisiblePlayerAndFiniteDeadline(t *testing.T) {
	p, obs := newFallbackPolicyTest(t, ""), waitTaskObservation()
	task := map[string]any{"task": "rally_to", "id": "guide", "guideGuid": "87"}
	waitTaskCommand(t, p, task)
	out := p.decide(observeSparseEncounter(t, p, obs)).Output
	if out["action"] != nil || out["task"].(map[string]any)["phase"] != "invalid_rally_to_intent" {
		t.Fatal("accepted an unbounded rally", out)
	}
	task["deadlineMonotonicMs"] = 999999999999
	waitTaskCommand(t, p, task)
	out = p.decide(observeSparseEncounter(t, p, obs)).Output
	if out["action"] != nil || out["task"].(map[string]any)["phase"] != "waiting_for_visible_guide" {
		t.Fatal("moved to an unobserved guide", out)
	}
	guide := fallbackPlayer(87)
	guide.PositionKnown, guide.PositionEstimated = true, true
	obs.Players["87"] = guide
	out = p.decide(observeSparseEncounter(t, p, obs)).Output
	if out["action"] != nil || out["task"].(map[string]any)["phase"] != "waiting_for_visible_guide" {
		t.Fatal("followed an estimated guide", out)
	}
	waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": "guide"})
	out = p.decide(observeSparseEncounter(t, p, obs)).Output
	if out["action"] != nil || out["task"].(map[string]any)["reason"] != "canceled" {
		t.Fatal("canceling an unstarted rally moved the actor", out)
	}
}

func TestEncounterRallySettlesOwnMovementBeforeReleasingOnCancel(t *testing.T) {
	p, obs := newFallbackPolicyTest(t, ""), waitTaskObservation()
	waitTaskCommand(t, p, map[string]any{"task": "rally_to", "id": "walk", "guideGuid": "3", "deadlineMonotonicMs": 999999999999})
	d := p.decide(observeSparseEncounter(t, p, obs))
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "acquire", "task:walk", "lease")
	obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "task:walk", RemainingMs: 3000, Revision: 1}
	d = p.decide(observeSparseEncounter(t, p, obs))
	if d.Output["action"].(map[string]any)["capability"] != "approach_target" {
		t.Fatal("expected the initial walk", d.Output)
	}
	waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": "walk"})
	obs.Players[fallbackGUID(fallbackSelf)].Moving = true
	obs.Navigation.MotionUnconfirmed = true
	obs.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: 3, VisitId: 1}
	out := p.decide(observeSparseEncounter(t, p, obs)).Output
	if out["action"] != nil || out["task"].(map[string]any)["phase"] != "waiting_for_motion_confirmation" {
		t.Fatal("cancellation released or replayed unconfirmed movement", out)
	}
	obs.Navigation.MotionUnconfirmed = false
	obs.TargetMovement.TargetGuid = 8
	out = p.decide(observeSparseEncounter(t, p, obs)).Output
	if out["action"] != nil {
		t.Fatal("stopped movement to another target", out)
	}
	obs.TargetMovement.TargetGuid = 3
	out = p.decide(observeSparseEncounter(t, p, obs)).Output
	if out["action"].(map[string]any)["capability"] != "stop_movement" {
		t.Fatal("did not stop its own walk", out)
	}
	out = p.decide(observeSparseEncounter(t, p, obs)).Output
	if out["action"] != nil {
		t.Fatal("repeated STOP before its effect was known", out)
	}
	obs.Players[fallbackGUID(fallbackSelf)].Moving = false
	out = p.decide(observeSparseEncounter(t, p, obs)).Output
	if out["action"].(map[string]any)["mode"] != "release" {
		t.Fatal("did not release after observing a stopped body", out)
	}
}

func TestTemporaryTaskRequiresClockAndLeaseAndReconcilesUnknownGrant(t *testing.T) {
	body := `local i=frame.input
 if i.command then module.on_event({kind="command",value=i.command}) end
 if i.receipt then module.on_event({receipt=i.receipt}) end
 local view=module.step(i.obs,{clock=i.clock},"1",{},false,true)
 if i.commit and view.action then module.commit(view,view.action) end
 return {status=view.status,action=view.action,allowed=module.allow(view,i.obs,i.proposed)}`
	obs := map[string]any{"sessionId": "body", "selfGuid": "4", "visitId": "1", "mapId": float64(0),
		"players":    map[string]any{"4": map[string]any{"present": true, "aliveKnown": true, "alive": true, "positionKnown": true, "mapKnown": true, "mapId": float64(0), "movementKnown": true}},
		"navigation": map[string]any{"ownerGuid": "3", "movementOwner": map[string]any{}}}
	for _, missing := range []string{"clock", "lease"} {
		host := urgencyModule(t, "encounter-tasks.lua", body)
		input := map[string]any{"obs": obs, "command": map[string]any{"task": "wait_for_pull", "id": "w"}}
		want := "task_clock_unavailable"
		if missing == "lease" {
			input["clock"] = map[string]any{"monotonicMs": float64(0)}
			delete(obs["navigation"].(map[string]any), "movementOwner")
			want = "movement_owner_unavailable"
		}
		out, err := host.Decide(context.Background(), input)
		if err != nil || out.Output["status"].(map[string]any)["phase"] != want || out.Output["action"] != nil {
			t.Fatal("missing mechanic was hidden or task claimed to hold", out.Output, err)
		}
		input["command"] = map[string]any{"task": "cancel_task", "id": "w"}
		out, err = host.Decide(context.Background(), input)
		if err != nil || out.Output["status"].(map[string]any)["phase"] != "complete" || out.Output["action"] != nil {
			t.Fatal("unstarted task could not be canceled without a missing mechanic", out.Output, err)
		}
	}
	obs["navigation"].(map[string]any)["movementOwner"] = map[string]any{}
	host := urgencyModule(t, "encounter-tasks.lua", body)
	input := map[string]any{"obs": obs, "clock": map[string]any{"monotonicMs": float64(0)}, "commit": true,
		"command": map[string]any{"task": "wait_for_pull", "id": "w"}}
	if _, err := host.Decide(context.Background(), input); err != nil {
		t.Fatal(err)
	}
	delete(input, "command")
	input["receipt"] = map[string]any{"outcome": "settled_unverified", "payload": map[string]any{"capability": "movement_owner", "mode": "acquire", "owner": "task:w"}}
	input["proposed"] = map[string]any{"capability": "heal", "targetGuid": "4"}
	out, err := host.Decide(context.Background(), input)
	if err != nil || out.Output["action"] != nil || out.Output["allowed"] != true || out.Output["status"].(map[string]any)["phase"] != "reconciling_movement_ownership" {
		t.Fatal("unknown grant replayed or blocked healing", out.Output, err)
	}
	delete(input, "receipt")
	input["clock"] = map[string]any{"monotonicMs": float64(3000)}
	out, err = host.Decide(context.Background(), input)
	if err != nil || out.Output["action"].(map[string]any)["mode"] != "acquire" || out.Output["action"].(map[string]any)["token"] != nil {
		t.Fatal("observed finite expiry did not permit a fresh acquisition", out.Output, err)
	}
}

func TestTemporaryTaskCallerDeadlineAndBodyReplacement(t *testing.T) {
	body := `local i=frame.input
 if i.command then module.on_event({kind="command",value=i.command}) end
 if i.receipt then module.on_event({receipt=i.receipt}) end
 local view=module.step(i.obs,{clock=i.clock},"1",{},false,true)
 if view.action then module.commit(view,view.action) end
 return {status=view.status,action=view.action}`
	for _, mode := range []string{"deadline", "no_default_timeout", "body_changed"} {
		t.Run(mode, func(t *testing.T) {
			host := urgencyModule(t, "encounter-tasks.lua", body)
			owner := map[string]any{}
			obs := map[string]any{"sessionId": "body", "selfGuid": "4", "visitId": "1", "mapId": float64(0),
				"players":    map[string]any{"4": map[string]any{"present": true, "aliveKnown": true, "alive": true, "positionKnown": true, "mapKnown": true, "mapId": float64(0), "movementKnown": true}},
				"navigation": map[string]any{"ownerGuid": "3", "movementOwner": owner}}
			command := map[string]any{"task": "wait_for_pull", "id": "w"}
			if mode == "deadline" {
				command["deadlineMonotonicMs"] = float64(1000)
			}
			input := map[string]any{"obs": obs, "clock": map[string]any{"monotonicMs": float64(0)}, "command": command}
			if _, err := host.Decide(context.Background(), input); err != nil {
				t.Fatal(err)
			}
			delete(input, "command")
			owner["active"], owner["owner"], owner["remainingMs"] = true, "task:w", "3000"
			input["receipt"] = map[string]any{"outcome": "confirmed", "payload": map[string]any{"capability": "movement_owner", "mode": "acquire", "owner": "task:w", "result": map[string]any{"token": "exact"}}}
			if _, err := host.Decide(context.Background(), input); err != nil {
				t.Fatal(err)
			}
			delete(input, "receipt")
			input["clock"] = map[string]any{"monotonicMs": float64(1000000)}
			if mode == "body_changed" {
				obs["sessionId"] = "new-body"
			}
			out, err := host.Decide(context.Background(), input)
			if err != nil {
				t.Fatal(err)
			}
			status := out.Output["status"].(map[string]any)
			switch mode {
			case "deadline":
				if status["reason"] != "deadline" || out.Output["action"].(map[string]any)["mode"] != "release" {
					t.Fatal("caller deadline did not clean up", out.Output)
				}
			case "body_changed":
				if status["reason"] != "body_changed" || status["phase"] != "complete" || out.Output["action"] != nil {
					t.Fatal("old token was used against a new body", out.Output)
				}
			default:
				if status["phase"] != "waiting_for_owner_pull" || out.Output["action"] != nil {
					t.Fatal("script invented a default gameplay task timeout", out.Output)
				}
			}
		})
	}
}

// Live at Illyanna, Mira held for the tank's pull and never walked into
// Polymorph range of Ferra, so the ordered sheep was never cast. A control the
// owner orders by name may leave the wait area; nothing else may.
func TestWaitForPullLetsAnOrderedControlApproachItsTarget(t *testing.T) {
	p, obs := beginWaitTask(t)
	obs.Spells["118"] = &actionsv1.EncounterSpell{Known: true, Ready: true, Capability: "polymorph", Rank: 1, MaxRange: 30}
	addFallbackTarget(obs, fallbackNPC, 0, 800)
	npc := obs.Targets[fallbackGUID(fallbackNPC)]
	npc.X, npc.Y, npc.Z = 90, 10, 10 // far outside the 10 yd response area
	npc.UnitFlagsKnown = true
	if out := p.decide(observeSparseEncounter(t, p, obs)).Output; out["action"] != nil {
		t.Fatal("the hold moved without an order", out)
	}
	waitTaskCommand(t, p, map[string]any{"task": "control", "id": "sheep-ferra", "technique": "polymorph", "targetGuid": fallbackGUID(fallbackNPC)})
	out := p.decide(observeSparseEncounter(t, p, obs)).Output
	a, _ := out["action"].(map[string]any)
	if a == nil || a["capability"] != "approach_target" || a["targetGuid"] != fallbackGUID(fallbackNPC) {
		t.Fatal("the ordered control did not approach from the hold", out)
	}
	if task, _ := out["task"].(map[string]any); task == nil || task["kind"] != "wait_for_pull" {
		t.Fatal("the ordered control ended the hold", out)
	}
}

// Live in Dire Maul West the tank sat with motionUnconfirmed after a fight,
// standing still, and every travel step was refused until an operator sent a
// stop. Lua now presses one distinct stop of its own after the stale interval.
func TestStaleUnconfirmedMotionGetsOneLuaStop(t *testing.T) {
	source := strings.Replace(readEncounterBundle(t), "M.tuning.motion_stop_after_ms=5000", "M.tuning.motion_stop_after_ms=20", 1)
	source = strings.Replace(source, "M.tuning.motion_stop_retry_ms=5000", "M.tuning.motion_stop_retry_ms=60000", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, withClassModules(source))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	o.Navigation.MotionUnconfirmed = true
	if out := p.decide(observeSparseEncounter(t, p, o)).Output; out["action"] != nil {
		t.Fatal("stopped before the motion was stale", out)
	}
	time.Sleep(40 * time.Millisecond)
	d := p.decide(observeSparseEncounter(t, p, o))
	a, _ := d.Output["action"].(map[string]any)
	if a == nil || a["capability"] != "stop_movement" || a["targetGuid"] != "4" || a["rangeYards"] != float64(0) {
		t.Fatal("no Lua stop for stale unconfirmed motion", d.Output)
	}
	settleSignal(t, p, d, behavior.ActionSettledUnverified)
	// Not repeated inside the retry interval, and not at all once it settles.
	if out := p.decide(observeSparseEncounter(t, p, o)).Output; out["action"] != nil {
		t.Fatal("the stop was mashed", out)
	}
	o.Navigation.MotionUnconfirmed = false
	if out := p.decide(observeSparseEncounter(t, p, o)).Output; out["action"] != nil {
		t.Fatal("acted after motion settled", out)
	}
}

// After a wipe a ghost revived and teleported mid corpse run kept its native
// recovery custody waiting for a stop, and the session yielded every decision
// while that custody existed: the client had to be restarted. The living body
// now presses the one stale-motion stop even under that custody.
func TestStaleMotionStopStillFiresUnderRecoveryCustody(t *testing.T) {
	source := strings.Replace(readEncounterBundle(t), "M.tuning.motion_stop_after_ms=5000", "M.tuning.motion_stop_after_ms=20", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, withClassModules(source))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	o.Navigation.MotionUnconfirmed = true
	o.Interaction = &actionsv1.InteractionObservation{Owner: "recovery"}
	if out := p.decide(observeSparseEncounter(t, p, o)).Output; out["phase"] != "operator_recovery_hold" || out["action"] != nil {
		t.Fatal("want the plain recovery hold before the motion is stale", out)
	}
	time.Sleep(40 * time.Millisecond)
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	a, _ := out["action"].(map[string]any)
	if out["phase"] != "operator_recovery_hold" || a == nil || a["capability"] != "stop_movement" || a["targetGuid"] != "4" {
		t.Fatal("no stop for a living body wedged under recovery custody", out)
	}
	// A ghost on its corpse run is never stopped.
	o.Players["4"].Alive = proto.Bool(false)
	time.Sleep(40 * time.Millisecond)
	if out := p.decide(observeSparseEncounter(t, p, o)).Output; out["action"] != nil {
		t.Fatal("stopped a ghost", out)
	}
}

// A ghost's corpse run holds the native recovery custody for its own
// movement. The session used to yield every decision under that custody, so
// the death policy pressed again only after each lease ran out and the ghost
// stopped every few seconds. A dead body's recovery keeps deciding.
func TestDeadBodyKeepsDecidingItsRecoveryUnderItsOwnCustody(t *testing.T) {
	module, err := os.ReadFile("../../behaviors/death-recovery.lua")
	if err != nil {
		t.Fatal(err)
	}
	source := "local encounter_death_recovery=(function()\n" + string(module) + "\nend)()\n" + readEncounterBundle(t)
	session := func() *fallbackPolicyTest {
		host, err := behavior.NewSessionWithOptions(context.Background(), fallbackSession, withClassModules(source), behavior.SessionOptions{ExecutionLimit: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(host.Close)
		return &fallbackPolicyTest{t: t, host: host}
	}
	p, o := session(), leaderPlanObservation()
	o.Interaction = &actionsv1.InteractionObservation{Owner: "recovery"}
	o.Players["4"].Alive = proto.Bool(false)
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if out["phase"] != "operator_recovery_hold" || out["deathRecovery"] == nil {
		t.Fatal("the dead body's recovery was silenced under its own custody", out)
	}
	// A living body under that custody still yields.
	q, alive := session(), leaderPlanObservation()
	alive.Interaction = &actionsv1.InteractionObservation{Owner: "recovery"}
	if out := q.decide(observeSparseEncounter(t, q, alive)).Output; out["deathRecovery"] != nil {
		t.Fatal("a living body ran death recovery under an operator hold", out)
	}
}

func TestCompletedPullDoesNotConfineHealerToOldAnchor(t *testing.T) {
	for _, reason := range []string{"pull_arrived", "canceled"} {
		t.Run(reason, func(t *testing.T) {
			p, obs := beginWaitTask(t)
			if reason == "pull_arrived" {
				addFallbackTarget(obs, fallbackNPC, 3, 500)
				npc := obs.Targets[fallbackGUID(fallbackNPC)]
				npc.X, npc.Y, npc.Z = 15, 10, 10
				obs.ObservedOwnerFocus = fallbackNPC
			} else {
				waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": "pull-1"})
			}
			d := p.decide(observeSparseEncounter(t, p, obs))
			settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "release", "task:pull-1", "")
			obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Revision: 2}
			out := p.decide(observeSparseEncounter(t, p, obs)).Output
			if status := out["task"].(map[string]any); status["phase"] != "complete" || status["reason"] != reason {
				t.Fatal(status)
			}
			if reason == "canceled" {
				if _, err := p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)+"\n-- completed hold"), p.host.Status().Revision); err != nil {
					t.Fatal(err)
				}
			}
			heal := positionedHealObservation()
			heal.Navigation = obs.Navigation
			heal.Healing.Patients[0].Distance = float64Pointer(76)
			heal.Players["8"].X = 86
			out = p.decide(observeSparseEncounter(t, p, heal)).Output
			a, _ := out["action"].(map[string]any)
			if a["capability"] != "approach_target" || a["targetGuid"] != "8" || out["healHold"] != nil {
				t.Fatalf("prior pull restricted ordinary healing: action=%v hold=%v task=%v", a, out["healHold"], out["task"])
			}
		})
	}
}
