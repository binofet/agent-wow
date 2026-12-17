package world

import (
	"os"
	"path/filepath"
	"testing"

	"context"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"

	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// Live DMW 2026-12-16 04:22-04:30 (release cacd2f52): Arlen at (18.8, 828.7)
// pressed the same outer-band corpse approach 1,841 times while the host
// answered range_band_route_unavailable each time. An idle Highborne Summoner
// (NON_ATTACKABLE, unitFlags 0x2) stood at (42.9, 828.3) between him and the
// corpse at (73.7, 831.8). Three refusals per rung, then the next rung; after
// the last rung the healer names the blocker once and stops pressing.
func TestResurrectionApproachClimbsLadderOnRefusedRoutes(t *testing.T) {
	p := newFallbackPolicyTest(t, "")
	obs := supportResObservation()
	const corpse = uint64(0xf101000000000035)
	const summoner = uint64(0xf130002cca000234)
	obs.MapId = proto.Uint32(429)
	obs.NearbyCreaturesComplete = true
	option := obs.Support.Resurrections[0]
	option.Ready, option.CastTargetGuid = false, corpse
	own, patient := obs.Players[fallbackGUID(fallbackSelf)], obs.Players[fallbackGUID(fallbackLeader)]
	own.MapId, patient.MapId = proto.Uint32(429), proto.Uint32(429)
	own.PositionKnown, own.PositionRevision, own.MovementKnown, own.FactionTemplate = true, 7, true, 1
	own.X, own.Y, own.Z = 18.8, 828.7, -29.4
	own.LevelKnown, own.Level, patient.LevelKnown, patient.Level, patient.FactionTemplate = true, 60, true, 60, 1
	patient.PositionKnown, patient.X, patient.Y, patient.Z = true, 73.7, 831.8, -24.6
	addFallbackTarget(obs, summoner, 0, 1000)
	mob := obs.Targets[fallbackGUID(summoner)]
	mob.MapId = proto.Uint32(429)
	mob.X, mob.Y, mob.Z = 42.9, 828.3, -29.0
	mob.Attackable, mob.UnitFlagsKnown, mob.UnitFlags = false, true, 2
	mob.LevelKnown, mob.Level, mob.FactionTemplate, mob.FactionTemplateHostileToSelf = true, proto.Uint32(60), 90, proto.Bool(true)
	// A pullable hostile also reaches the corpse's range disc, a little
	// farther from it than the summoner. It is named first: the tank can
	// pull it, not the summoner.
	const guard = uint64(0xf130002cca000240)
	addFallbackTarget(obs, guard, 0, 1000)
	g := obs.Targets[fallbackGUID(guard)]
	g.MapId = proto.Uint32(429)
	g.X, g.Y, g.Z = 60, 860, -29.0
	g.LevelKnown, g.Level, g.FactionTemplate, g.FactionTemplateHostileToSelf = true, proto.Uint32(60), 90, proto.Bool(true)

	press := func() (map[string]any, behavior.Decision, map[string]any) {
		t.Helper()
		d := p.decide(p.observe(obs))
		a, _ := d.Output["action"].(map[string]any)
		l, _ := d.Output["resurrectionPosition"].(map[string]any)
		return a, d, l
	}
	refusals := []string{"range_band_route_unavailable", "positioning_route_unavailable", "creature_clearance_route_unavailable",
		"rear_route_blocked_by_creature_clearance"}
	sent := 0
	refuse := func(d behavior.Decision) {
		t.Helper()
		phase := refusals[sent%len(refusals)] // Each rung's refusal can carry any route phase.
		sent++
		id, err := p.host.ReserveAction(d)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id,
			Outcome: behavior.ActionNotDispatched, Payload: map[string]any{"capability": "approach_target", "target_guid": fallbackGUID(corpse),
				"phase": phase, "transport_written": false}}}); err != nil {
			t.Fatal(err)
		}
	}
	rung := func(n int, phase string, minRange any, avoidsSummoner bool) {
		t.Helper()
		for i := 0; i < 3; i++ {
			a, d, l := press()
			hazards, _ := a["clearanceTargetGuids"].([]any)
			avoided := false
			for _, h := range hazards {
				avoided = avoided || h == fallbackGUID(summoner)
			}
			if a["capability"] != "approach_target" || a["targetGuid"] != fallbackGUID(corpse) || a["minRangeYards"] != minRange ||
				avoided != avoidsSummoner || len(hazards) == 0 || l["phase"] != phase || l["rung"] != float64(n) {
				t.Fatalf("rung %d press %d: %v %v", n, i, a, l)
			}
			refuse(d)
		}
	}
	rung(1, "positioning_in_outer_band", 22.5, true)
	rung(2, "positioning_anywhere_in_range", nil, true)
	rung(3, "positioning_past_idle_non_attackable", nil, false)

	a, d, l := press()
	if a["capability"] != "send_party_message" || a["body"] != "rezblock|"+fallbackGUID(fallbackLeader)+"|"+fallbackGUID(guard) ||
		l["phase"] != "resurrection_blocked_by_hazard" {
		t.Fatalf("expected one published block naming the pullable guard: %v %v", a, l)
	}
	supportRetryReceipt(t, p.host, d, behavior.ActionConfirmed, "send_party_message", "")
	for i := 0; i < 5; i++ {
		if a, _, l := press(); a != nil && (a["capability"] == "approach_target" || a["capability"] == "send_party_message") ||
			l["phase"] != "resurrection_blocked_by_hazard" {
			t.Fatalf("blocked healer kept pressing: %v %v", a, l)
		}
	}
	// The tank pulls the guard away: the hazards change and the ladder restarts.
	g.X, g.Y = 140, 900
	if a, _, l := press(); a["capability"] != "approach_target" || a["minRangeYards"] != 22.5 || l["rung"] != float64(1) {
		t.Fatalf("a changed hazard set must restart at rung 1: %v %v", a, l)
	}
}

// An idle IMMUNE_TO_PC creature cannot start an attack on a player
// (Creature::CanStartAttack), so it is never a landing hazard. It is
// admitted again once it engages.
func TestResurrectionLandingIgnoresIdleImmuneToPlayerUnit(t *testing.T) {
	p := newFallbackPolicyTest(t, "")
	obs := supportResObservation()
	const corpse = uint64(0xf101000000000035)
	obs.NearbyCreaturesComplete = true
	option := obs.Support.Resurrections[0]
	option.Ready, option.CastTargetGuid = false, corpse
	own := obs.Players[fallbackGUID(fallbackSelf)]
	own.PositionKnown, own.PositionRevision, own.MovementKnown = true, 7, true
	addFallbackTarget(obs, fallbackNPC, 0, 1000)
	mob := obs.Targets[fallbackGUID(fallbackNPC)]
	mob.X, mob.UnitFlagsKnown, mob.UnitFlags, mob.FactionTemplateHostileToSelf = 3, true, 0x100, proto.Bool(true)
	d := p.decide(p.observe(obs))
	if a, _ := d.Output["action"].(map[string]any); a["capability"] != "approach_target" || a["clearanceTargetGuids"] != nil {
		t.Fatalf("idle immune-to-PC unit kept as hazard: %v", a)
	}
	mob.Engaged = true
	obs.Engagement[fallbackGUID(fallbackNPC)] = &actionsv1.EncounterEngagement{VictimGuid: fallbackLeader}
	d = p.decide(p.observe(obs))
	if a, _ := d.Output["action"].(map[string]any); a["capability"] != "approach_target" || len(a["clearanceTargetGuids"].([]any)) != 1 {
		t.Fatalf("engaged unit must be a hazard again: %v", a)
	}
}

// A host frame without a clock still ends a block: after blocked_retry_steps
// decisions the ladder starts again. A rezblock is republished only when the
// named blocker changes.
func TestResurrectionBlockExpiresBySteps(t *testing.T) {
	script, err := os.ReadFile(filepath.Join("..", "..", "behaviors", "support.lua"))
	if err != nil {
		t.Fatal(err)
	}
	source := "local support=(function()\n" + string(script) + "\nend)()\n" + `
support.resurrection_tuning.blocked_retry_steps=4
local movement={
  current_pose=function(p) if p and p.positionKnown then return {x=p.x or 0,y=p.y or 0,z=p.z or 0} end end,
  decide=function(obs,_,target,options)
    local a={capability="approach_target",targetGuid=target,minRangeYards=options.minRangeYards,clearanceTargetGuids=options.clearanceTargetGuids}
    return {action=a,ready=false} end,
  stop=function(obs,_,target) return {capability="stop_movement",targetGuid=target} end,
}
local observation
return {
  on_event=function(event) if event.kind=="encounter_observation" then observation=event.value end return support.on_event(event) end,
  decide=function(frame) if #frame.pending~=0 or not observation then return {} end
    local a,l=support.resurrect(observation,{pending=frame.pending},false,movement,nil)
    return {action=a,landing=l} end,
  export_state=support.export_state,import_state=support.import_state,
}`
	host, err := behavior.NewSession(context.Background(), fallbackSession, withClassModules(source))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p := &fallbackPolicyTest{t: t, host: host}
	obs := supportResObservation()
	const corpse = uint64(0xf101000000000035)
	const blocker = uint64(0xf130002cca000234)
	obs.NearbyCreaturesComplete = true
	option := obs.Support.Resurrections[0]
	option.Ready, option.CastTargetGuid = false, corpse
	own, patient := obs.Players[fallbackGUID(fallbackSelf)], obs.Players[fallbackGUID(fallbackLeader)]
	own.PositionKnown, own.PositionRevision, own.MovementKnown = true, 7, true
	patient.PositionKnown, patient.X = true, 50
	addFallbackTarget(obs, blocker, 0, 1000)
	obs.Targets[fallbackGUID(blocker)].X = 30
	press := func() (map[string]any, behavior.Decision, map[string]any) {
		d := p.decide(p.observe(obs))
		a, _ := d.Output["action"].(map[string]any)
		l, _ := d.Output["landing"].(map[string]any)
		return a, d, l
	}
	refuseAll := func() {
		t.Helper()
		for i := 0; i < 6; i++ {
			a, d, _ := press()
			if a["capability"] != "approach_target" {
				t.Fatalf("press %d: %v", i, a)
			}
			id, err := host.ReserveAction(d)
			if err != nil {
				t.Fatal(err)
			}
			host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id,
				Outcome: behavior.ActionNotDispatched, Payload: map[string]any{"capability": "approach_target", "target_guid": fallbackGUID(corpse),
					"phase": "positioning_route_unavailable", "transport_written": false}}})
		}
	}
	refuseAll()
	a, d, _ := press()
	if a["capability"] != "send_party_message" {
		t.Fatalf("expected rezblock: %v", a)
	}
	supportRetryReceipt(t, host, d, behavior.ActionConfirmed, "send_party_message", "")
	for i := 0; i < 3; i++ {
		if a, _, l := press(); a != nil || l["phase"] != "resurrection_blocked_by_hazard" {
			t.Fatalf("held step %d: %v %v", i, a, l)
		}
	}
	if a, _, l := press(); a["capability"] != "approach_target" || a["minRangeYards"] != 22.5 {
		t.Fatalf("clockless block must expire after blocked_retry_steps: %v %v", a, l)
	}
	// The same blocker again: no second rezblock.
	refuseAll()
	if a, _, l := press(); a != nil || l["phase"] != "resurrection_blocked_by_hazard" {
		t.Fatalf("same blocker republished: %v %v", a, l)
	}
}
