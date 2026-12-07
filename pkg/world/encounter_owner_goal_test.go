package world

import (
	"context"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
	"os/exec"
	"strings"
	"testing"
)

func ownerGoalPolicy(t *testing.T) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse, string) {
	t.Helper()
	source, err := exec.Command("python3", "-B", "../../dev/encounter-bundle").Output()
	if err != nil {
		t.Fatal(err)
	}
	host, err := behavior.NewSession(context.Background(), fallbackSession, string(source))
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
