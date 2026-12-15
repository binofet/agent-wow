package world

import (
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
	"google.golang.org/protobuf/proto"
)

// Live, Dire Maul West 14 Dec 17:26:52: an Eldreth Seether meleed the mage
// for ~5 s and killed her while the tank kept to its own enemy. The tank's
// Lua peels an engaged enemy whose observed target is another party member.
const peelMage, peelAdd, peelThird = uint64(8), fallbackNPC + 1, fallbackNPC + 2

func warriorPeel(t *testing.T) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	p, obs := warriorPolicy(t, `{spec="protection",role="tank"}`)
	obs.Party = &actionsv1.EncounterParty{Group: fallbackRoster(true)}
	obs.Party.Group.Members = append(obs.Party.Group.Members, &partyv1.Member{Guid: peelMage, Online: true})
	obs.Players[fallbackGUID(fallbackLeader)] = fallbackPlayer(fallbackLeader)
	mage := fallbackPlayer(peelMage)
	mage.ClassKnown, mage.ClassId, mage.HealthKnown, mage.Health, mage.MaxHealth = true, 8, true, 2760, 2760
	obs.Players[fallbackGUID(peelMage)] = mage
	// Enemy A: the tank's kill target, on the tank.
	focus := obs.Targets[fallbackGUID(fallbackNPC)]
	focus.AttackObservation = &actionsv1.EncounterAttackObservation{VictimKnown: true, VictimGuid: fallbackSelf, TargetKnown: true, TargetGuid: fallbackSelf}
	// Enemy B: an engaged Seether on the mage.
	addFallbackTarget(obs, peelAdd, 0, 1000)
	add := obs.Targets[fallbackGUID(peelAdd)]
	add.Entry, add.X, add.Y = 11469, 3, 1
	add.AttackObservation = &actionsv1.EncounterAttackObservation{VictimKnown: true, VictimGuid: peelMage, TargetKnown: true, TargetGuid: peelMage}
	taunt := warriorRank(355, 1, 0)
	taunt.MaxRange, taunt.GlobalCooldownMs, taunt.CategoryCooldownMs = 30, 0, 8000
	obs.Spells["355"] = taunt
	obs.Spells["7386"] = warriorRank(7386, 1, 150)
	return p, obs
}

func peelAction(t *testing.T, p *fallbackPolicyTest, obs *actionsv1.EncounterObservationResponse) (map[string]any, map[string]any) {
	t.Helper()
	out := p.decide(p.observe(obs)).Output
	a, _ := out["action"].(map[string]any)
	return out, a
}

func TestWarriorTankTauntsEnemyTargetingMage(t *testing.T) {
	p, obs := warriorPeel(t)
	out, a := peelAction(t, p, obs)
	if out["focusGuid"] != fallbackGUID(fallbackNPC) {
		t.Fatal("kill focus changed", out)
	}
	if a["capability"] != "cast_spell" || a["spellId"] != float64(355) || a["targetGuid"] != fallbackGUID(peelAdd) ||
		a["targets"].(map[string]any)["objectGuid"] != fallbackGUID(peelAdd) {
		t.Fatal("tank on A did not Taunt B off the mage", out)
	}
}

// An engaged enemy that has switched its observed target to the mage is loose
// before its first swing on her lands; the stale witnessed victim is the tank.
func TestWarriorTankTauntsEngagedEnemyOnObservedTargetSwitch(t *testing.T) {
	p, obs := warriorPeel(t)
	add := obs.Targets[fallbackGUID(peelAdd)]
	add.AttackObservation = &actionsv1.EncounterAttackObservation{VictimKnown: true, VictimGuid: fallbackSelf, TargetKnown: true, TargetGuid: fallbackSelf}
	// First observation admits B on the tank. Press nothing that would start
	// a global cooldown, so the next decision is free to Taunt.
	sunder := obs.Spells["7386"]
	delete(obs.Spells, "7386")
	if _, a := peelAction(t, p, obs); a["spellId"] == float64(355) {
		t.Fatal("taunted an enemy already on the tank", a)
	}
	obs.Spells["7386"] = sunder
	add.AttackObservation = &actionsv1.EncounterAttackObservation{VictimKnown: true, VictimGuid: fallbackSelf, TargetKnown: true, TargetGuid: peelMage}
	if out, a := peelAction(t, p, obs); a["spellId"] != float64(355) || a["targetGuid"] != fallbackGUID(peelAdd) {
		t.Fatal("engaged enemy that switched its target to the mage was not taunted", out)
	}
}

func TestWarriorTankTauntsEnemyOnLowestHealthAlly(t *testing.T) {
	for _, squishy := range []bool{false, true} {
		warriorTauntsMostEndangeredAlly(t, squishy)
	}
}

func warriorTauntsMostEndangeredAlly(t *testing.T, squishy bool) {
	p, obs := warriorPeel(t)
	leader := obs.Players[fallbackGUID(fallbackLeader)]
	leader.HealthKnown, leader.Health, leader.MaxHealth = true, 4000, 4000
	mage := obs.Players[fallbackGUID(peelMage)]
	mage.Health = 900
	if squishy {
		// Equal health fractions: the squishier (lower maximum health) ally first.
		mage.Health = 2760
	}
	// The add on the healthy leader comes first in the kill order.
	add := obs.Targets[fallbackGUID(peelAdd)]
	add.AttackObservation = &actionsv1.EncounterAttackObservation{VictimKnown: true, VictimGuid: fallbackLeader, TargetKnown: true, TargetGuid: fallbackLeader}
	addFallbackTarget(obs, peelThird, 0, 1000)
	third := obs.Targets[fallbackGUID(peelThird)]
	third.X, third.Y = 4, -1
	third.AttackObservation = &actionsv1.EncounterAttackObservation{VictimKnown: true, VictimGuid: peelMage, TargetKnown: true, TargetGuid: peelMage}
	if out, a := peelAction(t, p, obs); a["spellId"] != float64(355) || a["targetGuid"] != fallbackGUID(peelThird) {
		t.Fatal("Taunt did not go to the enemy on the lowest-health or squishiest ally", squishy, out)
	}
}

func TestWarriorTankMockingBlowsLooseEnemyWhileTauntCoolsDown(t *testing.T) {
	p, obs := warriorPeel(t)
	obs.Spells["355"].Ready = false
	obs.Spells["694"] = warriorRank(694, 1, 100)
	out, a := peelAction(t, p, obs)
	if a["spellId"] != float64(694) || a["targetGuid"] != fallbackGUID(peelAdd) || out["focusGuid"] != fallbackGUID(fallbackNPC) {
		t.Fatal("tank did not Mocking Blow the enemy on the mage", out)
	}
}

func TestWarriorTankChallengingShoutsOneEnemyOnBadlyHurtAlly(t *testing.T) {
	for _, hurt := range []bool{false, true} {
		p, obs := warriorPeel(t)
		obs.Players["4"].MovementKnown = true
		obs.NearbyCreaturesComplete = true
		for _, guid := range []uint64{fallbackNPC, peelAdd} {
			obs.Targets[fallbackGUID(guid)].CombatReach = proto.Float32(1.5)
		}
		obs.Spells["355"].Ready = false
		obs.Spells["1161"] = warriorRank(1161, 1, 50)
		obs.Spells["1161"].MaxRange = 0
		if hurt {
			obs.Players[fallbackGUID(peelMage)].Health = 1000
		}
		out, a := peelAction(t, p, obs)
		if hurt && (a["spellId"] != float64(1161) || a["targetGuid"] != "4") || !hurt && a["spellId"] == float64(1161) {
			t.Fatal("Challenging Shout for one loose enemy must answer only a badly hurt ally", hurt, out)
		}
	}
}

func TestWarriorTankKeepsRotationWhenNothingIsLoose(t *testing.T) {
	p, obs := warriorPeel(t)
	add := obs.Targets[fallbackGUID(peelAdd)]
	add.AttackObservation = &actionsv1.EncounterAttackObservation{VictimKnown: true, VictimGuid: fallbackSelf, TargetKnown: true, TargetGuid: fallbackSelf}
	obs.Spells["694"] = warriorRank(694, 1, 100)
	out, a := peelAction(t, p, obs)
	if out["focusGuid"] != fallbackGUID(fallbackNPC) || out["tankThreatFocus"] != nil ||
		a["spellId"] != float64(7386) || a["targetGuid"] != fallbackGUID(fallbackNPC) {
		t.Fatal("with every enemy on the tank the normal rotation must continue on the kill target", out)
	}
}
