package world

import (
	"os"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"google.golang.org/protobuf/proto"
)

// Gazlowe, 931 follow-up: the healer's approach routes around the creature
// clearances, so a tank fighting inside one refuses it
// (creature_clearance_route_unavailable / goal_inside_clearance). The healer
// must not stand idle: it walks to a clear spot at spell reach, or, with no
// clear spot, holds and reports it.
func healClearanceRun(t *testing.T, packLevel uint32) (map[string]any, *fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	module, err := os.ReadFile("../../behaviors/movement-points.lua")
	if err != nil {
		t.Fatal(err)
	}
	entry, err := os.ReadFile("../../behaviors/instance-entry.lua")
	if err != nil {
		t.Fatal(err)
	}
	p := newFallbackPolicyTest(t, "local encounter_intent={role='healer'}\nlocal encounter_movement_points=(function()\n"+string(module)+
		"\nend)()\nlocal encounter_instance_entry=(function()\n"+string(entry)+"\nend)()\n")
	obs := positionedHealObservation()
	self := obs.Players[fallbackGUID(fallbackSelf)]
	self.MapKnown, self.MapId, self.LevelKnown, self.Level = true, obs.MapId, true, 60
	obs.Players[fallbackGUID(8)].Health = 100
	tank := obs.Players[fallbackGUID(fallbackLeader)]
	tank.PositionKnown, tank.HealthKnown, tank.Health, tank.MaxHealth = true, true, 25, 100
	tank.X, tank.Y, tank.Z = 70, 10, 10 // 60 yd from the healer, beyond the 40 yd heal
	obs.Healing.Patients = []*actionsv1.HealingPatient{{Guid: fallbackLeader, Health: 25, MaxHealth: 100, Distance: proto.Float64(60)}}
	const pack = 0xf130002cca000777
	addFallbackTarget(obs, pack, 0, 1000)
	q := obs.Targets[fallbackGUID(pack)]
	q.FactionTemplateHostileToSelf = proto.Bool(true)
	q.LevelKnown, q.Level = true, proto.Uint32(packLevel)
	q.X, q.Y, q.Z = 72, 10, 10 // the tank stands inside its clearance
	q.MapKnown, q.MapId, q.PositionKnown, q.Attackable = true, obs.MapId, true, true
	q.Protected = true
	obs.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: fallbackLeader, VisitId: 1, RangeYards: 40, RequireLos: true,
		Phase: "creature_clearance_route_unavailable", ClearanceBlock: "goal_inside_clearance", ClearanceBlockingGuids: []uint64{pack}}
	return p.decide(observeSparseEncounter(t, p, obs)).Output, p, obs
}

func TestRefusedHealApproachWalksToAClearSpotAtReach(t *testing.T) {
	out, p, obs := healClearanceRun(t, 60) // a 20 yd clearance
	f, _ := out["healFallback"].(map[string]any)
	to, _ := f["to"].(map[string]any)
	if f == nil || f["reason"] != "walk_to_clear_reach" || to == nil {
		t.Fatalf("want a walk to a clear spot at reach: %+v", out["healFallback"])
	}
	x, _ := to["x"].(float64)
	y, _ := to["y"].(float64)
	if dt := (x-70)*(x-70) + (y-10)*(y-10); dt > 40*40 {
		t.Fatalf("want the spot within heal reach of the tank: %v", to)
	}
	if dp := (x-72)*(x-72) + (y-10)*(y-10); dp < 20*20 {
		t.Fatalf("want the spot outside the pack's clearance: %v", to)
	}
	task, _ := p.decide(observeSparseEncounter(t, p, obs)).Output["task"].(map[string]any)
	if id, _ := task["id"].(string); task == nil || task["kind"] != "go_to" || len(id) < 11 || id[:11] != "heal-reach-" {
		t.Fatalf("want the walk to the clear spot running: %+v", task)
	}
}

func TestRefusedHealApproachHoldsWithNoClearSpot(t *testing.T) {
	out, _, _ := healClearanceRun(t, 80) // a 40 yd clearance covers the whole reach ring
	if f, _ := out["healFallback"].(map[string]any); f == nil || f["reason"] != "no_clear_reach_hold" {
		t.Fatalf("want the hold reported with no clear spot: %+v", out["healFallback"])
	}
}
