package world

import (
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
			SelectedTargetGuid: proto.Uint64(fallbackSelf), CombatKnown: true, InCombat: true,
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

	// The same body with its motion unconfirmed does not start one.
	q := newFallbackPolicyTest(t, intent)
	obs := observation()
	obs.Navigation = &actionsv1.NavigationObservation{MotionUnconfirmed: true}
	d = q.decide(q.observe(obs))
	if a, _ := d.Output["action"].(map[string]any); a["capability"] == "melee_start" {
		t.Fatalf("melee_start with motion unconfirmed: %+v", d.Output)
	}
}
