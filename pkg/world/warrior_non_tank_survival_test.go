package world

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"google.golang.org/protobuf/proto"
)

// Grukmar (Warsong Gulch 17 Dec) and any warrior that is not the tank pressed
// no survival move: the block ran for role=tank only. A non-tank warrior now
// answers observed health while enemies are on it, by learned spell.
func warriorSurvivalObs(t *testing.T, intent string, health uint32, attackers int) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	if attackers < 2 {
		p, obs := warriorPolicy(t, intent)
		obs.Players["4"].Health = health
		obs.Players["4"].Power = 0 // no rage for ordinary strikes
		return p, obs
	}
	// Two enemies on this body, a complete creature view (the area guard).
	p, obs := warriorPack(t, intent, attackers)
	for i := 0; i < attackers; i++ {
		obs.Targets[fallbackGUID(fallbackNPC+uint64(i))].AttackObservation = &actionsv1.EncounterAttackObservation{VictimKnown: true, VictimGuid: fallbackSelf}
	}
	obs.Players["4"].Health = health
	obs.Players["4"].Power = 0
	return p, obs
}
func survivalSpell(family uint32) *actionsv1.EncounterSpell {
	r := warriorRank(family, 1, 0)
	r.MaxRange = 5
	if family == 1160 || family == 5246 {
		r.MaxRange, r.MinRange = 0, 0
	}
	return r
}
func castFamily(out map[string]any) any {
	a, _ := out["action"].(map[string]any)
	if a == nil || a["capability"] != "cast_spell" {
		return nil
	}
	return a["spellId"]
}
func TestNonTankWarriorPressesLearnedSurvivalMoves(t *testing.T) {
	const dps = `{spec="leveling",role="damage"}`
	t.Run("victory rush when hurt", func(t *testing.T) {
		p, obs := warriorSurvivalObs(t, dps, 30, 1)
		obs.Spells["34428"] = survivalSpell(34428)
		if got := castFamily(p.decide(p.observe(obs)).Output); got != float64(34428) {
			t.Fatal("want Victory Rush", got)
		}
	})
	t.Run("demoralizing shout with two on it", func(t *testing.T) {
		p, obs := warriorSurvivalObs(t, dps, 80, 2)
		obs.Spells["1160"] = survivalSpell(1160)
		if got := castFamily(p.decide(p.observe(obs)).Output); got != float64(1160) {
			t.Fatal("want Demoralizing Shout", got)
		}
	})
	t.Run("intimidating shout badly hurt with two on it", func(t *testing.T) {
		p, obs := warriorSurvivalObs(t, dps, 30, 2)
		obs.Spells["5246"] = survivalSpell(5246)
		if got := castFamily(p.decide(p.observe(obs)).Output); got != float64(5246) {
			t.Fatal("want Intimidating Shout", got)
		}
	})
	t.Run("no fear on creatures with a living tank in the group", func(t *testing.T) {
		// warriorPack groups this body with the leader (3), a mage; make it a warrior.
		p, obs := warriorSurvivalObs(t, dps, 30, 2)
		obs.Players["3"].ClassId = 1
		obs.Spells["5246"] = survivalSpell(5246)
		if got := castFamily(p.decide(p.observe(obs)).Output); got == float64(5246) {
			t.Fatal("Intimidating Shout scattered creatures off a living tank", got)
		}
		p, obs = warriorSurvivalObs(t, `{spec="leveling",role="damage",tankGuid="3"}`, 30, 2)
		obs.Spells["5246"] = survivalSpell(5246)
		if got := castFamily(p.decide(p.observe(obs)).Output); got == float64(5246) {
			t.Fatal("Intimidating Shout with an explicit living tank", got)
		}
	})
	t.Run("fear with a dead tank", func(t *testing.T) {
		p, obs := warriorSurvivalObs(t, dps, 30, 2)
		obs.Players["3"].ClassId = 1
		obs.Players["3"].Alive = proto.Bool(false)
		obs.Spells["5246"] = survivalSpell(5246)
		if got := castFamily(p.decide(p.observe(obs)).Output); got != float64(5246) {
			t.Fatal("want Intimidating Shout once the tank is dead", got)
		}
	})
	t.Run("nothing while no enemy is on it", func(t *testing.T) {
		p, obs := warriorSurvivalObs(t, dps, 30, 1)
		obs.Engagement[fallbackGUID(fallbackNPC)].VictimGuid = 3
		obs.Targets[fallbackGUID(fallbackNPC)].AttackObservation = nil
		obs.Spells["34428"] = survivalSpell(34428)
		obs.Spells["5246"] = survivalSpell(5246)
		if got := castFamily(p.decide(p.observe(obs)).Output); got == float64(5246) {
			t.Fatal("a survival shout with no enemy on this body", got)
		}
	})
	t.Run("no fear at good health", func(t *testing.T) {
		p, obs := warriorSurvivalObs(t, dps, 90, 2)
		obs.Spells["5246"] = survivalSpell(5246)
		if got := castFamily(p.decide(p.observe(obs)).Output); got == float64(5246) {
			t.Fatal("Intimidating Shout at 90% health", got)
		}
	})
}

// The tank's choices are unchanged: every scenario decides the same with and
// without the non-tank block.
func TestTankWarriorChoicesUnchangedByNonTankSurvival(t *testing.T) {
	raw, err := os.ReadFile("../../behaviors/classes/warrior.lua")
	if err != nil {
		t.Fatal(err)
	}
	call := "local a=M.non_tank_survival(obs,self,focus,targets,current_pose,action,intent)"
	if !strings.Contains(string(raw), call) {
		t.Fatal("non-tank survival call not found")
	}
	without := strings.Replace(string(raw), call, "local a=nil", 1)
	families := []uint32{871, 12975, 34428, 1160, 5246, 23922, 6572, 2565, 6343, 2687, 78}
	for _, health := range []uint32{100, 50, 40, 25} {
		for _, attackers := range []int{1, 2} {
			name := fmt.Sprintf("health %d attackers %d", health, attackers)
			decide := func(source string) map[string]any {
				p := newFallbackPolicyTest(t, "local encounter_warrior=(function()\n"+source+"\nend)()\nlocal encounter_intent={spec='protection',role='tank'}\n")
				_, obs := warriorSurvivalObs(t, `{spec="protection",role="tank"}`, health, attackers)
				obs.Players["4"].Power = 1000
				warriorShield(t, p)
				for _, f := range families {
					obs.Spells[fmt.Sprint(f)] = survivalSpell(f)
				}
				out := p.decide(p.observe(obs)).Output
				return map[string]any{"action": out["action"], "phase": out["phase"]}
			}
			if a, b := decide(string(raw)), decide(without); !reflect.DeepEqual(a, b) {
				t.Fatalf("%s: tank decision changed\nwith:    %v\nwithout: %v", name, a, b)
			}
		}
	}
}

// Enemy players carry no threat table: with only players on this body a
// non-tank fears them even with a living tank in the group; one creature on
// it restores the tank rule.
func TestWarriorFearAllowedOnlyWithoutATankOrAgainstPlayers(t *testing.T) {
	host := urgencyModule(t, "classes/warrior.lua", `return {ok=module.fear_allowed(frame.input.obs,frame.input.intent)}`)
	obs := func(tankAlive bool, playersOnly bool) map[string]any {
		on := func(player bool) map[string]any {
			r := map[string]any{"alive": true, "attackObservation": map[string]any{"victimKnown": true, "victimGuid": "4"}}
			if player {
				r["player"] = true
			}
			return r
		}
		targets := map[string]any{"9": on(true), "10": on(playersOnly)}
		return map[string]any{"selfGuid": "4", "targets": targets,
			"party": map[string]any{"group": map[string]any{"known": true, "inGroup": true,
				"members": []any{map[string]any{"guid": "3", "online": true}, map[string]any{"guid": "4", "online": true}}}},
			"players": map[string]any{"3": map[string]any{"classKnown": true, "classId": 1, "alive": tankAlive}}}
	}
	for _, c := range []struct {
		tankAlive, playersOnly, want bool
	}{{true, false, false}, {true, true, true}, {false, false, true}} {
		out, err := host.Decide(context.Background(), map[string]any{"obs": obs(c.tankAlive, c.playersOnly), "intent": map[string]any{}})
		if err != nil {
			t.Fatal(err)
		}
		if out.Output["ok"] != c.want {
			t.Fatalf("tank alive=%v players only=%v: fear_allowed=%v, want %v", c.tankAlive, c.playersOnly, out.Output["ok"], c.want)
		}
	}
}
