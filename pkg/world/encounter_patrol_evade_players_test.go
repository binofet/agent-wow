package world

import (
	"os"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
)

// Live WSG 16 Dec: patrol evasion booked every moving enemy player as a
// patrol and walked each body out of its "path", so both teams stepped away
// from each other and 27 minutes passed with no attack. An enemy player is
// fought, never avoided as a patrol or counted as standing aggro. (On the
// Lua before this fix the body steps away at y=34.)
func TestAnEnemyPlayerWalkingPastIsNotEvadedAsAPatrol(t *testing.T) {
	players, err := os.ReadFile("../../behaviors/encounter-players.lua")
	if err != nil {
		t.Fatal(err)
	}
	// The battleground bundle admits hostile players as targets (player=true).
	p, o := newRangedRoutePolicy(t, "local encounter_players=(function()\n"+string(players)+"\nend)()\n"), leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)].X = 110
	const enemy = 900
	e := fallbackPlayer(enemy)
	e.PositionKnown, e.MovementKnown = true, true
	e.X, e.Y, e.Z = 30, 70, 10
	e.LevelKnown, e.Level = true, 60
	o.HostilePlayers = map[string]*actionsv1.EncounterPlayer{fallbackGUID(enemy): e}
	for _, y := range append(patrolLoop(), 40, 30, 20) {
		e.X, e.Y = 30, y
		out := p.decide(observeSparseEncounter(t, p, o)).Output
		if task := taskStatus(t, out); task != nil && task["kind"] == "go_to" {
			t.Fatalf("an enemy player walking past at y=%v sent the body away: %+v", y, task)
		}
	}
}
