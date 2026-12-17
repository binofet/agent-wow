package world

import (
	"fmt"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
)

// Live, Dire Maul West 16 Dec 20:24: the tank pulled five and pressed only
// single-target threat (Taunt x3, Mocking Blow, Revenge, Heroic Strike,
// Sunder, Shield Slam). Two went to Arlen, the healer, on healing threat:
// 7213 damage in 10 s and she died. The tank's creature coverage was
// incomplete for the whole visit (a party pet's updates), which disabled
// every area choice; buddy-world now keeps coverage for a player's pet.
const aoeHealer = uint64(9)

// Five engaged: two on the tank, two on the healer (a priest on mana at
// 90%), one on the mage (the fallback leader, at 80%).
func warriorFiveOnTheParty(t *testing.T) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	p, obs := warriorPack(t, `{spec="protection",role="tank"}`, 5)
	obs.Party.Group.Members = append(obs.Party.Group.Members, &partyv1.Member{Guid: aoeHealer, Online: true})
	mage := obs.Players["3"]
	mage.HealthKnown, mage.Health, mage.MaxHealth = true, 2400, 3000
	priest := fallbackPlayer(aoeHealer)
	priest.ClassKnown, priest.ClassId, priest.PowerKnown, priest.PowerType = true, 5, true, 0
	priest.HealthKnown, priest.Health, priest.MaxHealth = true, 2700, 3000
	obs.Players[fallbackGUID(aoeHealer)] = priest
	for _, i := range []uint64{2, 3} {
		mob := obs.Targets[fallbackGUID(fallbackNPC+i)]
		mob.AttackObservation = &actionsv1.EncounterAttackObservation{VictimKnown: true, VictimGuid: aoeHealer, TargetKnown: true, TargetGuid: aoeHealer}
	}
	taunt := warriorRank(355, 1, 0)
	taunt.MaxRange, taunt.GlobalCooldownMs, taunt.CategoryCooldownMs = 30, 0, 8000
	obs.Spells["355"] = taunt
	for _, family := range []uint32{1161, 1160} {
		row := warriorRank(family, 1, 50)
		row.MaxRange = 0
		obs.Spells[fmt.Sprint(family)] = row
	}
	obs.Spells["7386"] = warriorRank(7386, 1, 150)
	obs.Players["4"].Power = 500
	return p, obs
}

func TestWarriorTankAnswersFiveWithHealerFirstTauntThenAreaThreat(t *testing.T) {
	p, obs := warriorFiveOnTheParty(t)
	onHealer := map[any]bool{fallbackGUID(fallbackNPC + 2): true, fallbackGUID(fallbackNPC + 3): true}
	out, a := peelAction(t, p, obs)
	if a["spellId"] != float64(355) || !onHealer[a["targetGuid"]] {
		t.Fatal("Taunt must go to an enemy on the healer first", out)
	}
	if out["focusGuid"] != fallbackGUID(fallbackNPC) {
		t.Fatal("the kill focus moved", out)
	}
	// Taunt cooling down, three still loose: Challenging Shout holds them all.
	obs.Spells["355"].Ready = false
	if out, a := peelAction(t, p, obs); a["spellId"] != float64(1161) || a["targetGuid"] != "4" {
		t.Fatal("with Taunt down and three loose, want Challenging Shout", out)
	}
	// Inside the shout's global cooldown: Cleave (off the GCD) dumps rage on two.
	obs.Spells["1161"].Ready = false
	if out, a := peelAction(t, p, obs); a["spellId"] != float64(11608) {
		t.Fatal("inside the global cooldown, want Cleave as the rage dump", out)
	}
	// Both taunts down and no global cooldown: Thunder Clap the five from
	// where the tank stands, then Demoralizing Shout.
	p, obs = warriorFiveOnTheParty(t)
	obs.Spells["355"].Ready, obs.Spells["1161"].Ready = false, false
	if out, a := peelAction(t, p, obs); a["spellId"] != float64(8205) || a["targetGuid"] != "4" {
		t.Fatal("with both taunts down, want Thunder Clap on the five", out)
	}
	p, obs = warriorFiveOnTheParty(t)
	obs.Spells["355"].Ready, obs.Spells["1161"].Ready, obs.Spells["8205"].Ready = false, false, false
	delete(obs.Spells, "11608")
	if out, a := peelAction(t, p, obs); a["spellId"] != float64(1160) || a["targetGuid"] != "4" {
		t.Fatal("with the clap cooling down, want Demoralizing Shout on the five", out)
	}
}

// A badly hurt ally still outranks the healer.
func TestWarriorTankPeelsBadlyHurtAllyBeforeHealer(t *testing.T) {
	p, obs := warriorFiveOnTheParty(t)
	obs.Players["3"].Health = 1200
	if out, a := peelAction(t, p, obs); a["spellId"] != float64(355) || a["targetGuid"] != fallbackGUID(fallbackNPC+4) {
		t.Fatal("Taunt must answer the badly hurt mage first", out)
	}
}

// Without complete creature coverage no area threat is chosen: an unseen
// creature could be pulled. This is what disabled it live.
func TestWarriorTankAreaThreatNeedsCompleteCreatureCoverage(t *testing.T) {
	p, obs := warriorFiveOnTheParty(t)
	obs.NearbyCreaturesComplete = false
	obs.Spells["355"].Ready = false
	if out, a := peelAction(t, p, obs); a["spellId"] == float64(1161) || a["spellId"] == float64(8205) || a["spellId"] == float64(1160) {
		t.Fatal("area threat chosen without complete creature coverage", out)
	}
}
