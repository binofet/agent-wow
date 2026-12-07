package world

import (
	"context"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func ownerGoalPolicy(t *testing.T) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse, string) {
	t.Helper()
	source, err := exec.Command("python3", "-B", "../../dev/encounter-bundle").Output()
	if err != nil {
		t.Fatal(err)
	}
	host, err := behavior.NewSessionWithOptions(context.Background(), fallbackSession, string(source), behavior.SessionOptions{ExecutionLimit: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p := &fallbackPolicyTest{t: t, host: host}
	o := waitTaskObservation()
	p.decide(observeSparseEncounter(t, p, o))
	return p, o, string(source)
}
func ownerGoalCommand(task string) map[string]any {
	return map[string]any{"task": task, "goalId": "dm-purpose", "id": "dm-purpose", "sessionId": fallbackSession, "selfGuid": "4", "originalRequestRef": "codex:human-message-fixture", "originalRequestSHA256": strings.Repeat("a", 64)}
}
func registerOwnerGoal(t *testing.T, p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse) map[string]any {
	t.Helper()
	v := ownerGoalCommand("goal_intent")
	v["purpose"] = "Continue the requested dungeon purpose using Lua"
	waitTaskCommand(t, p, v)
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	g, ok := out["goalIntent"].(map[string]any)
	if !ok || g["phase"] != "planning" {
		t.Fatal("external owner purpose did not reach canonical Lua", out)
	}
	return g
}
func TestOwnerGoalContinuousLuaChildAndPlannerHandoff(t *testing.T) {
	p, o, source := ownerGoalPolicy(t)
	g := registerOwnerGoal(t, p, o)
	request := g["plannerRequest"].(map[string]any)["id"]
	v := ownerGoalCommand("goal_plan")
	v["plannerRequestId"] = request
	v["command"] = map[string]any{"task": "wait_for_pull", "id": "goal-child"}
	waitTaskCommand(t, p, v)
	d := p.decide(observeSparseEncounter(t, p, o))
	a, _ := d.Output["action"].(map[string]any)
	if a["capability"] != "movement_owner" || a["owner"] != "task:goal-child" {
		t.Fatal("goal plan bypassed or failed to compose the real task stack", d.Output)
	}
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "acquire", "task:goal-child", "goal-token")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "task:goal-child", RemainingMs: 3000}
	if _, err := p.host.Reload(context.Background(), source+"\n-- same purpose reload", p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if out["goalIntent"].(map[string]any)["phase"] != "playing" || out["task"].(map[string]any)["id"] != "goal-child" {
		t.Fatal("reload lost ongoing purpose or child custody", out)
	}
	addFallbackTarget(o, fallbackNPC, 3, 500)
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.X, npc.Y, npc.Z = 15, 10, 10
	o.ObservedOwnerFocus = fallbackNPC
	d = p.decide(observeSparseEncounter(t, p, o))
	a, _ = d.Output["action"].(map[string]any)
	if a["mode"] != "release" {
		t.Fatal("actual child completion did not use ordinary cleanup", d.Output)
	}
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "release", "task:goal-child", "")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
	out = p.decide(observeSparseEncounter(t, p, o)).Output
	g = out["goalIntent"].(map[string]any)
	if g["phase"] != "planning" || g["plannerRequest"].(map[string]any)["id"] == request || g["missionCompletionVerified"] != false {
		t.Fatal("child completion erased purpose or invented whole-mission success", out)
	}
}
func TestOwnerGoalStopPreservesOriginalUnknown(t *testing.T) {
	p, o, _ := ownerGoalPolicy(t)
	g := registerOwnerGoal(t, p, o)
	v := ownerGoalCommand("goal_plan")
	v["plannerRequestId"] = g["plannerRequest"].(map[string]any)["id"]
	v["command"] = map[string]any{"task": "wait_for_pull", "id": "goal-child"}
	waitTaskCommand(t, p, v)
	d := p.decide(observeSparseEncounter(t, p, o))
	settleWaitOwnership(t, p, d, behavior.ActionUnknown, "acquire", "task:goal-child", "")
	waitTaskCommand(t, p, ownerGoalCommand("goal_stop"))
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if out["goalIntent"].(map[string]any)["phase"] != "cancelled" || p.host.Status().Pending != 1 || out["action"] != nil {
		t.Fatal("owner stop cleared or replayed original UNKNOWN", out, p.host.Status())
	}
}
func TestOwnerGoalCompletionNeedsOriginalPositiveObservedCriteria(t *testing.T) {
	for _, mode := range []string{"no_criterion", "unknown", "observed_death", "body_changed"} {
		t.Run(mode, func(t *testing.T) {
			p, o, _ := ownerGoalPolicy(t)
			v := ownerGoalCommand("goal_intent")
			v["purpose"] = "Observe the explicitly named body outcome"
			if mode != "no_criterion" {
				v["completion"] = map[string]any{"kind": "observed_deaths", "targetGuids": []any{fallbackGUID(fallbackNPC)}}
			}
			waitTaskCommand(t, p, v)
			addFallbackTarget(o, fallbackNPC, 0, 0)
			o.Targets[fallbackGUID(fallbackNPC)].AliveKnown = mode != "unknown"
			o.Targets[fallbackGUID(fallbackNPC)].Alive = proto.Bool(false)
			if mode == "body_changed" {
				p.decide(observeSparseEncounter(t, p, o))
				o.SessionId = "new-body"
			}
			out := p.decide(observeSparseEncounter(t, p, o)).Output
			g, _ := out["goalIntent"].(map[string]any)
			if mode == "observed_death" {
				if g["phase"] != "complete" || g["missionCompletionVerified"] != true {
					t.Fatal(out)
				}
			} else if g["phase"] == "complete" || g["missionCompletionVerified"] == true {
				t.Fatal("missing facts/replaced body became completion", out)
			}
		})
	}
}

func TestOwnerGoalMandatoryEntriesNeedActualAliveThenDeathInSameVisit(t *testing.T) {
	for _, mode := range []string{"all_observed", "corpse_only", "missing_boss", "replaced_visit"} {
		t.Run(mode, func(t *testing.T) {
			p, o, _ := ownerGoalPolicy(t)
			v := ownerGoalCommand("goal_intent")
			v["purpose"] = "Observe all mandatory boss entry outcomes; generators remain separate"
			v["completion"] = map[string]any{"kind": "observed_deaths", "creatureEntries": []any{float64(100), float64(200)}}
			waitTaskCommand(t, p, v)
			for i := uint64(0); i < 2; i++ {
				addFallbackTarget(o, fallbackNPC+i, 0, 500)
				o.Targets[fallbackGUID(fallbackNPC+i)].Entry = uint32(100 + 100*i)
			}
			if mode == "corpse_only" {
				for _, npc := range o.Targets {
					npc.Alive = proto.Bool(false)
				}
			}
			p.decide(observeSparseEncounter(t, p, o))
			if mode == "replaced_visit" {
				o.VisitId++
			}
			o.Targets[fallbackGUID(fallbackNPC)].Alive = proto.Bool(false)
			if mode != "missing_boss" {
				o.Targets[fallbackGUID(fallbackNPC+1)].Alive = proto.Bool(false)
			}
			out := p.decide(observeSparseEncounter(t, p, o)).Output
			g := out["goalIntent"].(map[string]any)
			if mode == "all_observed" {
				if g["phase"] != "complete" {
					t.Fatal(out)
				}
			} else if g["phase"] == "complete" {
				t.Fatal("unseen/old-visit/missing mandatory boss became completion", out)
			}
		})
	}
}

func TestOwnerGoalIgnoredChildRequestsPlannerInsteadOfStalling(t *testing.T) {
	p, o, _ := ownerGoalPolicy(t)
	g := registerOwnerGoal(t, p, o)
	v := ownerGoalCommand("goal_plan")
	v["plannerRequestId"] = g["plannerRequest"].(map[string]any)["id"]
	// The existing handler positively ignores this structurally incomplete
	// objective; goal metadata must not pretend it became an active child.
	v["command"] = map[string]any{"task": "lead_objective", "id": "incomplete-objective"}
	waitTaskCommand(t, p, v)
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	goal := out["goalIntent"].(map[string]any)
	if goal["phase"] != "planning" || goal["plannerRequest"].(map[string]any)["reason"] != "child_intent_not_observed" {
		t.Fatal("ignored child erased ongoing purpose", out)
	}
}

func ownerGoalData(t *testing.T, p *fallbackPolicyTest) map[string]any {
	t.Helper()
	view, err := p.host.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return view.Checkpoint["data"].(map[string]any)["goalIntent"].(map[string]any)
}
func TestOwnerGoalTerminalSuccessorKeepsOriginalUnknown(t *testing.T) {
	p, o, _ := ownerGoalPolicy(t)
	g := registerOwnerGoal(t, p, o)
	v := ownerGoalCommand("goal_plan")
	v["plannerRequestId"] = g["plannerRequest"].(map[string]any)["id"]
	v["command"] = map[string]any{"task": "wait_for_pull", "id": "original-child"}
	waitTaskCommand(t, p, v)
	d := p.decide(observeSparseEncounter(t, p, o))
	settleWaitOwnership(t, p, d, behavior.ActionUnknown, "acquire", "task:original-child", "")
	waitTaskCommand(t, p, ownerGoalCommand("goal_stop"))
	p.decide(observeSparseEncounter(t, p, o))
	successor := ownerGoalCommand("goal_intent")
	successor["id"] = "new-purpose"
	successor["originalRequestRef"] = "codex:new-human-request"
	successor["purpose"] = "A genuinely new authorized purpose"
	waitTaskCommand(t, p, successor)
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if out["goalIntent"].(map[string]any)["id"] != "new-purpose" || p.host.Status().Pending != 1 {
		t.Fatal("terminal parent blocked a new purpose or discarded old UNKNOWN", out, p.host.Status())
	}
	if ownerGoalData(t, p)["previousGoal"].(map[string]any)["id"] != "dm-purpose" {
		t.Fatal("original parent evidence disappeared")
	}
	// The old immutable registration cannot overwrite its successor.
	waitTaskCommand(t, p, map[string]any{"task": "goal_intent", "id": "dm-purpose", "sessionId": fallbackSession, "selfGuid": "4", "originalRequestRef": "codex:human-message-fixture", "originalRequestSHA256": strings.Repeat("a", 64), "purpose": "old delivery"})
	if got := p.decide(observeSparseEncounter(t, p, o)).Output["goalIntent"].(map[string]any)["id"]; got != "new-purpose" {
		t.Fatal(got)
	}
}
func TestOwnerGoalCompletionCleansChildBeforeAnotherProposal(t *testing.T) {
	p, o, _ := ownerGoalPolicy(t)
	v := ownerGoalCommand("goal_intent")
	v["purpose"] = "Observe this body and stop this child"
	v["completion"] = map[string]any{"kind": "observed_deaths", "targetGuids": []any{fallbackGUID(fallbackNPC)}}
	waitTaskCommand(t, p, v)
	addFallbackTarget(o, fallbackNPC, 0, 500)
	g := p.decide(observeSparseEncounter(t, p, o)).Output["goalIntent"].(map[string]any)
	plan := ownerGoalCommand("goal_plan")
	plan["plannerRequestId"] = g["plannerRequest"].(map[string]any)["id"]
	plan["command"] = map[string]any{"task": "wait_for_pull", "id": "owned-child"}
	waitTaskCommand(t, p, plan)
	d := p.decide(observeSparseEncounter(t, p, o))
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "acquire", "task:owned-child", "owned-token")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "task:owned-child", RemainingMs: 3000}
	p.decide(observeSparseEncounter(t, p, o))
	o.Targets[fallbackGUID(fallbackNPC)].Alive = proto.Bool(false)
	d = p.decide(observeSparseEncounter(t, p, o))
	a, _ := d.Output["action"].(map[string]any)
	goal := d.Output["goalIntent"].(map[string]any)
	if a["capability"] != "movement_owner" || a["mode"] != "release" || a["token"] != "owned-token" || goal["phase"] != "completing" {
		t.Fatal("completed parent left child active or skipped its exact cleanup", d.Output)
	}
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "release", "task:owned-child", "")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if out["goalIntent"].(map[string]any)["phase"] != "complete" || out["task"].(map[string]any)["phase"] != "complete" {
		t.Fatal("parent completed before observed child cleanup", out)
	}
}
func TestOwnerGoalEntryWitnessMemoryStaysPerCriterionAndStopsAtCompletion(t *testing.T) {
	p, o, _ := ownerGoalPolicy(t)
	v := ownerGoalCommand("goal_intent")
	v["purpose"] = "Observe one required entry"
	v["completion"] = map[string]any{"kind": "observed_deaths", "creatureEntries": []any{float64(100)}}
	waitTaskCommand(t, p, v)
	for i := uint64(0); i < 300; i++ {
		addFallbackTarget(o, fallbackNPC+i, 0, 500)
		o.Targets[fallbackGUID(fallbackNPC+i)].Entry = 100
	}
	p.decide(observeSparseEncounter(t, p, o))
	g := ownerGoalData(t, p)["goal"].(map[string]any)
	witnesses := g["seenBodies"].(map[string]any)
	if len(witnesses) != 1 {
		t.Fatalf("one criterion retained %d body witnesses", len(witnesses))
	}
	for id := range o.Targets {
		o.Targets[id].Alive = proto.Bool(false)
	}
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if out["goalIntent"].(map[string]any)["phase"] != "complete" {
		t.Fatal(out)
	}
	before := ownerGoalData(t, p)["goal"].(map[string]any)
	for i := uint64(300); i < 600; i++ {
		addFallbackTarget(o, fallbackNPC+i, 0, 500)
		o.Targets[fallbackGUID(fallbackNPC+i)].Entry = 100
	}
	p.decide(observeSparseEncounter(t, p, o))
	after := ownerGoalData(t, p)["goal"].(map[string]any)
	if len(after["seenBodies"].(map[string]any)) != 1 || len(before["observedCreatureEntries"].(map[string]any)) != len(after["observedCreatureEntries"].(map[string]any)) {
		t.Fatal("terminal completion kept accumulating witnesses")
	}
}

func TestOwnerGoalFulfilledAfterIgnoredChildDoesNotWaitForever(t *testing.T) {
	p, o, _ := ownerGoalPolicy(t)
	v := ownerGoalCommand("goal_intent")
	v["purpose"] = "Observe a definite outcome despite an ignored child"
	v["completion"] = map[string]any{"kind": "observed_deaths", "targetGuids": []any{fallbackGUID(fallbackNPC)}}
	waitTaskCommand(t, p, v)
	addFallbackTarget(o, fallbackNPC, 0, 500)
	g := p.decide(observeSparseEncounter(t, p, o)).Output["goalIntent"].(map[string]any)
	plan := ownerGoalCommand("goal_plan")
	plan["plannerRequestId"] = g["plannerRequest"].(map[string]any)["id"]
	plan["command"] = map[string]any{"task": "lead_objective", "id": "ignored-child"}
	waitTaskCommand(t, p, plan)
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if out["goalIntent"].(map[string]any)["plannerRequest"].(map[string]any)["reason"] != "child_intent_not_observed" {
		t.Fatal(out)
	}
	o.Targets[fallbackGUID(fallbackNPC)].Alive = proto.Bool(false)
	out = p.decide(observeSparseEncounter(t, p, o)).Output
	if out["goalIntent"].(map[string]any)["phase"] != "complete" {
		t.Fatal("fulfilled purpose waited for a child absent from actual canonical custody", out)
	}
}

func TestOwnerGoalCompletedChildDoesNotWaitForUnrelatedHealUnknown(t *testing.T) {
	p, o, _ := ownerGoalPolicy(t)
	v := ownerGoalCommand("goal_intent")
	v["purpose"] = "Keep unrelated action custody while completing this child"
	v["completion"] = map[string]any{"kind": "observed_deaths", "targetGuids": []any{fallbackGUID(fallbackNPC)}}
	waitTaskCommand(t, p, v)
	addFallbackTarget(o, fallbackNPC, 0, 500)
	g := p.decide(observeSparseEncounter(t, p, o)).Output["goalIntent"].(map[string]any)
	plan := ownerGoalCommand("goal_plan")
	plan["plannerRequestId"] = g["plannerRequest"].(map[string]any)["id"]
	plan["command"] = map[string]any{"task": "wait_for_pull", "id": "goal-child"}
	waitTaskCommand(t, p, plan)
	d := p.decide(observeSparseEncounter(t, p, o))
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "acquire", "task:goal-child", "goal-token")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "task:goal-child", RemainingMs: 3000}
	h := positionedHealObservation()
	h.Navigation = o.Navigation
	h.Targets = o.Targets
	h.Players["3"] = o.Players["3"]
	d = p.decide(observeSparseEncounter(t, p, h))
	a, _ := d.Output["action"].(map[string]any)
	if a["capability"] != "heal" {
		t.Fatal("fixture did not choose an independent heal", d.Output)
	}
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionUnknown, Payload: map[string]any{"capability": "heal", "spell_id": 6063, "target_guid": "8"}}})
	if err != nil {
		t.Fatal(err)
	}
	h.Targets[fallbackGUID(fallbackNPC)].Alive = proto.Bool(false)
	// Current native status positively observes the child's finite lease gone.
	// The old heal's outcome remains UNKNOWN and belongs to another capability.
	h.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
	out := p.decide(observeSparseEncounter(t, p, h)).Output
	if out["task"].(map[string]any)["phase"] != "complete" {
		t.Fatal("fixture child did not finish canonical cleanup", out)
	}
	if out["goalIntent"].(map[string]any)["phase"] != "complete" || p.host.Status().Pending != 1 {
		t.Fatal("unrelated heal UNKNOWN stalled parent or was discarded", out, p.host.Status())
	}
	view, err := p.host.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Pending) != 1 || view.Pending[0].ActionID != id || view.Pending[0].Outcome != behavior.ActionUnknown {
		t.Fatal("original heal identity/outcome was changed", view.Pending)
	}
	// The same unrelated UNKNOWN cannot prevent a fresh higher-level purpose
	// from observing that its structurally invalid child was not admitted.
	next := ownerGoalCommand("goal_intent")
	next["id"] = "next-purpose"
	next["originalRequestRef"] = "codex:next-purpose"
	next["purpose"] = "Continue with a new child"
	waitTaskCommand(t, p, next)
	g = p.decide(observeSparseEncounter(t, p, h)).Output["goalIntent"].(map[string]any)
	plan = ownerGoalCommand("goal_plan")
	plan["goalId"] = "next-purpose"
	plan["originalRequestRef"] = "codex:next-purpose"
	plan["plannerRequestId"] = g["plannerRequest"].(map[string]any)["id"]
	plan["command"] = map[string]any{"task": "lead_objective", "id": "ignored-child"}
	waitTaskCommand(t, p, plan)
	out = p.decide(observeSparseEncounter(t, p, h)).Output
	g = out["goalIntent"].(map[string]any)
	if g["phase"] != "planning" || g["plannerRequest"].(map[string]any)["reason"] != "child_intent_not_observed" || p.host.Status().Pending != 1 {
		t.Fatal("unrelated UNKNOWN prevented child admission handback", out)
	}
}

func TestOwnerGoalFeedbackSupersedesActivePlannerAndRejectsOldPlan(t *testing.T) {
	p, o, source := ownerGoalPolicy(t)
	g := registerOwnerGoal(t, p, o)
	old := g["plannerRequest"].(map[string]any)["id"]
	feedback := ownerGoalCommand("goal_feedback")
	feedback["feedbackId"] = "63a57c28-ec64-4d57-9486-bbd4342054de"
	feedback["feedbackSequence"] = "2"
	waitTaskCommand(t, p, feedback)
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	g = out["goalIntent"].(map[string]any)
	fresh := g["plannerRequest"].(map[string]any)["id"]
	if old == fresh || g["plannerRequest"].(map[string]any)["reason"] != "external_owner_feedback" {
		t.Fatal("feedback failed to supersede active planner", out)
	}
	v := ownerGoalCommand("goal_plan")
	v["plannerRequestId"] = old
	v["command"] = map[string]any{"task": "wait_for_pull", "id": "stale-child"}
	waitTaskCommand(t, p, v)
	out = p.decide(observeSparseEncounter(t, p, o)).Output
	if out["task"] != nil || out["goalIntent"].(map[string]any)["plannerRequest"].(map[string]any)["id"] != fresh {
		t.Fatal("superseded model request entered child stack", out)
	}
	if _, err := p.host.Reload(context.Background(), source+"\n-- retain feedback identity", p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	waitTaskCommand(t, p, feedback)
	out = p.decide(observeSparseEncounter(t, p, o)).Output
	if out["goalIntent"].(map[string]any)["plannerRequest"].(map[string]any)["id"] != fresh {
		t.Fatal("duplicate feedback made another model request", out)
	}
	v["plannerRequestId"] = fresh
	v["command"] = map[string]any{"task": "wait_for_pull", "id": "fresh-child"}
	waitTaskCommand(t, p, v)
	out = p.decide(observeSparseEncounter(t, p, o)).Output
	if out["task"].(map[string]any)["id"] != "fresh-child" {
		t.Fatal("fresh plan did not reach same canonical stack", out)
	}
}

func TestOwnerGoalFeedbackRetainsChildUnknownAndExplicitStop(t *testing.T) {
	p, o, _ := ownerGoalPolicy(t)
	g := registerOwnerGoal(t, p, o)
	v := ownerGoalCommand("goal_plan")
	v["plannerRequestId"] = g["plannerRequest"].(map[string]any)["id"]
	v["command"] = map[string]any{"task": "wait_for_pull", "id": "original-child"}
	waitTaskCommand(t, p, v)
	d := p.decide(observeSparseEncounter(t, p, o))
	settleWaitOwnership(t, p, d, behavior.ActionUnknown, "acquire", "task:original-child", "")
	feedback := ownerGoalCommand("goal_feedback")
	feedback["feedbackId"] = "63a57c28-ec64-4d57-9486-bbd4342054de"
	feedback["feedbackSequence"] = "3"
	waitTaskCommand(t, p, feedback)
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if p.host.Status().Pending != 1 || out["action"] != nil || out["goalIntent"].(map[string]any)["phase"] != "planning" {
		t.Fatal("feedback cleared/replayed UNKNOWN or failed planner handback", out, p.host.Status())
	}
	waitTaskCommand(t, p, ownerGoalCommand("goal_stop"))
	feedback["feedbackSequence"] = "4"
	waitTaskCommand(t, p, feedback)
	out = p.decide(observeSparseEncounter(t, p, o)).Output
	if out["goalIntent"].(map[string]any)["phase"] != "cancelled" || out["goalIntent"].(map[string]any)["plannerRequest"] != nil || p.host.Status().Pending != 1 {
		t.Fatal("feedback revived explicit stop or lost original UNKNOWN", out, p.host.Status())
	}
}
