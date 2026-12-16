package world

import (
	"fmt"
	"os"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// Gazlowe, 931 follow-up: the healer's approach routes around the creature
// clearances, so a tank fighting inside one refuses it
// (creature_clearance_route_unavailable / goal_inside_clearance). The healer
// must not stand idle: it walks to a clear spot at spell reach, or, with no
// clear spot, holds and reports it.
func healClearanceRun(t *testing.T, packLevel uint32) (map[string]any, *fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	p, obs := healClearanceSetup(t, packLevel)
	return p.decide(observeSparseEncounter(t, p, obs)).Output, p, obs
}

func healClearanceSetup(t *testing.T, packLevel uint32) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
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
	return p, obs
}

// healReadStep settles the heal_reach read the decision carries: per-point
// floor heights (ground_layers) or sight results (line_of_sight).
func healReadStep(t *testing.T, p *fallbackPolicyTest, d behavior.Decision, floor func(i int) []any, sight func(i int) bool) {
	t.Helper()
	a, _ := d.Output["action"].(map[string]any)
	switch {
	case a != nil && a["capability"] == "ground_layers":
		pts, _ := a["points"].([]any)
		cols := make([]any, len(pts))
		for i, raw := range pts {
			cols[i] = map[string]any{"point": raw, "heights": floor(i)}
		}
		settleFlightpointDecision(t, p, d, behavior.ActionConfirmed, map[string]any{"columns": cols})
	case a != nil && a["capability"] == "line_of_sight":
		pairs, _ := a["pairs"].([]any)
		rows := make([]any, len(pairs))
		for i := range pairs {
			rows[i] = map[string]any{"clear": sight(i)}
		}
		settleFlightpointDecision(t, p, d, behavior.ActionConfirmed, map[string]any{"results": rows})
	default:
		t.Fatalf("want a heal_reach read: %+v", d.Output)
	}
}

func onFloor(int) []any { return []any{float64(10)} }

// fallbackOf decides once and returns the healer's fallback report.
func fallbackOf(t *testing.T, p *fallbackPolicyTest, obs *actionsv1.EncounterObservationResponse) (map[string]any, behavior.Decision) {
	t.Helper()
	d := p.decide(observeSparseEncounter(t, p, obs))
	f, _ := d.Output["healFallback"].(map[string]any)
	return f, d
}

// The spot is validated (floor at the patient's height, sight to him)
// before the walk; the walk goes to the nearest validated point in reach
// and outside the pack's clearance.
func TestRefusedHealApproachWalksToAClearSpotAtReach(t *testing.T) {
	out, p, obs := healClearanceRun(t, 60) // a 20 yd clearance
	if f, _ := out["healFallback"].(map[string]any); f == nil || f["reason"] != "validating_reach_points" {
		t.Fatalf("want the ring points validated first: %+v", out["healFallback"])
	}
	_, d := fallbackOf(t, p, obs)
	healReadStep(t, p, d, onFloor, nil)
	_, d = fallbackOf(t, p, obs)
	healReadStep(t, p, d, nil, func(int) bool { return true })
	f, _ := fallbackOf(t, p, obs)
	to, _ := f["to"].(map[string]any)
	if f == nil || f["reason"] != "walk_to_clear_reach" || to == nil {
		t.Fatalf("want a walk to a validated spot: %+v", f)
	}
	x, _ := to["x"].(float64)
	y, _ := to["y"].(float64)
	if dt := (x-70)*(x-70) + (y-10)*(y-10); dt > 40*40 {
		t.Fatalf("want the spot within heal reach of the tank: %v", to)
	}
	if dp := (x-72)*(x-72) + (y-10)*(y-10); dp < 20*20 {
		t.Fatalf("want the spot outside the pack's clearance: %v", to)
	}
	// One walk at a time: no new walk while it runs.
	f2, _ := fallbackOf(t, p, obs)
	if f2["id"] != f["id"] {
		t.Fatalf("want the running walk kept, not re-sent: %+v then %+v", f, f2)
	}
}

// Grommash, review of 932: the best point's walk ending without the heal
// (refused, short, cancelled) excludes that point; the next validated one is
// taken, and a point without floor or sight is never walked to.
func TestRefusedHealSpotTakesTheNextValidatedPoint(t *testing.T) {
	_, p, obs := healClearanceRun(t, 60)
	_, d := fallbackOf(t, p, obs)
	healReadStep(t, p, d, onFloor, nil)
	_, d = fallbackOf(t, p, obs)
	// The nearest candidate has no sight to the tank (a pillar).
	healReadStep(t, p, d, nil, func(i int) bool { return i != 0 })
	first, _ := fallbackOf(t, p, obs)
	waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": first["id"]})
	var next map[string]any
	for i := 0; i < 4 && (next == nil || next["id"] == first["id"]); i++ {
		next, _ = fallbackOf(t, p, obs)
	}
	if next == nil || next["reason"] != "walk_to_clear_reach" || next["id"] == first["id"] || fmt.Sprint(next["to"]) == fmt.Sprint(first["to"]) {
		t.Fatalf("want the next validated point after the first walk ended: %+v then %+v", first, next)
	}
}

// Every candidate fails validation: the healer holds and reports it, and
// sends no further read or walk while the tank stays put.
func TestRefusedHealApproachHoldsWithNoClearSpot(t *testing.T) {
	_, p, obs := healClearanceRun(t, 60)
	_, d := fallbackOf(t, p, obs)
	healReadStep(t, p, d, onFloor, nil)
	_, d = fallbackOf(t, p, obs)
	healReadStep(t, p, d, nil, func(int) bool { return false })
	for i := 0; i < 3; i++ {
		f, d := fallbackOf(t, p, obs)
		if f == nil || f["reason"] != "no_clear_reach_hold" {
			t.Fatalf("want the hold reported with no clear spot: %+v", f)
		}
		if a, _ := d.Output["action"].(map[string]any); a != nil && (a["capability"] == "ground_layers" || a["capability"] == "line_of_sight") {
			t.Fatalf("want no further read: %+v", a)
		}
		if task, _ := d.Output["task"].(map[string]any); task != nil && task["kind"] == "go_to" {
			t.Fatalf("want no walk: %+v", task)
		}
	}
}

// A pack clearance over the whole reach ring: hold at once, no read.
func TestRefusedHealApproachHoldsWhenEveryPointIsInAClearance(t *testing.T) {
	out, _, _ := healClearanceRun(t, 80) // a 40 yd clearance covers the ring
	if f, _ := out["healFallback"].(map[string]any); f == nil || f["reason"] != "no_clear_reach_hold" {
		t.Fatalf("want the hold reported with no clear spot: %+v", out["healFallback"])
	}
}

// Grommash, review of 932: a fallback command would finish the body's
// current task as superseded. Under a wait_for_pull hold, a clearance
// refusal for a patient just beyond reach sends nothing: the healer holds,
// and the hold stays current.
func TestRefusedHealApproachUnderAHoldSendsNothing(t *testing.T) {
	p, obs := healClearanceSetup(t, 60)
	tank := obs.Players[fallbackGUID(fallbackLeader)]
	tank.X = 55 // 45 yd: out of the 40 yd heal, inside reach + the hold's heal step
	obs.Healing.Patients[0].Distance = proto.Float64(45)
	obs.Targets[fallbackGUID(0xf130002cca000777)].X = 57
	waitTaskCommand(t, p, map[string]any{"task": "wait_for_pull", "id": "pull-1"})
	held := false
	for i := 0; i < 4; i++ {
		d := p.decide(observeSparseEncounter(t, p, obs))
		if a, _ := d.Output["action"].(map[string]any); a != nil && (a["capability"] == "ground_layers" || a["capability"] == "line_of_sight" || a["capability"] == "body_movement" || a["capability"] == "move_to") {
			t.Fatalf("want no fallback read or walk under the hold: %+v", d.Output)
		}
		task, _ := d.Output["task"].(map[string]any)
		if task == nil || task["id"] != "pull-1" {
			t.Fatalf("want the hold still current: %+v", d.Output["task"])
		}
		if f, _ := d.Output["healFallback"].(map[string]any); f != nil && f["reason"] == "hold_out_of_reach" {
			held = true
		}
	}
	if !held {
		t.Fatalf("want the fallback to report the hold")
	}
}
