package world

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// selfControlAura adds one observed negative self aura of the given type
// (12 stun, 26 root, 7 fear). remainingMs 0 leaves the duration unknown.
func selfControlAura(obs *actionsv1.EncounterObservationResponse, spell, auraType, remainingMs uint32) {
	if obs.Support == nil {
		obs.Support = &actionsv1.EncounterSupport{}
	}
	aura := &actionsv1.ObservedAura{Slot: uint32(len(obs.Support.PlayerAuras) + 3), SpellId: spell, Negative: true, MetadataKnown: true, AuraTypes: []uint32{auraType}}
	if remainingMs > 0 {
		aura.DurationKnown, aura.RemainingMs = true, remainingMs
	}
	obs.Support.PlayerAuras = append(obs.Support.PlayerAuras, &actionsv1.PlayerAuras{TargetGuid: fallbackSelf, Auras: []*actionsv1.ObservedAura{aura}})
}

func learnedBreak(family uint32) *actionsv1.EncounterSpell {
	return &actionsv1.EncounterSpell{Known: true, MetadataKnown: true, FamilyId: family, Rank: 1, Available: true, Capability: "generic"}
}

// The warrior fixture as another class, with no warrior break learned.
func controlBreakClass(t *testing.T, classID uint32) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	p, obs := controlBreakWarrior(t)
	delete(obs.Spells, "18499")
	obs.Players[fallbackGUID(fallbackSelf)].ClassId = classID
	return p, obs
}

func TestRootedMageDoesNotIceBlockButBlinksIfLearned(t *testing.T) {
	p, obs := controlBreakClass(t, 8)
	obs.Spells["45438"] = learnedBreak(45438)
	selfControlAura(obs, 122, 26, 8000) // Frost Nova
	if out, a := peelAction(t, p, obs); a["spellId"] == float64(45438) {
		t.Fatal("rooted mage spent Ice Block", out)
	}
	// Low health does not make Ice Block answer a root either.
	self := obs.Players[fallbackGUID(fallbackSelf)]
	self.Health = 10
	if out, a := peelAction(t, p, obs); a["spellId"] == float64(45438) {
		t.Fatal("rooted mage at low health spent Ice Block", out)
	}
	self.Health = 100
	obs.Spells["1953"] = learnedBreak(1953)
	out, a := peelAction(t, p, obs)
	if a["capability"] != "cast_spell" || a["spellId"] != float64(1953) || a["controlBreak"] != true {
		t.Fatal("rooted mage did not Blink", out)
	}
}

func TestMageIceBlocksOnlyFearOrLongStun(t *testing.T) {
	for _, c := range []struct {
		name  string
		aura  func(*actionsv1.EncounterObservationResponse)
		block bool
	}{
		{"short_stun", func(o *actionsv1.EncounterObservationResponse) { selfControlAura(o, 853, 12, 2000) }, false},
		{"unmeasured_stun", func(o *actionsv1.EncounterObservationResponse) { selfControlAura(o, 853, 12, 0) }, false},
		{"long_stun", func(o *actionsv1.EncounterObservationResponse) { selfControlAura(o, 853, 12, 6000) }, true},
		{"fear", func(o *actionsv1.EncounterObservationResponse) { selfControlAura(o, 5782, 7, 0) }, true},
		{"server_held_body", controlLost, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, obs := controlBreakClass(t, 8)
			obs.Spells["45438"] = learnedBreak(45438)
			c.aura(obs)
			out, a := peelAction(t, p, obs)
			if got := a["spellId"] == float64(45438); got != c.block {
				t.Fatal("Ice Block choice, want", c.block, out)
			}
		})
	}
}

func TestShortStunnedPaladinDoesNotDivineShield(t *testing.T) {
	p, obs := controlBreakClass(t, 2)
	obs.Spells["642"] = learnedBreak(642)
	selfControlAura(obs, 853, 12, 2000) // Hammer of Justice, 2 s left
	if out, a := peelAction(t, p, obs); a["spellId"] == float64(642) {
		t.Fatal("short-stunned paladin spent Divine Shield", out)
	}
	// The same short stun at low health is the emergency the cooldown is for.
	obs.Players[fallbackGUID(fallbackSelf)].Health = 20
	out, a := peelAction(t, p, obs)
	if a["capability"] != "cast_spell" || a["spellId"] != float64(642) {
		t.Fatal("paladin at low health did not Divine Shield the stun", out)
	}
}

func TestFearedWarriorBerserkerRagesThroughSingleLuaPath(t *testing.T) {
	p, obs := controlBreakWarrior(t)
	// Only the native fear facts: no break options are reflected any more.
	obs.Support = &actionsv1.EncounterSupport{ControlRecovery: &actionsv1.ControlRecoveryObservation{FleeingKnown: true, Fleeing: true,
		FearAuras: []*actionsv1.ObservedAura{{Slot: 5, SpellId: 5782, Revision: 1, MetadataKnown: true, Negative: true}}}}
	out, a := peelAction(t, p, obs)
	if a["capability"] != "cast_spell" || a["spellId"] != float64(18499) || a["controlBreak"] != true || a["targetGuid"] != fallbackGUID(fallbackSelf) {
		t.Fatal("feared warrior did not Berserker Rage through class-registry control_break", out)
	}
}

func pvpTrinket(obs *actionsv1.EncounterObservationResponse, available bool) {
	if obs.Support == nil {
		obs.Support = &actionsv1.EncounterSupport{}
	}
	obs.Support.EquippedUseItems = []*actionsv1.EquippedUseItem{{Slot: 13, ItemGuid: 0x4000000000012345, Entry: 18854, SpellId: 42292, CooldownMs: 300000, CategoryCooldownMs: 300000, Available: available}}
}

func TestStunnedBodyWithoutClassBreakPressesPvPTrinket(t *testing.T) {
	p, obs := controlBreakWarrior(t)
	delete(obs.Spells, "18499")
	obs.Players[fallbackGUID(fallbackSelf)].RaceKnown, obs.Players[fallbackGUID(fallbackSelf)].RaceId = true, 4
	selfControlAura(obs, 853, 12, 2000)
	pvpTrinket(obs, true)
	out, a := peelAction(t, p, obs)
	if a["capability"] != "fear_break" || a["spellId"] != float64(42292) || a["itemGuid"] != fallbackGUID(0x4000000000012345) ||
		a["itemSlot"] != float64(13) || a["targetGuid"] != fallbackGUID(fallbackSelf) || a["controlBreak"] != true {
		t.Fatal("stunned body without a class break did not press its PvP trinket", out)
	}
	// A learned class break comes first.
	p, obs = controlBreakWarrior(t)
	selfControlAura(obs, 853, 12, 2000)
	pvpTrinket(obs, true)
	if out, a := peelAction(t, p, obs); a["spellId"] != float64(18499) {
		t.Fatal("trinket displaced the learned class break", out)
	}
	// An observed item cooldown: Lua does not press into it.
	p, obs = controlBreakWarrior(t)
	delete(obs.Spells, "18499")
	selfControlAura(obs, 853, 12, 2000)
	pvpTrinket(obs, false)
	if out, a := peelAction(t, p, obs); a["spellId"] == float64(42292) {
		t.Fatal("trinket pressed during its observed cooldown", out)
	}
}

// An instant self break needs no custody detour: it keeps priority over a
// held loot window close and over an interaction STOP/release.
func humanBreakObservation() *actionsv1.EncounterObservationResponse {
	obs := positionedHealObservation()
	self := obs.Players[fallbackGUID(fallbackSelf)]
	self.RaceKnown, self.RaceId = true, 1
	obs.Spells["59752"] = learnedBreak(59752)
	obs.Support = &actionsv1.EncounterSupport{ControlRecovery: &actionsv1.ControlRecoveryObservation{FleeingKnown: true, Fleeing: true,
		FearAuras: []*actionsv1.ObservedAura{{Slot: 5, SpellId: 7399, Revision: 1, MetadataKnown: true, Negative: true}}}}
	return obs
}

func TestControlBreakPrecedesHeldLootWindowCleanup(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "behaviors", "corpse-loot.lua"))
	if err != nil {
		t.Fatal(err)
	}
	source := "local encounter_corpse_loot=(function()\n" + string(raw) + "\nend)()\n" + readEncounterBundle(t)
	host, err := behavior.NewSessionWithOptions(context.Background(), fallbackSession, withClassModules(source), behavior.SessionOptions{ExecutionLimit: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	observer := &fallbackPolicyTest{t: t, host: host}
	obs := humanBreakObservation()
	obs.Interaction = &actionsv1.InteractionObservation{Owner: "loot", Token: "same-loot-token"}
	corpse := fallbackGUID(0xf130000001000001)
	loot := map[string]any{"sessionId": fallbackSession, "selfGuid": fallbackGUID(fallbackSelf), "self": map[string]any{"present": true, "aliveKnown": true, "alive": true},
		"actions": map[string]any{"interactionOwner": "loot"}, "state": map[string]any{"pendingCorpseGuid": corpse, "phase": "waiting_open"}, "operation": map[string]any{"corpseGuid": corpse, "requestId": "open", "openingTransportAttempted": true}}
	ls, err := host.Enqueue(behavior.Event{Kind: "corpse_loot_observation", Value: loot})
	if err != nil {
		t.Fatal(err)
	}
	d, err := host.Decide(context.Background(), map[string]any{"kind": "encounter", "observationSequence": observer.observe(obs), "observationSequences": map[string]any{"corpse_loot": fallbackGUID(ls)}})
	if err != nil {
		t.Fatal(err)
	}
	if a, _ := d.Output["action"].(map[string]any); a["spellId"] != float64(59752) || a["controlBreak"] != true {
		t.Fatal("loot close/STOP displaced the instant control break", d.Output)
	}
}

func TestControlBreakPrecedesTrainingHandoff(t *testing.T) {
	host, err := behavior.NewSessionWithOptions(context.Background(), fallbackSession, withClassModules(readEncounterBundle(t)), behavior.SessionOptions{ExecutionLimit: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	observer := &fallbackPolicyTest{t: t, host: host}
	obs := humanBreakObservation()
	obs.Interaction = &actionsv1.InteractionObservation{Owner: "training", Token: "unchanged-private-training-token"}
	addFallbackTarget(obs, fallbackNPC, fallbackSelf, 100)
	d, err := host.Decide(context.Background(), map[string]any{"kind": "encounter", "observationSequence": observer.observe(obs)})
	if err != nil {
		t.Fatal(err)
	}
	if a, _ := d.Output["action"].(map[string]any); a["spellId"] != float64(59752) || d.Output["interaction"] != nil {
		t.Fatal("combined policy replaced the self break with interaction STOP/release", d.Output)
	}
}
