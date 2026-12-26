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

// GOO-141: an INSTANCE distant pull with party health changes. The tank pulls
// an enemy far away while an ally is injured beside the healer. The healer
// must heal the nearby injured ally promptly, never chase the pulled enemy,
// and resume safe offense from where it stands once the party is stabilized
// and the enemy is reachable. Synthetic: one healer session, three
// observations of the same visit.
func TestHealerInstanceDistantPullHealsInjuredAllyThenResumesSafeOffense(t *testing.T) {
	p := newFallbackPolicyTest(t, "local encounter_intent={role='healer'}\n")

	// A distant enemy at enemyX yards (the damage rank reaches 30) and the
	// party roster; the leader's health sample drives the healing triage.
	withAlly := func(enemyX float64, health uint32) *actionsv1.EncounterObservationResponse {
		obs := distantFocusObservation(enemyX)
		// The observation's spellbook carries the learned heal rank, as the
		// production harness publishes learned contracts into out.Spells.
		obs.Spells["17"] = &actionsv1.EncounterSpell{Known: true, Ready: true, Available: true,
			Capability: "heal", MetadataKnown: true, Rank: 1, MaxRange: 40, Cost: 100, CastTimeMs: 2500}
		obs.Healing = &actionsv1.HealingOptionsResponse{
			SessionId: fallbackSession, HostOwned: true,
			Caster:   &actionsv1.HealingCaster{Guid: fallbackSelf, Ready: true, Mana: proto.Uint32(1000)},
			Patients: []*actionsv1.HealingPatient{{Guid: fallbackLeader, Health: health, MaxHealth: 3000, Distance: proto.Float64(10)}},
			Spells: []*actionsv1.HealingRank{{
				SpellId: 17, Rank: proto.Uint32(1), Cost: proto.Uint32(100), Amount: 500,
				CastMs: proto.Uint32(2500), Level: proto.Uint32(25),
				MinRange: proto.Float64(0), MaxRange: proto.Float64(40),
			}},
		}
		return obs
	}

	// The pull begins: the enemy is 60 yards away and the ally is nearly
	// full. The healer presses nothing at all — the opening observation's
	// actual action stays nil, never an approach_target chase — and no
	// damage hold is warranted yet.
	out := p.decide(p.observe(withAlly(60, 2950))).Output
	if out["action"] != nil {
		t.Fatalf("the healer pressed an action against the distant opening pull: %+v", out)
	}
	if out["healerOffenseHold"] != nil {
		t.Fatalf("a nearly full party already held the healer's offense: %+v", out)
	}
	if out["offenseApproach"] != "held_for_role" {
		t.Fatalf("the pulled enemy was not held from the healer's approach: %+v", out)
	}

	// The ally is injured and dropping while the enemy stays distant. The
	// healer must heal the ally promptly and hold new damage presses, never
	// chase the pulled enemy.
	out = p.decide(p.observe(withAlly(60, 2400))).Output
	action, _ := out["action"].(map[string]any)
	if action == nil || action["capability"] != "heal" ||
		action["targetGuid"] != fallbackGUID(fallbackLeader) || action["spellId"] != float64(17) {
		t.Fatalf("the injured ally did not receive timely healing: %+v", out)
	}
	if out["healerOffenseHold"] != "patient_dropping" {
		t.Fatalf("the dropping ally did not hold the healer's offense: %+v", out)
	}

	// The party is stabilized and the enemy is now reachable. The healer
	// resumes safe offense from where it stands — still never chasing.
	out = p.decide(p.observe(withAlly(20, 2950))).Output
	action, _ = out["action"].(map[string]any)
	if action == nil || action["capability"] != "offense" || action["spellId"] != float64(585) ||
		action["targetGuid"] != fallbackGUID(fallbackNPC) {
		t.Fatalf("the stabilized healer did not resume safe offense: %+v", out)
	}
	if out["healerOffenseHold"] != nil {
		t.Fatalf("the offense hold outlived the stabilized party: %+v", out)
	}
	if out["offenseApproach"] != "held_for_role" {
		t.Fatalf("the resumed offense was not reported held_for_role: %+v", out)
	}
}
