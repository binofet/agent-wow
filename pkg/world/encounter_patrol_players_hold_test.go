package world

import (
	"context"
	"testing"
)

// Live WSG 16 Dec 22:15: with enemy players admitted to targets
// (encounter-players, player=true), the patrol monitor set holdNewPull for
// every moving enemy player near the party, and patrol_response dropped each
// approach and attack on an unengaged target. Faelorn held Moonfire ready at
// 26 yd and pressed nothing. An enemy player never holds a new pull.
func TestAnEnemyPlayerNeverHoldsANewPull(t *testing.T) {
	in := patrolFacts()
	patrolNPC(in)["player"] = true
	if out := motionStep(t, in); out["monitor"].(map[string]any)["holdNewPull"] != false {
		t.Fatal("an enemy player with an unknown baseline held the pull", out["monitor"])
	}

	// The approaching roamer of TestPatrolContinuousMotion..., as a player
	// and then as a creature: only the creature holds the pull.
	for _, player := range []bool{true, false} {
		in := patrolFacts()
		obs := in["observation"].(map[string]any)
		targets := obs["targets"].(map[string]any)
		npc := patrolNPC(in)
		npc["x"], npc["trajectory"] = 20, nil
		if player {
			npc["player"] = true
		}
		in["engaged"] = map[string]any{"200": true}
		in["inCombat"], in["pending"], in["resting"] = true, true, true
		targets["200"] = map[string]any{"present": true, "alive": true, "engaged": true}
		obs["players"].(map[string]any)["4"].(map[string]any)["moving"] = true
		delete(targets, "100")
		motionStep(t, in)
		targets["100"] = npc
		in["nowMs"], in["sequence"] = 1100, "2"
		motionStep(t, in)
		in["nowMs"], in["sequence"] = 2100, "3"
		npc["x"], npc["positionRevision"] = 15, "2"
		m := motionStep(t, in)["monitor"].(map[string]any)
		if m["entities"].(map[string]any)["100"].(map[string]any)["direction"] != "approaching" {
			t.Fatal("the roamer should be measured approaching", player, m)
		}
		if hold := m["holdNewPull"] == true; hold == player {
			t.Fatalf("player=%v: holdNewPull=%v", player, m["holdNewPull"])
		}
	}
}

// An enemy player has no aggro radius: no creature clearance to route around.
func TestAnEnemyPlayerGetsNoCreatureClearance(t *testing.T) {
	host := urgencyModule(t, "movement-points.lua", `return {c=module.creature_clearances(frame.input.obs,{})}`)
	unit := func(player bool) map[string]any {
		u := map[string]any{"factionTemplateHostileToSelf": true, "present": true, "aliveKnown": true, "alive": true,
			"attackable": true, "positionKnown": true, "mapKnown": true, "mapId": 489, "levelKnown": true, "level": 19,
			"x": 20, "y": 0, "z": 0}
		if player {
			u["player"] = true
		}
		return u
	}
	obs := map[string]any{"selfGuid": "4", "mapId": 489,
		"players": map[string]any{"4": map[string]any{"present": true, "alive": true, "aliveKnown": true, "mapKnown": true,
			"mapId": 489, "levelKnown": true, "level": 19}},
		"targets": map[string]any{"100": unit(false), "900": unit(true)}}
	out, err := host.Decide(context.Background(), map[string]any{"obs": obs})
	if err != nil {
		t.Fatal(err)
	}
	c, _ := out.Output["c"].(map[string]any)
	if c["100"] == nil {
		t.Fatalf("the creature must keep its clearance: %v", out.Output)
	}
	if c["900"] != nil {
		t.Fatalf("the enemy player got a creature clearance: %v", c)
	}
}
