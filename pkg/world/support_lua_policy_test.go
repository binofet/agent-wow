package world

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

func newSupportPolicy(t *testing.T, decision string) *fallbackPolicyTest {
	t.Helper()
	script, err := os.ReadFile(filepath.Join("..", "..", "behaviors", "support.lua"))
	if err != nil {
		t.Fatal(err)
	}
	source := "local support=(function()\n" + string(script) + "\nend)()\n" + `
local observation
return {
  on_event=function(event) if event.kind=="encounter_observation" then observation=event.value end return support.on_event(event) end,
  decide=function(frame) if #frame.pending~=0 or not observation then return {} end
    return {action=support.` + decision + `(observation,frame)} end,
  export_state=support.export_state,import_state=support.import_state,
}`
	host, err := behavior.NewSession(context.Background(), fallbackSession, withClassModules(source))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	return &fallbackPolicyTest{t: t, host: host}
}

func supportResObservation() *actionsv1.EncounterObservationResponse {
	obs := fallbackObservation()
	obs.Party = &actionsv1.EncounterParty{Group: fallbackRoster(true)}
	dead := fallbackPlayer(fallbackLeader)
	dead.Alive = proto.Bool(false)
	obs.Players[fallbackGUID(fallbackLeader)] = dead
	obs.Support = &actionsv1.EncounterSupport{Resurrections: []*actionsv1.ResurrectionOption{{PatientGuid: fallbackLeader, CastTargetGuid: fallbackLeader, SpellId: 2006, Ready: true, CanApproach: true, RangeYards: 30}}}
	return obs
}

func TestLuaSupportResurrectsDeadLeaderAndRejectsOfflineOrRevivedPatient(t *testing.T) {
	policy := newSupportPolicy(t, "resurrect")
	obs := supportResObservation()
	result := policy.decide(policy.observe(obs))
	action, _ := result.Output["action"].(map[string]any)
	if action["capability"] != "resurrect" || action["targetGuid"] != fallbackGUID(fallbackLeader) || action["spellId"] != float64(2006) {
		t.Fatal(result.Output)
	}
	obs.Party.Group = fallbackRoster(false)
	policy.expectNoAction(policy.observe(obs))
	obs.Party.Group = fallbackRoster(true)
	obs.Players[fallbackGUID(fallbackLeader)].Alive = proto.Bool(true)
	policy.expectNoAction(policy.observe(obs))
}

func TestLuaSupportApproachesAndUsesTheOwnedCorpse(t *testing.T) {
	policy := newSupportPolicy(t, "resurrect")
	obs := supportResObservation()
	const corpse = uint64(0xf101000000000035)
	option := obs.Support.Resurrections[0]
	option.Ready, option.CastTargetGuid = false, corpse
	result := policy.decide(policy.observe(obs))
	action, _ := result.Output["action"].(map[string]any)
	if action["capability"] != "approach_target" || action["targetGuid"] != fallbackGUID(corpse) || action["rangeYards"] != float64(30) {
		t.Fatal(result.Output)
	}
	option.Ready = true
	result = policy.decide(policy.observe(obs))
	action, _ = result.Output["action"].(map[string]any)
	if action["capability"] != "resurrect" || action["targetGuid"] != fallbackGUID(fallbackLeader) || action["castTargetGuid"] != fallbackGUID(corpse) {
		t.Fatal(result.Output)
	}
}

func TestEncounterResurrectionChecksTheNeededCorpseApproach(t *testing.T) {
	p := newFallbackPolicyTest(t, "")
	obs := supportResObservation()
	const corpse = uint64(0xf101000000000035)
	obs.Support.Resurrections[0].CastTargetGuid = corpse
	obs.Support.Resurrections[0].Ready = false // This test exercises an actual needed approach.
	// The selected older GM feed omits completeness and directional reaction.
	obs.NearbyCreaturesComplete = false
	own, patient := obs.Players[fallbackGUID(fallbackSelf)], obs.Players[fallbackGUID(fallbackLeader)]
	own.PositionKnown, own.PositionRevision, own.MovementKnown, own.FactionTemplate = true, 7, true, 35
	own.LevelKnown, own.Level, patient.LevelKnown, patient.Level, patient.FactionTemplate = true, 80, true, 54, 1
	addFallbackTarget(obs, fallbackNPC, 0, 100)
	mob := obs.Targets[fallbackGUID(fallbackNPC)]
	mob.X, mob.UnitFlagsKnown, mob.LevelKnown, mob.Level, mob.FactionTemplate = 3, true, true, proto.Uint32(54), 54
	decide := func() map[string]any {
		d := p.decide(p.observe(obs))
		a, _ := d.Output["action"].(map[string]any)
		return a
	}
	check := func() {
		t.Helper()
		a := decide()
		hazards, _ := a["clearanceTargetGuids"].([]any)
		if a["capability"] != "approach_target" || a["targetGuid"] != fallbackGUID(corpse) ||
			a["rangeYards"] != float64(30) || a["minRangeYards"] != 22.5 || a["requireLos"] != true ||
			a["clearanceYards"] != float64(20) || len(hazards) != 1 || hazards[0] != fallbackGUID(fallbackNPC) {
			t.Fatalf("caster must withdraw from the patient's potential attacker: %v", a)
		}
	}
	check() // The unready corpse approach still respects the patient's potential attacker.
	mob.FactionTemplateHostileToSelf = proto.Bool(false)
	mob.Attackable = false // Missing/negative targetability does not say whether it can attack the patient.
	check()                // A later adapter can report a neutral caster reaction for the same patient hazard.
	own.X = -26
	check() // A movement step is not the native endpoint/LOS check.
	obs.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: corpse, VisitId: obs.VisitId, RangeYards: 30, MinRangeYards: 22.5,
		RequireLos: true, ClearanceTargetGuids: []uint64{fallbackNPC}, ClearanceYards: 20, Ready: true, Phase: "in_position"}
	mob.X = -24
	check() // Same cached ready receipt, but a creature is now two yards from the landing spot.
	mob.X = 3
	own.X = -25
	if a := decide(); a["capability"] != "stop_movement" {
		t.Fatalf("cached LOS from a different caster position admitted %v", a)
	}
	obs.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: corpse, VisitId: obs.VisitId, Phase: "stopped"}
	check()
	obs.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: corpse, VisitId: obs.VisitId, RangeYards: 30, MinRangeYards: 22.5,
		RequireLos: true, ClearanceTargetGuids: []uint64{fallbackNPC}, ClearanceYards: 20, Ready: true, Phase: "in_position"}
	obs.Support.Resurrections[0].Ready = true
	cast := p.decide(p.observe(obs))
	if a, _ := cast.Output["action"].(map[string]any); a["capability"] != "resurrect" || a["targetGuid"] != fallbackGUID(fallbackLeader) || a["castTargetGuid"] != fallbackGUID(corpse) {
		t.Fatalf("clear stationary caster, exact native range/LOS and patient: %v", a)
	}
	supportRetryReceipt(t, p.host, cast, behavior.ActionConfirmed, "resurrect", fallbackGUID(fallbackLeader))
	// The patient is observed alive at the landing, then dead there. The old
	// offer and its ready corpse cannot authorize another cast without moving.
	options := obs.Support.Resurrections
	obs.Support.Resurrections = nil
	patient.Alive, patient.PositionKnown, patient.X = proto.Bool(true), true, own.X
	p.decide(p.observe(obs))
	patient.Alive = proto.Bool(false)
	options[0].CastTargetGuid = fallbackLeader
	obs.Support.Resurrections = options
	options[0].Ready = false
	if a := decide(); a["capability"] != "approach_target" || a["targetGuid"] != fallbackGUID(fallbackLeader) || a["minRangeYards"] != 22.5 {
		t.Fatalf("new death at the caster's feet reused the old landing: %v", a)
	}
	delete(obs.Targets, fallbackGUID(fallbackNPC))
	d := p.decide(p.observe(obs))
	landing, _ := d.Output["resurrectionPosition"].(map[string]any)
	if landing["phase"] != "partial_nearby_view_without_standing_witness" || landing["nearbyCreaturesComplete"] != false {
		t.Fatal("an empty partial view claimed landing coverage", d.Output)
	}
	friend := fallbackPlayer(9)
	friend.FactionTemplate, friend.LevelKnown, friend.Level = patient.FactionTemplate, true, patient.Level
	friend.PositionKnown, friend.PositionAgeKnown, friend.MovementKnown, friend.CombatKnown, friend.X = true, true, true, true, own.X
	obs.Players["9"] = friend
	obs.Navigation = &actionsv1.NavigationObservation{OwnerGuid: 9}
	obs.TargetMovement = nil
	if a := decide(); a["capability"] != "approach_target" || a["targetGuid"] != fallbackGUID(fallbackLeader) || a["requireLos"] != true {
		t.Fatal("observed quiet comparable ally did not allow checking the outer band", a)
	}
	friend.InCombat = true
	d = p.decide(p.observe(obs))
	landing, _ = d.Output["resurrectionPosition"].(map[string]any)
	if landing["phase"] != "partial_nearby_view_without_standing_witness" {
		t.Fatal("an ally under attack certified the standing spot", d.Output)
	}
}

func TestPausedResurrectionRetainsRequestedPatientAndHealing(t *testing.T) {
	p := newFallbackPolicyTest(t, "")
	ctx := context.Background()
	if _, err := p.host.Enqueue(behavior.Event{Kind: "resurrection_request", Value: map[string]any{"targetGuid": "9"}}); err != nil {
		t.Fatal(err)
	}
	if err := p.host.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	source := readEncounterBundle(t)
	paused := strings.Replace(source, "resurrection_tuning={enabled=true,", "resurrection_tuning={enabled=false,", 1)
	if paused == source {
		t.Fatal("missing resurrection tuning")
	}
	if _, err := p.host.Reload(ctx, withClassModules(paused), p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	obs := supportResObservation()
	obs.Support.Resurrections[0].PatientGuid = 9
	obs.Support.Resurrections[0].CastTargetGuid = 9
	d := p.decide(p.observe(obs))
	landing, _ := d.Output["resurrectionPosition"].(map[string]any)
	a, _ := d.Output["action"].(map[string]any)
	if landing["phase"] != "policy_paused" || a["capability"] == "approach_target" || a["capability"] == "resurrect" {
		t.Fatal("paused policy reentered a retained request", d.Output)
	}
	heal := standingHealObservation()
	heal.Support = obs.Support
	d = p.decide(p.observe(heal))
	a, _ = d.Output["action"].(map[string]any)
	if a["capability"] != "heal" || a["targetGuid"] != fallbackGUID(fallbackLeader) {
		t.Fatal("resurrection-only pause affected ordinary healing", d.Output)
	}
}

func TestLuaSupportInterruptsHealingBeforeDamageWithoutLivingOwner(t *testing.T) {
	policy := newSupportPolicy(t, "interrupt")
	obs := supportResObservation()
	addFallbackTarget(obs, fallbackNPC, fallbackLeader, 100)
	addFallbackTarget(obs, fallbackNPC+1, fallbackLeader, 100)
	obs.Support.Interrupts = []*actionsv1.InterruptOption{
		{TargetGuid: fallbackNPC, SpellId: 1766, CastRevision: 7, RemainingMs: 300, Ready: true, CanApproach: true, RangeYards: 5},
		{TargetGuid: fallbackNPC + 1, SpellId: 1766, CastRevision: 8, RemainingMs: 1500, Healing: true, Ready: true, CanApproach: true, RangeYards: 5},
	}
	result := policy.decide(policy.observe(obs))
	action, _ := result.Output["action"].(map[string]any)
	if action["capability"] != "interrupt" || action["targetGuid"] != fallbackGUID(fallbackNPC+1) || action["castRevision"] != "8" {
		t.Fatal(result.Output)
	}
	obs.Targets[fallbackGUID(fallbackNPC+1)].Protected = true
	result = policy.decide(policy.observe(obs))
	action, _ = result.Output["action"].(map[string]any)
	if action["targetGuid"] != fallbackGUID(fallbackNPC) {
		t.Fatal("broke protected CC", result.Output)
	}
}

func TestLuaSupportResumesFromEmptyBusyObservationWithoutModeToggle(t *testing.T) {
	policy := newSupportPolicy(t, "interrupt")
	obs := supportResObservation()
	addFallbackTarget(obs, fallbackNPC, fallbackLeader, 100)
	policy.expectNoAction(policy.observe(obs)) // Fear/channel currently blocks mechanics.
	obs.Support.Interrupts = []*actionsv1.InterruptOption{{TargetGuid: fallbackNPC, SpellId: 1766, CastRevision: 9, RemainingMs: 1500, Healing: true, Ready: true, CanApproach: true}}
	result := policy.decide(policy.observe(obs))
	action, _ := result.Output["action"].(map[string]any)
	if action["capability"] != "interrupt" || action["castRevision"] != "9" {
		t.Fatal(result.Output)
	}
	obs.Players[fallbackGUID(fallbackSelf)].Alive = proto.Bool(false)
	policy.expectNoAction(policy.observe(obs))
}

// A released ghost leaves the caster's player view. Its landing hazards must
// use its remembered (or the caster's) level, not the 45-yard worst case that
// excluded every reachable standing spot in Dire Maul.
func TestEncounterResurrectionKeepsLevelClearanceForAReleasedPatient(t *testing.T) {
	p := newFallbackPolicyTest(t, "")
	obs := supportResObservation()
	const corpse = uint64(0xf101000000000035)
	obs.Support.Resurrections[0].CastTargetGuid = corpse
	obs.Support.Resurrections[0].Ready = false
	own, patient := obs.Players[fallbackGUID(fallbackSelf)], obs.Players[fallbackGUID(fallbackLeader)]
	own.PositionKnown, own.PositionRevision, own.MovementKnown, own.FactionTemplate = true, 7, true, 35
	own.LevelKnown, own.Level, patient.LevelKnown, patient.Level, patient.FactionTemplate = true, 56, true, 54, 1
	addFallbackTarget(obs, fallbackNPC, 0, 100)
	mob := obs.Targets[fallbackGUID(fallbackNPC)]
	mob.X, mob.UnitFlagsKnown, mob.LevelKnown, mob.Level, mob.FactionTemplate = 3, true, true, proto.Uint32(54), 54
	clearance := func() any {
		t.Helper()
		d := p.decide(p.observe(obs))
		a, _ := d.Output["action"].(map[string]any)
		if a["capability"] != "approach_target" {
			t.Fatalf("expected the corpse approach: %v", d.Output)
		}
		return a["clearanceYards"]
	}
	if got := clearance(); got != float64(20) {
		t.Fatalf("visible patient clearance = %v", got)
	}
	delete(obs.Players, fallbackGUID(fallbackLeader)) // released: no row
	if got := clearance(); got != float64(20) {
		t.Fatalf("released patient lost its remembered level: clearance %v", got)
	}
}
