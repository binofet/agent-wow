package world

import (
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
)

// Live, Dire Maul West 14 Dec 17:26:46.9 to 17:26:54.9: the server held the
// tank's movement (SMSG_CLIENT_CONTROL_UPDATE allowMove=0) for 8 s, most
// likely a fear, while a loose enemy killed the mage. The shared class Lua
// presses a learned break when the control-lost observation shows.
func controlBreakWarrior(t *testing.T) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	p, obs := warriorPolicy(t, `{spec="protection",role="tank"}`)
	warriorShield(t, p)
	stance := warriorRank(71, 1, 0)
	stance.SelfAuraKnown, stance.SelfAuraActive, stance.GlobalCooldownMs = true, true, 0
	obs.Spells["71"] = stance
	berserker := warriorRank(2458, 1, 0)
	berserker.SelfAuraKnown, berserker.GlobalCooldownMs = true, 0
	obs.Spells["2458"] = berserker
	obs.Spells["7386"] = warriorRank(7386, 1, 150)
	rage := warriorRank(18499, 1, 0)
	// Native caster readiness is false while the server holds the body; the
	// learned row is still available (no cooldown, no stance requirement).
	rage.Ready, rage.MaxRange = false, 0
	obs.Spells["18499"] = rage
	return p, obs
}

func controlLost(obs *actionsv1.EncounterObservationResponse) {
	obs.Navigation = &actionsv1.NavigationObservation{Phase: "movement_control_with_server"}
	obs.Support = &actionsv1.EncounterSupport{ControlRecovery: &actionsv1.ControlRecoveryObservation{FleeingKnown: true, Fleeing: true}}
}

func TestFearedWarriorPressesBerserkerRageInDefensiveStance(t *testing.T) {
	for _, mode := range []string{"fleeing_and_control_lost", "control_lost_only", "fear_aura_only"} {
		t.Run(mode, func(t *testing.T) {
			p, obs := controlBreakWarrior(t)
			switch mode {
			case "fleeing_and_control_lost":
				controlLost(obs)
			case "control_lost_only":
				obs.Navigation = &actionsv1.NavigationObservation{Phase: "movement_control_with_server"}
			case "fear_aura_only":
				obs.Support = &actionsv1.EncounterSupport{PlayerAuras: []*actionsv1.PlayerAuras{{TargetGuid: fallbackSelf, Auras: []*actionsv1.ObservedAura{
					{Slot: 3, SpellId: 5782, Negative: true, MetadataKnown: true, AuraTypes: []uint32{7}}}}}}
			}
			out, a := peelAction(t, p, obs)
			if a["capability"] != "cast_spell" || a["spellId"] != float64(18499) || a["targetGuid"] != fallbackGUID(fallbackSelf) {
				t.Fatal("feared warrior did not press Berserker Rage", out)
			}
		})
	}
}

func TestWarriorWithoutControlLossKeepsRotation(t *testing.T) {
	p, obs := controlBreakWarrior(t)
	out, a := peelAction(t, p, obs)
	if a["spellId"] == float64(18499) || a["spellId"] == float64(2458) || a["spellId"] != float64(7386) {
		t.Fatal("no control loss: the normal rotation must continue unchanged", out)
	}
	// A positive stun-type aura (an own immunity effect) is not a loss of control.
	obs.Support = &actionsv1.EncounterSupport{PlayerAuras: []*actionsv1.PlayerAuras{{TargetGuid: fallbackSelf, Auras: []*actionsv1.ObservedAura{
		{Slot: 2, SpellId: 45438, Positive: true, MetadataKnown: true, AuraTypes: []uint32{12}}}}}}
	if out, a := peelAction(t, p, obs); a["spellId"] == float64(18499) {
		t.Fatal("own positive aura read as loss of control", out)
	}
}

func TestUndeadPressesWillOfTheForsakenWhenFeared(t *testing.T) {
	p, obs := controlBreakWarrior(t)
	delete(obs.Spells, "18499")
	self := obs.Players[fallbackGUID(fallbackSelf)]
	self.RaceKnown, self.RaceId = true, 5
	wotf := &actionsv1.EncounterSpell{Known: true, MetadataKnown: true, FamilyId: 7744, Rank: 1, Available: true, Capability: "generic", CooldownMs: 120000}
	obs.Spells["7744"] = wotf
	controlLost(obs)
	out, a := peelAction(t, p, obs)
	if a["capability"] != "cast_spell" || a["spellId"] != float64(7744) || a["targetGuid"] != fallbackGUID(fallbackSelf) {
		t.Fatal("feared undead did not press Will of the Forsaken", out)
	}
	// An unlearned racial is never pressed: a human warrior without the row.
	p, obs = controlBreakWarrior(t)
	delete(obs.Spells, "18499")
	obs.Players[fallbackGUID(fallbackSelf)].RaceKnown, obs.Players[fallbackGUID(fallbackSelf)].RaceId = true, 1
	controlLost(obs)
	if out, a := peelAction(t, p, obs); a["spellId"] == float64(59752) || a["spellId"] == float64(7744) {
		t.Fatal("pressed a break the body has not learned", out)
	}
}
