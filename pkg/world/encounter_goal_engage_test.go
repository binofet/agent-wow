package world

import (
	"context"
	"reflect"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

func ownerEngageFixture(t *testing.T) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse, string, behavior.Decision) {
	t.Helper()
	p, o, source := ownerGoalPolicy(t)
	o.Party.Group.LeaderGuid = fallbackSelf
	o.MeleeKnown = true
	self := o.Players["4"]
	self.ClassKnown, self.ClassId, self.HealthKnown, self.CombatKnown = true, 1, true, true
	self.Health, self.MaxHealth = 100, 100
	addFallbackTarget(o, fallbackNPC, 0, 42)
	target := o.Targets[fallbackGUID(fallbackNPC)]
	target.Entry, target.MaxHealth, target.X, target.Y, target.Z = 14361, 42, 45, 10, 10
	target.FactionTemplateHostileToSelf = proto.Bool(false)
	target.MeleeReady = true
	p.decide(observeSparseEncounter(t, p, o))
	g := registerOwnerGoal(t, p, o)
	plan := ownerGoalCommand("goal_plan")
	plan["plannerRequestId"] = g["plannerRequest"].(map[string]any)["id"]
	plan["command"] = map[string]any{"task": "engage", "id": "engage-child", "targetGuid": fallbackGUID(fallbackNPC)}
	waitTaskCommand(t, p, plan)
	d := p.decide(observeSparseEncounter(t, p, o))
	return p, o, source, d
}

func replaceEngageWithObjective(t *testing.T, p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse) map[string]any {
	t.Helper()
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	goal := out["goalIntent"].(map[string]any)
	plan := ownerGoalCommand("goal_plan")
	request, ok := goal["plannerRequest"].(map[string]any)
	if !ok {
		t.Fatal("fixture has no actual native planner request", out)
	}
	plan["plannerRequestId"] = request["id"]
	plan["command"] = map[string]any{"task": "lead_objective", "id": "next-area", "sessionId": fallbackSession, "selfGuid": "4", "groupGuid": "7",
		"visitId": "1", "mapId": 0, "anchor": map[string]any{"x": 10, "y": 10, "z": 10}, "radiusYards": 100,
		"entries": []any{11476}, "minHealthPercent": 80, "minManaPercent": 65}
	waitTaskCommand(t, p, plan)
	return p.decide(observeSparseEncounter(t, p, o)).Output
}

func TestOwnerGoalEngageHandoffRetiresExactPull(t *testing.T) {
	p, o, source, d := ownerEngageFixture(t)
	out := d.Output
	goal := out["goalIntent"].(map[string]any)
	engage := out["engageIntent"].(map[string]any)
	if out["focusGuid"] != fallbackGUID(fallbackNPC) || out["phase"] != "future_pull_focus" ||
		goal["phase"] != "playing" || goal["plannerRequest"] != nil || engage["id"] != "engage-child" ||
		engage["phase"] != "engage_requested" || engage["gameEffectClaimed"] != false {
		t.Fatal("actual engage lacks truthful owned lifecycle", out)
	}
	sequence := engage["commandSequence"]
	if _, err := p.host.Reload(context.Background(), source, p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	p.decide(observeSparseEncounter(t, p, o))
	// Match the producer's subsequent handoff/new-objective sequence while
	// native approach still names the earlier, unengaged target.
	o.Players["4"].Moving = true
	o.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: fallbackNPC, VisitId: o.VisitId, Phase: "approaching", RangeYards: 3.5, RequireLos: true}
	handoff := ownerGoalCommand("goal_handoff")
	handoff["reason"] = "continue_instance"
	waitTaskCommand(t, p, handoff)
	out = replaceEngageWithObjective(t, p, o)
	saved, err := p.host.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	commands := saved.Checkpoint["data"].(map[string]any)["commands"].(map[string]any)["data"].(map[string]any)
	if commands["pull"] != nil || out["focusGuid"] == fallbackGUID(fallbackNPC) || out["phase"] == "engaged_defense" {
		t.Fatal("old goal left an orphan pull/chase or invented observed combat", out["phase"], out["focusGuid"], commands["pull"])
	}
	retired := out["engageIntent"].(map[string]any)
	if retired["active"] != false || retired["phase"] != "canceled" || retired["commandSequence"] != sequence ||
		o.TargetMovement.TargetGuid != fallbackNPC || o.TargetMovement.Phase != "approaching" {
		t.Fatal("retirement lost identity or pretended native motion was settled", out)
	}
}

func TestOwnerGoalEngageReplacementPreservesNewerDirectIntent(t *testing.T) {
	for _, id := range []string{"engage-child", "different-direct-id", ""} {
		t.Run(id, func(t *testing.T) {
			p, o, source, first := ownerEngageFixture(t)
			old := first.Output["engageIntent"].(map[string]any)
			addFallbackTarget(o, fallbackNPC+1, 0, 200)
			direct := map[string]any{"task": "engage", "targetGuid": fallbackGUID(fallbackNPC + 1)}
			if id != "" {
				direct["id"] = id
			}
			waitTaskCommand(t, p, direct)
			out := p.decide(observeSparseEncounter(t, p, o)).Output
			newer := out["engageIntent"].(map[string]any)
			if newer["commandSequence"] == old["commandSequence"] {
				t.Fatal("fixture did not enter a distinct direct instruction")
			}
			if _, err := p.host.Reload(context.Background(), source, p.host.Status().Revision); err != nil {
				t.Fatal(err)
			}
			p.decide(observeSparseEncounter(t, p, o))
			handoff := ownerGoalCommand("goal_handoff")
			handoff["reason"] = "new_area"
			waitTaskCommand(t, p, handoff)
			out = replaceEngageWithObjective(t, p, o)
			current := out["engageIntent"].(map[string]any)
			if current["active"] != true || current["commandSequence"] != newer["commandSequence"] ||
				current["targetGuid"] != fallbackGUID(fallbackNPC+1) {
				t.Fatal("old goal cleanup canceled a newer/direct instruction", out)
			}
		})
	}
}

func TestOwnerGoalEngageReplacementWithoutHandoffAndUnknown(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		t.Run(map[bool]string{false: "replacement", true: "unsettled_original"}[unknown], func(t *testing.T) {
			p, o, source, d := ownerEngageFixture(t)
			pending := p.host.Outstanding()
			if unknown {
				a, _ := d.Output["action"].(map[string]any)
				if a == nil {
					t.Fatal("fixture lacks an actual selected operation", d.Output)
				}
				id, err := p.host.ReserveAction(d)
				if err != nil {
					t.Fatal(err)
				}
				_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id,
					Outcome: behavior.ActionUnknown, Payload: map[string]any{"capability": a["capability"], "target_guid": a["targetGuid"], "transport_written": true}}})
				if err != nil {
					t.Fatal(err)
				}
				if err = p.host.Drain(context.Background()); err != nil {
					t.Fatal(err)
				}
				pending = p.host.Outstanding()
			}
			feedback := ownerGoalCommand("goal_feedback")
			feedback["feedbackId"], feedback["feedbackSequence"] = "new-owner-direction", "1"
			waitTaskCommand(t, p, feedback)
			out := replaceEngageWithObjective(t, p, o)
			if out["engageIntent"].(map[string]any)["active"] != false || out["focusGuid"] == fallbackGUID(fallbackNPC) {
				t.Fatal("accepted replacement left old engage producer", out)
			}
			if _, err := p.host.Reload(context.Background(), source, p.host.Status().Revision); err != nil {
				t.Fatal(err)
			}
			p.decide(observeSparseEncounter(t, p, o))
			if !reflect.DeepEqual(pending, p.host.Outstanding()) {
				t.Fatal("new goal cleanup rewrote the original unsettled action", pending, p.host.Outstanding())
			}
		})
	}
}

func TestOwnerGoalEngageHandoffPreservesObservedDefense(t *testing.T) {
	p, o, _, _ := ownerEngageFixture(t)
	o.Targets[fallbackGUID(fallbackNPC)].Engaged = true
	o.Engagement[fallbackGUID(fallbackNPC)] = &actionsv1.EncounterEngagement{VictimGuid: fallbackSelf}
	handoff := ownerGoalCommand("goal_handoff")
	handoff["reason"] = "plan_next_area"
	waitTaskCommand(t, p, handoff)
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if out["engageIntent"].(map[string]any)["active"] != false || out["focusGuid"] != fallbackGUID(fallbackNPC) || out["phase"] != "engaged_defense" {
		t.Fatal("withdrawing future intent suppressed actual ongoing defense", out)
	}
}

func TestOwnerGoalUnsupportedChildHasNoCommandSideEffects(t *testing.T) {
	for _, task := range []string{"focus", "control", "unimplemented_child"} {
		t.Run(task, func(t *testing.T) {
			p, o, _ := ownerGoalPolicy(t)
			addFallbackTarget(o, fallbackNPC, 0, 100)
			g := registerOwnerGoal(t, p, o)
			plan := ownerGoalCommand("goal_plan")
			plan["plannerRequestId"] = g["plannerRequest"].(map[string]any)["id"]
			plan["command"] = map[string]any{"task": task, "id": "unsupported-child", "targetGuid": fallbackGUID(fallbackNPC), "technique": "polymorph"}
			waitTaskCommand(t, p, plan)
			out := p.decide(observeSparseEncounter(t, p, o)).Output
			goal := out["goalIntent"].(map[string]any)
			saved, err := p.host.State(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			commands := saved.Checkpoint["data"].(map[string]any)["commands"].(map[string]any)["data"].(map[string]any)
			requests, _ := commands["requests"].([]any)
			if goal["phase"] != "planning" || goal["plannerRequest"].(map[string]any)["reason"] != "unsupported_goal_child" ||
				goal["lastRejectedChild"].(map[string]any)["task"] != task || commands["focus"] != nil || commands["pull"] != nil ||
				len(requests) != 0 {
				t.Fatal("unsupported child partially applied a standing command", out, commands)
			}
		})
	}
}

func TestOwnerGoalEngageCleanupRequiresItsExactBodyAndVisit(t *testing.T) {
	for _, field := range []string{"sessionId", "selfGuid", "visitId"} {
		t.Run(field, func(t *testing.T) {
			p, o, _, d := ownerEngageFixture(t)
			engage := d.Output["engageIntent"].(map[string]any)
			cancel := map[string]any{"task": "engage", "cancel": true, "id": engage["id"], "expectedCommandSequence": engage["commandSequence"],
				"sessionId": fallbackSession, "selfGuid": "4", "visitId": "1"}
			cancel[field] = "999"
			waitTaskCommand(t, p, cancel)
			out := p.decide(observeSparseEncounter(t, p, o)).Output
			if out["engageIntent"].(map[string]any)["active"] != true || out["focusGuid"] != fallbackGUID(fallbackNPC) {
				t.Fatal("foreign scoped cleanup canceled the current instruction", out)
			}
		})
	}
}

func TestOwnerGoalSpellChildStillPressesAndRetainsUnknown(t *testing.T) {
	p, o, source := ownerGoalPolicy(t)
	addFallbackTarget(o, fallbackNPC, 0, 200)
	g := registerOwnerGoal(t, p, o)
	plan := ownerGoalCommand("goal_plan")
	plan["plannerRequestId"] = g["plannerRequest"].(map[string]any)["id"]
	plan["command"] = map[string]any{"task": "cast_spell", "id": "goal-button", "spellId": 585,
		"requirements": map[string]any{"stationary": false}, "targets": map[string]any{"mask": 2, "objectGuid": fallbackGUID(fallbackNPC)}}
	waitTaskCommand(t, p, plan)
	d := p.decide(observeSparseEncounter(t, p, o))
	a, _ := d.Output["action"].(map[string]any)
	if a["capability"] != "cast_spell" || a["spellId"] != float64(585) ||
		d.Output["goalIntent"].(map[string]any)["phase"] != "playing" {
		t.Fatal("supported button child was rejected or lost lifecycle", d.Output)
	}
	id, err := p.host.ReserveButtonPress(d)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id,
		Outcome: behavior.ActionUnknown, Payload: map[string]any{"capability": "cast_spell", "spell_id": float64(585), "policy_request_id": d.Output["actionRequestId"], "transport_written": true}}})
	if err != nil {
		t.Fatal(err)
	}
	if err = p.host.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	pending := p.host.Outstanding()
	feedback := ownerGoalCommand("goal_feedback")
	feedback["feedbackId"], feedback["feedbackSequence"] = "next-purpose-input", "1"
	waitTaskCommand(t, p, feedback)
	out := replaceEngageWithObjective(t, p, o)
	if next, _ := out["action"].(map[string]any); next["capability"] == "cast_spell" || next["capability"] == "cancel_spell" {
		t.Fatal("goal transition replayed or canceled the original button", out)
	}
	if _, err = p.host.Reload(context.Background(), source, p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	p.decide(observeSparseEncounter(t, p, o))
	if !reflect.DeepEqual(pending, p.host.Outstanding()) {
		t.Fatal("goal transition erased the original unknown button", pending, p.host.Outstanding())
	}
}

func TestOwnerGoalLegacyEngageImportDoesNotInventOwnership(t *testing.T) {
	p, o, source, _ := ownerEngageFixture(t)
	// Present the exact pre-fix export shape to the real canonical importer.
	legacy := "local policy=(function()\n" + source + `
end)()
local original=policy.import_state
policy.import_state=function(saved)
 local p=saved.data.commands.data.pull
 p.id,p.commandSequence,p.sessionId,p.selfGuid=nil,nil,nil,nil
 saved.data.goalIntent.goal.child.kind="task"
 return original(saved)
end
return policy`
	if _, err := p.host.Reload(context.Background(), legacy, p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if out["engageIntent"].(map[string]any)["ownershipKnown"] != false {
		t.Fatal("import invented ownership for an old unproven directive", out)
	}
	waitTaskCommand(t, p, ownerGoalCommand("goal_stop"))
	out = p.decide(observeSparseEncounter(t, p, o)).Output
	if out["engageIntent"].(map[string]any)["active"] != true {
		t.Fatal("goal cleanup guessed that an old directive belonged to it", out)
	}
	waitTaskCommand(t, p, map[string]any{"task": "engage", "enabled": false, "cancel": true})
	out = p.decide(observeSparseEncounter(t, p, o)).Output
	if out["focusGuid"] == fallbackGUID(fallbackNPC) || out["engageIntent"].(map[string]any)["active"] != false {
		t.Fatal("explicit owner cancel no longer works for legacy directives", out)
	}
}

func TestOwnerGoalEngageRetiresOnlyOnObservedScopeOrDeath(t *testing.T) {
	for _, mode := range []string{"visit", "body", "self_dead", "target_dead"} {
		t.Run(mode, func(t *testing.T) {
			p, o, _, _ := ownerEngageFixture(t)
			switch mode {
			case "visit":
				o.VisitId++
			case "body":
				o.SessionId = "replacement-body"
			case "self_dead":
				o.Players["4"].Alive = proto.Bool(false)
			case "target_dead":
				o.Targets[fallbackGUID(fallbackNPC)].Alive = proto.Bool(false)
			}
			out := p.decide(observeSparseEncounter(t, p, o)).Output
			intent := out["engageIntent"].(map[string]any)
			if intent["active"] != false || intent["gameEffectClaimed"] != false {
				t.Fatal("observed terminal scope retained a producer or invented an effect", out)
			}
		})
	}
}

func TestOwnerGoalEngageSurvivesMissingIdentityIngress(t *testing.T) {
	for _, field := range []string{"session", "self", "visit"} {
		t.Run(field, func(t *testing.T) {
			p, o, source, first := ownerEngageFixture(t)
			before := first.Output["engageIntent"]
			gap := proto.Clone(o).(*actionsv1.EncounterObservationResponse)
			switch field {
			case "session":
				gap.SessionId = ""
			case "self":
				gap.SelfGuid = 0
			case "visit":
				gap.VisitId = 0
			}
			// No decision during the gap: ingress alone must not erase intent.
			observeSparseEncounter(t, p, gap)
			out := p.decide(observeSparseEncounter(t, p, o)).Output
			if !reflect.DeepEqual(before, out["engageIntent"]) || out["goalIntent"].(map[string]any)["phase"] != "playing" {
				t.Fatal("missing ingress identity became a positive scope replacement", before, out)
			}
			if _, err := p.host.Reload(context.Background(), source, p.host.Status().Revision); err != nil {
				t.Fatal(err)
			}
			out = p.decide(observeSparseEncounter(t, p, o)).Output
			if !reflect.DeepEqual(before, out["engageIntent"]) {
				t.Fatal("reload lost the retained owned engage after an observation gap", out)
			}
		})
	}
}

func TestOwnerGoalEngageCleanupPreservesNewerTaskWithSameID(t *testing.T) {
	p, o, source, _ := ownerEngageFixture(t)
	waitTaskCommand(t, p, map[string]any{"task": "wait_here", "id": "engage-child"})
	p.decide(observeSparseEncounter(t, p, o))
	before, err := p.host.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	taskData := func(s behavior.SessionState) map[string]any {
		return s.Checkpoint["data"].(map[string]any)["tasks"].(map[string]any)["data"].(map[string]any)
	}
	original := taskData(before)["current"]
	if original == nil {
		t.Fatal("fixture did not enter the newer direct task")
	}
	handoff := ownerGoalCommand("goal_handoff")
	handoff["reason"] = "next_direction"
	waitTaskCommand(t, p, handoff)
	if err = p.host.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	after, err := p.host.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(original, taskData(after)["current"]) {
		t.Fatal("engage producer cleanup mutated a newer task's intent or operation", original, taskData(after)["current"])
	}
	if _, err = p.host.Reload(context.Background(), source, p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	p.decide(observeSparseEncounter(t, p, o))
	after, err = p.host.State(context.Background())
	if err != nil || taskData(after)["current"].(map[string]any)["finishing"] != nil {
		t.Fatal("reload lost newer task custody after engage cleanup", after, err)
	}
}
