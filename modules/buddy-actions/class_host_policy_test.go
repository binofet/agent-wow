package buddyactions

import (
	"context"
	"github.com/agent-wow/agent-wow/behaviors"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"strings"
	"testing"
)

func TestClassHostPracticeProfilesUseAcceptedLuaAndKeepActiveScenario(t *testing.T) {
	for _, row := range []struct {
		class            uint32
		scenario, combat string
		power            uint32
	}{{4, "northshire", "melee", 3}, {5, "northshire", "caster", 0}, {8, "northshire", "caster", 0}, {9, "coldridge", "caster", 0}} {
		s, f, _, _, _ := newAreaTriggerFixture(t)
		useStarterSemanticPolicy(t, s)
		learnSpells(s, autoAttack, sinisterStrike, fireball, smite, shadowBolt)
		f.world.Self.ClassKnown = true
		f.world.Self.ClassId = row.class
		p := s.practiceClassProfileLocked(context.Background(), f.world)
		if !p.Available || p.Scenario != row.scenario || p.Combat != row.combat || p.PowerType != row.power {
			t.Fatal(row, p)
		}
	}
	s, f, _ := practiceRig(t, 8)
	original := `scenario="northshire",combat="caster",power_type=0`
	source := strings.Replace(behaviors.StarterSpellSource, original, `scenario="coldridge",combat="caster",power_type=0`, 1)
	if source == behaviors.StarterSpellSource {
		t.Fatal("fixture did not edit actual mage policy")
	}
	s.behavior = starterLuaRuntime(t, source)
	p := s.practiceClassProfileLocked(context.Background(), f.world)
	if !p.Available || p.Scenario != "northshire" {
		t.Fatal("new default reinterpreted accepted goal", p)
	}
	s.Tick(context.Background())
	if lastCast(f) != fireball {
		t.Fatal("accepted ordinary goal lost its actual Lua-selected cast", s.stateLocked(), f.packets)
	}
}

func TestClassHostPracticeMissingAuthoredHandlerHasNoEmbeddedFallback(t *testing.T) {
	s, f, _, _, _ := newAreaTriggerFixture(t)
	useStarterSemanticPolicy(t, s)
	f.world.Self.ClassKnown = true
	f.world.Self.ClassId = 8
	s.behavior = starterLuaRuntime(t, `return {decide=function(input) return {kind="wait",spellId=0} end}`)
	if p := s.practiceClassProfileLocked(context.Background(), f.world); p.Available {
		t.Fatal("missing authored adapter borrowed embedded class policy", p)
	}
	if len(f.packets) != 0 {
		t.Fatal("profile query wrote physical input")
	}
}

func TestClassHostProfileCannotRewriteAcceptedScenarioOrInventPower(t *testing.T) {
	for _, row := range []struct {
		name, result string
		available    bool
	}{
		{"changed_default", `{available=true,scenario="coldridge",combat="caster",powerType=0}`, true},
		{"explicit_zero", `{available=true,scenario="northshire",combat="caster",powerType=0}`, true},
		{"missing", `{available=true,scenario="northshire",combat="caster"}`, false},
		{"null", `{available=true,scenario="northshire",combat="caster"}`, false},
		{"wrong_type", `{available=true,scenario="northshire",combat="caster",powerType="0"}`, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, f, _ := practiceRig(t, 8)
			result := row.result
			// Exercise an explicit JSON null from the existing authenticated callback
			// shape separately from a missing member in a Lua table.
			if row.name == "null" {
				s.starterSpells.remote = func(context.Context, map[string]any) (bool, string, map[string]any, error) {
					return true, strings.Repeat("a", 64), map[string]any{"available": true, "scenario": "northshire", "combat": "caster", "powerType": nil}, nil
				}
			} else {
				source := `local stock=(function()` + behaviors.StarterSpellSource + ` end)() local decide=stock.decide stock.decide=function(input) if input.selection=="practice_profile" then return ` + result + ` end return decide(input) end return stock`
				s.behavior = starterLuaRuntime(t, source)
			}
			p := s.practiceClassProfileLocked(context.Background(), f.world)
			if p.Available != row.available || p.Available && (p.Scenario != "northshire" || p.PowerType != 0) {
				t.Fatal("profile changed task identity or invented missing power", p)
			}
			if row.available {
				s.Tick(context.Background())
				if !s.state.Practicing || s.practiceScenario != "northshire" || lastCast(f) != fireball {
					t.Fatal("current goal was reinterpreted by a default", s.stateLocked(), f.packets)
				}
			}
		})
	}
}

func TestClassHostMageLeafCanSelectOrdinaryMelee(t *testing.T) {
	s, f, _ := practiceRig(t, 8)
	source := behaviors.StarterSpellSource
	marker := `class_modules["mage"]=(function()`
	start := strings.Index(source, marker)
	if start < 0 {
		t.Fatal("canonical mage module missing")
	}
	end := strings.Index(source[start:], "\nend)()")
	if end < 0 {
		t.Fatal("canonical mage module unclosed")
	}
	end += start
	leaf := source[start:end]
	if strings.Count(leaf, `required_families={133}`) != 1 || strings.Count(leaf, `combat="caster"`) != 1 {
		t.Fatal("mage policy fixture anchors changed")
	}
	leaf = strings.Replace(leaf, `required_families={133}`, `required_families={6603}`, 1)
	leaf = strings.Replace(leaf, `combat="caster"`, `combat="melee"`, 1)
	at := strings.LastIndex(leaf, "\nreturn M")
	if at < 0 {
		t.Fatal("mage policy return missing")
	}
	leaf = leaf[:at] + "\nfunction M.weapon_choice() return {kind=\"melee\",spellId=0} end" + leaf[at:]
	source = source[:start] + leaf + source[end:]
	s.behavior = starterLuaRuntime(t, source)
	p := f.world.Self
	p.BaseAttackTimeKnown, p.BaseAttackTimeMs = true, 1600
	p.CombatReachKnown, p.CombatReach = true, 1.5
	p.Mainhand = &worldv1.EquippedWeapon{SlotKnown: true, ItemGuid: 0x4000000000000042, MetadataKnown: true, Entry: 2092, DurabilityKnown: true, Durability: 16, MaxDurability: 16}
	s.weapons[2092] = weaponProof{entry: 2092, class: 2, subclass: 15, inventory: 13, valid: true, damageKnown: true, damageMin: 20, damageMax: 30}
	learnSpells(s, autoAttack, fireball)
	c := f.world.NearbyCreatures[0]
	c.X, c.Y, c.Z = p.X+2, p.Y, p.Z
	profile := s.practiceClassProfileLocked(context.Background(), f.world)
	if !profile.Available || profile.Scenario != "northshire" || profile.Combat != "melee" || !s.weaponReady(p) {
		t.Fatal(profile, s.weaponReady(p))
	}
	s.Tick(context.Background())
	if got := countPackets(f, opcode.CMSGAttackswing); got != 1 {
		t.Fatalf("selected ordinary melee yielded %d swings; pulls=%d reason=%q phase=%q", got, s.state.PracticePulls, s.state.Reason, s.state.PracticePhase)
	}
}

func TestClassHostFinalProfileReadRevalidatesActualTargetBeforeSwing(t *testing.T) {
	run := func(changeAt int) (int, int) {
		s, f, _ := practiceRig(t, 4)
		runtime := s.starterSpells.runtime
		beforeSwing := 0
		s.starterSpells.remote = func(ctx context.Context, input map[string]any) (bool, string, map[string]any, error) {
			result, err := runtime.EvaluateContext(ctx, input)
			if input["selection"] == "practice_profile" && countPackets(f, opcode.CMSGAttackswing) == 0 {
				beforeSwing++
				if beforeSwing == changeAt {
					c := f.world.NearbyCreatures[0]
					c.AliveKnown, c.Alive, c.HealthKnown, c.Health = true, false, true, 0
				}
			}
			return true, runtime.Status().Revision, result, err
		}
		s.Tick(context.Background())
		return beforeSwing, countPackets(f, opcode.CMSGAttackswing)
	}
	last, original := run(0)
	if last == 0 || original != 1 {
		t.Fatal("original native attack did not write", last, original)
	}
	count, writes := run(last)
	if count < last || writes != 0 {
		t.Fatalf("known target death arrived during profile read %d of %d before START; %d physical swings", last, count, writes)
	}
}
