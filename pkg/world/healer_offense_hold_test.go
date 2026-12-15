package world

import (
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"google.golang.org/protobuf/proto"
)

// The tank pulled an enemy 60 yards away. The ranged damage rank reaches 30.
func distantFocusObservation(x float64) *actionsv1.EncounterObservationResponse {
	obs := fallbackObservation()
	obs.Party = &actionsv1.EncounterParty{Group: fallbackRoster(true)}
	obs.Players[fallbackGUID(fallbackLeader)] = fallbackPlayer(fallbackLeader)
	self := obs.Players[fallbackGUID(fallbackSelf)]
	self.PositionKnown, self.MovementKnown = true, true
	addFallbackTarget(obs, fallbackNPC, fallbackLeader, 900)
	obs.Targets[fallbackGUID(fallbackNPC)].X = float32(x)
	obs.Spells = map[string]*actionsv1.EncounterSpell{"585": {Known: true, Ready: true, Available: true, Capability: "offense",
		MetadataKnown: true, FamilyId: 585, Rank: 1, MaxRange: 30, Cost: 20, DirectDamage: 100, CastTimeMs: 1500}}
	return obs
}

func TestHealerDamagesFromWhereItStandsAndNeverChasesThePulledEnemy(t *testing.T) {
	other := newFallbackPolicyTest(t, "")
	out := other.decide(other.observe(distantFocusObservation(60))).Output
	if a, _ := out["action"].(map[string]any); a["capability"] != "approach_target" {
		t.Fatalf("non-healer control case should still approach to reach range: %+v", out)
	}

	p := newFallbackPolicyTest(t, "local encounter_intent={role='healer'}\n")
	out = p.decide(p.observe(distantFocusObservation(60))).Output
	if a, ok := out["action"].(map[string]any); ok && a["capability"] == "approach_target" {
		t.Fatalf("healer walked toward the pulled enemy: %+v", out)
	}
	if out["offenseApproach"] != "held_for_role" {
		t.Fatalf("healer hold not reported: %+v", out)
	}

	// An approach this body already started toward that enemy is stopped.
	obs := distantFocusObservation(60)
	obs.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: fallbackNPC, VisitId: 1, Phase: "approaching", RangeYards: 30, RequireLos: true}
	out = p.decide(p.observe(obs)).Output
	if a, _ := out["action"].(map[string]any); a["capability"] != "stop_movement" {
		t.Fatalf("healer kept its approach to the pulled enemy: %+v", out)
	}

	// In range, the healer still presses its damage rank from where it stands.
	out = p.decide(p.observe(distantFocusObservation(20))).Output
	if a, _ := out["action"].(map[string]any); a["capability"] != "offense" || a["spellId"] != float64(585) {
		t.Fatalf("healer did not damage an enemy already in range: %+v", out)
	}

	// Authored intent can opt a healer back in.
	q := newFallbackPolicyTest(t, "local encounter_intent={role='healer',offenseApproach=true}\n")
	out = q.decide(q.observe(distantFocusObservation(60))).Output
	if a, _ := out["action"].(map[string]any); a["capability"] != "approach_target" {
		t.Fatalf("explicit offenseApproach=true was ignored: %+v", out)
	}
}

// Dire Maul West, 14 Dec: the priest spent a cast on Shadow Word: Pain while
// the mage was losing ~650/s. Healing triage's own Lua evidence holds healer
// damage presses while an ally is below the standing threshold or dropping.
func TestHealerHoldsDamageWhileAnAllyIsDropping(t *testing.T) {
	withPatient := func(health uint32) *actionsv1.EncounterObservationResponse {
		obs := distantFocusObservation(20)
		obs.Healing = &actionsv1.HealingOptionsResponse{
			SessionId: fallbackSession, HostOwned: true,
			Caster:   &actionsv1.HealingCaster{Guid: fallbackSelf, Ready: true, Mana: proto.Uint32(1000)},
			Patients: []*actionsv1.HealingPatient{{Guid: fallbackLeader, Health: health, MaxHealth: 3000, Distance: proto.Float64(10)}},
		}
		return obs
	}
	stable := newFallbackPolicyTest(t, "local encounter_intent={role='healer'}\n")
	stable.decide(stable.observe(withPatient(2950)))
	out := stable.decide(stable.observe(withPatient(2950))).Output
	if a, _ := out["action"].(map[string]any); a["capability"] != "offense" || a["spellId"] != float64(585) || out["healerOffenseHold"] != nil {
		t.Fatalf("healer with a stable, nearly full party did not damage: %+v", out)
	}

	dropping := newFallbackPolicyTest(t, "local encounter_intent={role='healer'}\n")
	dropping.decide(dropping.observe(withPatient(2950)))
	out = dropping.decide(dropping.observe(withPatient(2700))).Output
	if a, ok := out["action"].(map[string]any); ok && a["capability"] == "offense" {
		t.Fatalf("healer pressed damage while an ally was dropping: %+v", out)
	}
	if out["healerOffenseHold"] != "patient_dropping" {
		t.Fatalf("healer offense hold not reported: %+v", out)
	}
}
