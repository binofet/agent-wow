package world

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
)

func farRangedObjectiveFixture(t *testing.T, x float32) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse, string) {
	t.Helper()
	p, obs := patrolPullFixture(t)
	target := fallbackGUID(fallbackNPC + 1)
	for id := range obs.Targets {
		if id != target {
			delete(obs.Targets, id)
		}
	}
	npc := obs.Targets[target]
	npc.X, npc.PositionRevision = x, npc.PositionRevision+1
	ordinaryPatrol(npc)
	obs.Spells["3018"].MaxRange = 30
	obs.TargetMovement = nil
	p.decide(observeRanged(t, p, obs, true))
	waitTaskCommand(t, p, map[string]any{
		"task": "lead_objective", "id": "far-ranged-approach", "sessionId": fallbackSession,
		"selfGuid": "4", "groupGuid": "7", "visitId": "1", "mapId": 0,
		"anchor": map[string]any{"x": 0, "y": 0, "z": 0}, "radiusYards": 100,
		"entries": []any{800}, "minHealthPercent": 80, "minManaPercent": 65,
		"pullSpellId": 3018, "pullMinRangeYards": 8,
	})
	return p, obs, target
}

func settleFarRangedAim(t *testing.T, p *fallbackPolicyTest, d behavior.Decision, target string, unknown bool) uint64 {
	t.Helper()
	a, _ := d.Output["action"].(map[string]any)
	if a["capability"] != "approach_target" || a["targetGuid"] != target ||
		a["rangeYards"] != float64(30) || a["minRangeYards"] != float64(8) || a["requireLos"] != true || d.Output["actionRequestId"] == nil {
		t.Fatalf("missing bounded 30/8 ranged approach: action=%v request=%v", a, d.Output["actionRequestId"])
	}
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	outcome, phase := behavior.ActionSettledUnverified, "dispatch_unconfirmed_no_retry"
	if unknown {
		outcome, phase = behavior.ActionUnknown, "transport_unconfirmed_no_retry"
	}
	_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
		SessionID: fallbackSession, ActionID: id, Outcome: outcome,
		Payload: map[string]any{"capability": "approach_target", "policy_request_id": d.Output["actionRequestId"],
			"target_guid": target, "transport_written": false, "phase": phase},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func farRangedReady(obs *actionsv1.EncounterObservationResponse) {
	obs.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: fallbackNPC + 1, VisitId: 1,
		RangeYards: 30, MinRangeYards: 8, RequireLos: true, Ready: true, Phase: "in_position"}
}

func TestRangedObjectiveApproachesFarInAreaThenChecksAimBeforeShoot(t *testing.T) {
	p, obs, target := farRangedObjectiveFixture(t, 90)
	obs.Players["3"].Power = 20
	if d := rangedObjectiveTick(t, p, obs, "waiting_for_party_readiness"); d.Output["action"] != nil {
		t.Fatal("approached before party readiness")
	}
	obs.Players["3"].Power = 100
	d := rangedObjectiveTick(t, p, obs, "guardian_selected")
	if d.Output["leadObjective"].(map[string]any)["selectedGuid"] != target || d.Output["action"] != nil {
		t.Fatal("did not stage the authorized in-area far roamer")
	}
	d = rangedObjectiveTick(t, p, obs, "waiting_for_action_receipt")
	settleFarRangedAim(t, p, d, target, false)
	// Movement is a separate observed fact, not an inference from the receipt.
	self := obs.Players["4"]
	self.X, self.PositionRevision, self.Moving = 65, self.PositionRevision+1, false
	farRangedReady(obs)
	d = rangedObjectiveTick(t, p, obs, "waiting_for_action_receipt")
	settleFarRangedAim(t, p, d, target, false) // changed endpoints require another check
	obs.Players["3"].Power = 20
	if d = rangedObjectiveTick(t, p, obs, "waiting_for_party_readiness"); d.Output["action"] != nil {
		t.Fatal("shot before restored party readiness")
	}
	obs.Players["3"].Power = 100
	d = rangedObjectiveTick(t, p, obs, "waiting_for_action_receipt")
	a, _ := d.Output["action"].(map[string]any)
	targets, _ := a["targets"].(map[string]any)
	if a["capability"] != "cast_spell" || a["spellId"] != float64(3018) ||
		targets["mask"] != float64(2) || targets["objectGuid"] != target || d.Output["actionRequestId"] == nil {
		t.Fatalf("checked ready lane did not produce the exact Shoot press: %v", a)
	}
}

func TestRangedObjectiveFarOutsideAreaNeverApproaches(t *testing.T) {
	p, obs, _ := farRangedObjectiveFixture(t, 101)
	for range 2 {
		d := p.decide(observeRanged(t, p, obs, true))
		o, _ := d.Output["leadObjective"].(map[string]any)
		if d.Output["action"] != nil || o["selectedGuid"] != nil {
			t.Fatalf("outside-area body became an authorized approach: selected=%v action=%v", o["selectedGuid"], d.Output["action"])
		}
	}
}

func TestRangedObjectiveUnknownFarApproachSurvivesCanonicalReload(t *testing.T) {
	p, obs, target := farRangedObjectiveFixture(t, 90)
	rangedObjectiveTick(t, p, obs, "guardian_selected")
	d := rangedObjectiveTick(t, p, obs, "waiting_for_action_receipt")
	id := settleFarRangedAim(t, p, d, target, true)
	p.decide(observeRanged(t, p, obs, true))
	path := filepath.Join(t.TempDir(), "intent.lua")
	if err := os.WriteFile(path, []byte(patrolPullIntent), 0600); err != nil {
		t.Fatal(err)
	}
	raw, err := exec.Command("python3", "-B", "../../dev/encounter-bundle", "--intent", path).CombinedOutput()
	if err != nil {
		t.Fatal(err, string(raw))
	}
	if _, err = p.host.Reload(context.Background(), string(raw), p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	obs.Players["4"].X, obs.Players["4"].PositionRevision = 65, obs.Players["4"].PositionRevision+1
	farRangedReady(obs)
	for range 2 {
		d = rangedObjectiveTick(t, p, obs, "waiting_for_action_receipt")
		if d.Output["action"] != nil || d.Output["leadObjective"].(map[string]any)["selectedGuid"] != target {
			t.Fatal("replayed or replaced the unknown far approach")
		}
	}
	state, err := p.host.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, receipt := range state.Pending {
		if receipt.ActionID == id && receipt.Outcome == behavior.ActionUnknown {
			found = true
		}
	}
	if !found {
		t.Fatal("canonical reload lost original UNKNOWN custody")
	}
}
