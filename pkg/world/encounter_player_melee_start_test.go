package world

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"google.golang.org/protobuf/proto"
)

// Live WSG 17 Dec 01:24-01:51 (release 21): both warriors, Grukmar and
// Tinkwyn, did 0 damage all match. Enemy players reach the session through
// encounter-players, but Go reports meleeReady for creature rows only, and the
// session presses melee_start only on meleeReady. A warrior at 0 rage has no
// instant strike to open with, so it chased and never swung. The player row
// now carries melee readiness from this body's own facts.
func TestAWarriorStartsASwingOnAnEnemyPlayerInReach(t *testing.T) {
	const enemy = uint64(9)
	players, err := os.ReadFile(filepath.Join("..", "..", "behaviors", "encounter-players.lua"))
	if err != nil {
		t.Fatal(err)
	}
	intent := "local encounter_players = (function()\n" + string(players) + "\nend)()\n"
	observation := func() *actionsv1.EncounterObservationResponse {
		obs := fallbackObservation()
		obs.Spells = map[string]*actionsv1.EncounterSpell{}
		obs.MeleeKnown = true
		obs.Players[fallbackGUID(fallbackSelf)].PositionKnown = true
		obs.HostilePlayers = map[string]*actionsv1.EncounterPlayer{fallbackGUID(enemy): {
			Guid: enemy, Present: true, MapKnown: true, MapId: proto.Uint32(0), AliveKnown: true, Alive: proto.Bool(true),
			PositionKnown: true, X: 2, HealthKnown: true, Health: 900, MaxHealth: 1000,
			SelectedTargetGuid: proto.Uint64(fallbackSelf), CombatKnown: true, InCombat: true, MeleeReady: true,
		}}
		obs.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: enemy, VisitId: 1, RangeYards: 3.5,
			RequireLos: true, Ready: true, Phase: "in_position"}
		return obs
	}
	p := newFallbackPolicyTest(t, intent)
	d := p.decide(p.observe(observation()))
	a, _ := d.Output["action"].(map[string]any)
	if a["capability"] != "melee_start" || a["targetGuid"] != fallbackGUID(enemy) {
		t.Fatalf("a warrior in reach of an attacking enemy player must start a swing: %+v", d.Output)
	}

	// Unconfirmed motion is not a veto (AGENTS.md, 6 Dec): the press is still
	// made and the realm, which admits a swing regardless of motion, decides.
	q := newFallbackPolicyTest(t, intent)
	obs := observation()
	obs.Navigation = &actionsv1.NavigationObservation{MotionUnconfirmed: true}
	d = q.decide(q.observe(obs))
	if a, _ := d.Output["action"].(map[string]any); a["capability"] != "melee_start" {
		t.Fatalf("melee_start withheld while motion unconfirmed: %+v", d.Output)
	}
}

// Gazlowe, review of 973: once Go reports meleeReady on a player row, its
// value wins over the one derived in Lua.
func TestAPlayerRowKeepsGoMeleeReadiness(t *testing.T) {
	host := urgencyModule(t, "encounter-players.lua", `local o=module.admit(frame.input.obs) return {a=o.targets["9"].meleeReady,b=o.targets["10"].meleeReady}`)
	enemy := func(goReady any) map[string]any {
		p := map[string]any{"present": true, "aliveKnown": true, "alive": true, "healthKnown": true, "health": 900}
		if goReady != nil {
			p["meleeReady"] = goReady
		}
		return p
	}
	obs := map[string]any{"selfGuid": "4", "meleeKnown": true,
		"hostilePlayers": map[string]any{"9": enemy(false), "10": enemy(nil)}}
	out, err := host.Decide(context.Background(), map[string]any{"obs": obs})
	if err != nil {
		t.Fatal(err)
	}
	if out.Output["a"] != false || out.Output["b"] != true {
		t.Fatalf("Go's false must win and a missing value is derived: %v", out.Output)
	}
}
