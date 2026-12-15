package world

import (
	"context"
	"strings"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
)

const (
	warlockPet    = uint64(0xf14000045e000017)
	warlockHealer = uint64(5)
)

type warlockTest struct {
	*fallbackPolicyTest
	now int
}

// The real encounter bundle with the embedded warlock class module, a
// controllable clock and Joel's party shape: warrior tank leader 3, healer 5.
func warlockPolicy(t *testing.T, intent string) (*warlockTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	source := "local encounter_intent=" + intent + "\n" + readEncounterBundle(t)
	source = strings.Replace(source, "local function decide(frame)", "local function decide(frame)\nframe.clock={monotonicMs=frame.input.now or 100000,unixMs=frame.input.now or 100000}", 1)
	// A generous budget keeps these behavior checks independent of host load;
	// the production 50 ms budget is exercised by the shared bundle tests.
	h, err := behavior.NewSessionWithOptions(context.Background(), fallbackSession, withClassModules(source), behavior.SessionOptions{ExecutionLimit: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	obs := fallbackObservation()
	self := obs.Players["4"]
	self.ClassKnown, self.ClassId, self.PositionKnown, self.PowerKnown, self.PowerType, self.Power, self.MaxPower = true, 9, true, true, 0, 3000, 3000
	self.HealthKnown, self.Health, self.MaxHealth = true, 3000, 3000
	self.MovementKnown, self.CombatKnown, self.InCombat = true, true, true
	obs.Spells = map[string]*actionsv1.EncounterSpell{}
	tank := fallbackPlayer(fallbackLeader)
	tank.ClassKnown, tank.ClassId = true, 1
	obs.Players["3"] = tank
	obs.Players["5"] = fallbackPlayer(warlockHealer)
	obs.Party = &actionsv1.EncounterParty{Group: &partyv1.Group{Known: true, InGroup: true, GroupGuid: fallbackGroup, LeaderGuid: fallbackLeader,
		Members: []*partyv1.Member{{Guid: fallbackSelf, Self: true, Online: true}, {Guid: fallbackLeader, Online: true}, {Guid: warlockHealer, Online: true}}}}
	obs.Pet = &actionsv1.PetObservation{Supported: true}
	addFallbackTarget(obs, fallbackNPC, fallbackLeader, 90000)
	target := obs.Targets[fallbackGUID(fallbackNPC)]
	target.MaxHealth, target.X = 100000, 20
	return &warlockTest{fallbackPolicyTest: &fallbackPolicyTest{t: t, host: h}, now: 100000}, obs
}

func warlockRank(id, family, rank uint32, castMs uint32) *actionsv1.EncounterSpell {
	return &actionsv1.EncounterSpell{Known: true, MetadataKnown: true, FamilyId: family, Rank: rank, Ready: true, Available: true,
		Capability: "generic", PowerType: 0, Cost: 100, MaxRange: 36, CastTimeMs: castMs, GlobalCooldownMs: 1500}
}

func destructionSpells(obs *actionsv1.EncounterObservationResponse) {
	obs.Spells["11659"] = warlockRank(11659, 686, 7, 3000) // Shadow Bolt
	obs.Spells["11667"] = warlockRank(11667, 348, 6, 2000) // Immolate
	obs.Spells["17962"] = warlockRank(17962, 17962, 1, 0)  // Conflagrate
	obs.Spells["11671"] = warlockRank(11671, 172, 5, 0)    // Corruption (improved)
	obs.Spells["11721"] = warlockRank(11721, 1490, 2, 0)   // Curse of the Elements
	obs.Spells["11688"] = warlockRank(11688, 1454, 5, 0)   // Life Tap
	obs.Spells["18870"] = warlockRank(18870, 17877, 5, 0)  // Shadowburn
	obs.Spells["688"] = warlockRank(688, 688, 1, 10000)    // Summon Imp
	obs.Spells["712"] = warlockRank(712, 712, 1, 10000)    // Summon Succubus
	obs.Spells["11688"].Cost = 0
}

func (w *warlockTest) step(obs *actionsv1.EncounterObservationResponse, advanceMs int) map[string]any {
	w.t.Helper()
	w.now += advanceMs
	seq := w.observe(obs)
	d, err := w.host.Decide(context.Background(), map[string]any{"kind": "encounter", "observationSequence": seq, "now": w.now})
	if err != nil {
		w.t.Fatal(err)
	}
	a, _ := d.Output["action"].(map[string]any)
	return a
}

func expectCast(t *testing.T, a map[string]any, spell float64, target string) {
	t.Helper()
	if a["capability"] != "cast_spell" || a["spellId"] != spell || a["targetGuid"] != target {
		t.Fatalf("want cast %v on %s, got %+v", spell, target, a)
	}
}

func expectPet(t *testing.T, a map[string]any, kind string, value float64, target string) {
	t.Helper()
	if a["capability"] != "pet_action" || a["kind"] != kind || a["value"] != value || a["targetGuid"] != target || a["petGuid"] != fallbackGUID(warlockPet) {
		t.Fatalf("want pet %s %v on %s, got %+v", kind, value, target, a)
	}
}

func petBar(family uint32, spells ...*actionsv1.PetSpell) *actionsv1.PetObservation {
	return &actionsv1.PetObservation{Supported: true, Known: true, PetGuid: warlockPet, Family: family, ReactState: 1, CommandState: 1, Revision: 3, Spells: spells}
}

func TestWarlockDestructionRotationCurseDotsConflagrateFiller(t *testing.T) {
	w, obs := warlockPolicy(t, "{}")
	destructionSpells(obs)
	npc := fallbackGUID(fallbackNPC)
	target := obs.Targets[npc]
	// A long fight: Curse of the Elements first, then Immolate.
	expectCast(t, w.step(obs, 0), 11721, npc)
	expectCast(t, w.step(obs, 1600), 11667, npc)
	// Immolate on the target: Conflagrate consumes it, then Corruption.
	target.OwnDamageFamilies = []uint32{348}
	expectCast(t, w.step(obs, 2100), 17962, npc)
	obs.Spells["17962"].Ready = false
	expectCast(t, w.step(obs, 1600), 11671, npc)
	target.OwnDamageFamilies = []uint32{348, 172}
	expectCast(t, w.step(obs, 1600), 11659, npc)
	// Moving: only instants are pressed; the cast-time filler waits.
	obs.Players["4"].Moving = true
	target.OwnDamageFamilies = []uint32{348}
	expectCast(t, w.step(obs, 3100), 11671, npc)
	obs.Players["4"].Moving = false
	// Low mana with healthy warlock: Life Tap (self).
	obs.Players["4"].Power = 300
	expectCast(t, w.step(obs, 1600), 11688, fallbackGUID(fallbackSelf))
	obs.Players["4"].Power = 3000
	// Execute range: Shadowburn.
	target.Health = 15000
	expectCast(t, w.step(obs, 1600), 18870, npc)
	// A crowd-controlled (protected) target is never damaged by the warlock.
	target.Health, target.Protected = 90000, true
	if a := w.step(obs, 1600); a != nil && a["capability"] == "cast_spell" && a["targetGuid"] == npc {
		t.Fatalf("damaged a protected target %+v", a)
	}
}

func TestWarlockPetJoinsTankTargetOnceAndKeepsRotation(t *testing.T) {
	w, obs := warlockPolicy(t, "{}")
	destructionSpells(obs)
	obs.Pet = petBar(23, &actionsv1.PetSpell{SpellId: 11763, Autocast: true}, &actionsv1.PetSpell{SpellId: 11767})
	npc := fallbackGUID(fallbackNPC)
	expectPet(t, w.step(obs, 0), "command", 2, npc)
	// The command is not repeated every tick; the warlock casts meanwhile.
	expectCast(t, w.step(obs, 200), 11721, npc)
	// A new kill target: the pet is sent to it.
	addFallbackTarget(obs, fallbackNPC+1, fallbackLeader, 90000)
	delete(obs.Targets, npc)
	delete(obs.Engagement, npc)
	next := obs.Targets[fallbackGUID(fallbackNPC+1)]
	next.MaxHealth, next.X = 100000, 20
	expectPet(t, w.step(obs, 1600), "command", 2, fallbackGUID(fallbackNPC+1))
}

func TestWarlockSuccubusSeducesAHumanoidAddNotTheKillTarget(t *testing.T) {
	w, obs := warlockPolicy(t, "{}")
	destructionSpells(obs)
	obs.Pet = petBar(17, &actionsv1.PetSpell{SpellId: 11780, Autocast: true}, &actionsv1.PetSpell{SpellId: 6358})
	add := fallbackNPC + 1
	addFallbackTarget(obs, add, warlockHealer, 90000)
	obs.Targets[fallbackGUID(add)].MaxHealth, obs.Targets[fallbackGUID(add)].X, obs.Targets[fallbackGUID(add)].Entry = 100000, 10, 11450
	obs.Targets[fallbackGUID(fallbackNPC)].Entry = 11451
	obs.CreatureTemplates = map[string]*actionsv1.EncounterCreatureTemplate{
		"11450": {Entry: 11450, CreatureType: 7}, // humanoid
		"11451": {Entry: 11451, CreatureType: 3}, // demon
	}
	obs.ObservedOwnerFocus = fallbackNPC
	a := w.step(obs, 0)
	expectPet(t, a, "spell", 6358, fallbackGUID(add))
	// While the add is held (protected), Seduction is not recast on it.
	obs.Targets[fallbackGUID(add)].Protected = true
	a = w.step(obs, 2500)
	if a["kind"] == "spell" && a["value"] == float64(6358) {
		t.Fatalf("re-seduced a held target %+v", a)
	}
	// A non-humanoid add is never a Seduction candidate.
	obs.Targets[fallbackGUID(add)].Protected = false
	obs.CreatureTemplates["11450"].CreatureType = 3
	w2, obs2 := warlockPolicy(t, "{}")
	destructionSpells(obs2)
	obs2.Pet = obs.Pet
	addFallbackTarget(obs2, add, warlockHealer, 90000)
	obs2.CreatureTemplates = obs.CreatureTemplates
	obs2.Targets[fallbackGUID(add)].Entry = 11450
	obs2.ObservedOwnerFocus = fallbackNPC
	if a := w2.step(obs2, 0); a["kind"] == "spell" {
		t.Fatalf("seduced a demon %+v", a)
	}
}

func TestWarlockVoidwalkerPeelsAnAddOffTheHealer(t *testing.T) {
	w, obs := warlockPolicy(t, "{}")
	destructionSpells(obs)
	obs.Pet = petBar(16, &actionsv1.PetSpell{SpellId: 11775}, &actionsv1.PetSpell{SpellId: 19443})
	add := fallbackNPC + 1
	addFallbackTarget(obs, add, warlockHealer, 90000)
	obs.Targets[fallbackGUID(add)].X = 10
	obs.ObservedOwnerFocus = fallbackNPC
	expectPet(t, w.step(obs, 0), "command", 2, fallbackGUID(add))
	expectPet(t, w.step(obs, 200), "spell", 11775, fallbackGUID(add))
	// The warlock in danger: Sacrifice before anything else.
	obs.Players["4"].Health = 600
	expectPet(t, w.step(obs, 200), "spell", 19443, "0")
}

func TestWarlockFelhunterSpellLocksAnObservedCast(t *testing.T) {
	w, obs := warlockPolicy(t, "{}")
	destructionSpells(obs)
	obs.Pet = petBar(15, &actionsv1.PetSpell{SpellId: 19647})
	npc := fallbackGUID(fallbackNPC)
	w.step(obs, 0) // pet attack
	obs.Targets[npc].ActiveCast = nil
	if a := w.step(obs, 200); a["capability"] == "pet_action" {
		t.Fatalf("pressed a pet button with nothing to interrupt %+v", a)
	}
	obs.Targets[npc].ActiveCast = castOf(2000)
	expectPet(t, w.step(obs, 1600), "spell", 19647, npc)
	// Spell Lock's own cooldown memory: not pressed again for the next cast.
	if a := w.step(obs, 2000); a["capability"] == "pet_action" && a["value"] == float64(19647) {
		t.Fatalf("Spell Lock spammed %+v", a)
	}
}

func TestWarlockIdleKeepsTheRightDemonOutAndSafe(t *testing.T) {
	for _, tc := range []struct {
		name, intent string
		summon       float64
	}{
		{"destruction default is the imp", "{}", 688},
		{"intent asks for crowd control", "{petCrowdControl=true}", 712},
		{"explicit intent pet", "{pet='succubus'}", 712},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, obs := warlockPolicy(t, tc.intent)
			destructionSpells(obs)
			obs.Targets, obs.Engagement = map[string]*actionsv1.EncounterCreature{}, map[string]*actionsv1.EncounterEngagement{}
			obs.Players["4"].InCombat = false
			expectCast(t, w.step(obs, 0), tc.summon, fallbackGUID(fallbackSelf))
			// The 10-second summon is not pressed again while it settles.
			if a := w.step(obs, 2000); a["capability"] == "cast_spell" && a["spellId"] == tc.summon {
				t.Fatal("summon repeated while settling")
			}
		})
	}
	w, obs := warlockPolicy(t, "{}")
	destructionSpells(obs)
	obs.Targets, obs.Engagement = map[string]*actionsv1.EncounterCreature{}, map[string]*actionsv1.EncounterEngagement{}
	obs.Players["4"].InCombat = false
	// The right pet is out but aggressive: set defensive so it never pulls.
	obs.Pet = petBar(23, &actionsv1.PetSpell{SpellId: 4511, Autocast: true})
	obs.Pet.ReactState = 2
	expectPet(t, w.step(obs, 0), "reaction", 1, "0")
	obs.Pet.ReactState = 1
	// Phase Shift autocast would take the imp out of the fight: turn it off once.
	a := w.step(obs, 5000)
	expectPet(t, a, "autocast", 4511, "0")
	if a["enabled"] != false {
		t.Fatal(a)
	}
	if a := w.step(obs, 200); a["capability"] == "pet_action" {
		t.Fatalf("autocast toggle repeated on the same bar %+v", a)
	}
	// An older client without pet observations is never summoned for blindly.
	obs.Pet = nil
	if a := w.step(obs, 20000); a["capability"] == "cast_spell" && a["spellId"] == float64(688) {
		t.Fatal("summoned without a pet observation")
	}
}

func TestWarlockWithoutATankBringsTheVoidwalker(t *testing.T) {
	w, obs := warlockPolicy(t, "{}")
	destructionSpells(obs)
	obs.Spells["697"] = warlockRank(697, 697, 1, 10000)
	obs.Party = nil
	obs.Targets, obs.Engagement = map[string]*actionsv1.EncounterCreature{}, map[string]*actionsv1.EncounterEngagement{}
	obs.Players["4"].InCombat = false
	expectCast(t, w.step(obs, 0), 697, fallbackGUID(fallbackSelf))
}

func castOf(remaining uint32) *worldv1.CreatureCast {
	return &worldv1.CreatureCast{SpellId: 9672, RemainingMs: remaining, Revision: 1}
}

// A taught or freshly summoned Imp can arrive with every autocast off, as
// Nixwick's did in Dire Maul West: no Blood Pact for the party, no Firebolt.
func TestWarlockTurnsOnBloodPactAndFireboltWhenTheImpArrivesWithAutocastOff(t *testing.T) {
	w, obs := warlockPolicy(t, "{}")
	destructionSpells(obs)
	obs.Targets, obs.Engagement = map[string]*actionsv1.EncounterCreature{}, map[string]*actionsv1.EncounterEngagement{}
	obs.Players["4"].InCombat = false
	obs.Pet = petBar(23, &actionsv1.PetSpell{SpellId: 11762}, &actionsv1.PetSpell{SpellId: 11767}, &actionsv1.PetSpell{SpellId: 4511})
	a := w.step(obs, 0)
	expectPet(t, a, "autocast", 11767, "0")
	if a["enabled"] != true {
		t.Fatal(a)
	}
	// The next bar shows Blood Pact on; Firebolt is next.
	obs.Pet = petBar(23, &actionsv1.PetSpell{SpellId: 11762}, &actionsv1.PetSpell{SpellId: 11767, Autocast: true}, &actionsv1.PetSpell{SpellId: 4511})
	obs.Pet.Revision = 4
	a = w.step(obs, 5000)
	expectPet(t, a, "autocast", 11762, "0")
	if a["enabled"] != true {
		t.Fatal(a)
	}
	// Both on: nothing more is toggled.
	obs.Pet = petBar(23, &actionsv1.PetSpell{SpellId: 11762, Autocast: true}, &actionsv1.PetSpell{SpellId: 11767, Autocast: true}, &actionsv1.PetSpell{SpellId: 4511})
	obs.Pet.Revision = 5
	if a := w.step(obs, 10000); a["capability"] == "pet_action" && a["kind"] == "autocast" {
		t.Fatalf("toggled autocast with nothing to change %+v", a)
	}
}

// DMW run 3b, 15 Dec 2026, 07:09: Nixwick pressed Summon Imp as he started
// following, the realm refused it twice with SPELL_FAILED_MOVING (51), and
// those two refusals wrote the Imp off for the visit: he summoned the
// Felhunter and the party lost Blood Pact. A refusal for the caster's moment
// is retried; a refusal about the demon still counts toward giving up.
func TestWarlockRetriesTheImpAfterAMovingRefusal(t *testing.T) {
	w, obs := warlockPolicy(t, "{}")
	destructionSpells(obs)
	obs.Spells["691"] = warlockRank(691, 691, 1, 10000) // Summon Felhunter
	obs.Targets, obs.Engagement = map[string]*actionsv1.EncounterCreature{}, map[string]*actionsv1.EncounterEngagement{}
	obs.Players["4"].InCombat = false
	refuse := func(code float64) {
		t.Helper()
		w.now += 20000
		seq := w.observe(obs)
		d, err := w.host.Decide(context.Background(), map[string]any{"kind": "encounter", "observationSequence": seq, "now": w.now})
		if err != nil {
			t.Fatal(err)
		}
		a, _ := d.Output["action"].(map[string]any)
		expectCast(t, a, 688, fallbackGUID(fallbackSelf))
		id, err := w.host.ReserveAction(d)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id,
			Outcome: behavior.ActionFailed, Payload: map[string]any{"capability": "cast_spell", "spell_id": float64(688),
				"policy_request_id": d.Output["actionRequestId"], "server_failure_known": true, "server_failure": code}}}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 4; i++ {
		refuse(51) // Moving: never counts against the Imp.
	}
	refuse(12) // A refusal about the demon counts ...
	refuse(12) // ... and the second gives it up for this visit.
	w.now += 20000
	expectCast(t, w.step(obs, 0), 691, fallbackGUID(fallbackSelf))
	// An explicit owner choice is a fresh start for that demon.
	if _, err := w.host.Enqueue(behavior.Event{Kind: "command", Value: map[string]any{"warlockPet": "imp"}}); err != nil {
		t.Fatal(err)
	}
	expectCast(t, w.step(obs, 20000), 688, fallbackGUID(fallbackSelf))
}
