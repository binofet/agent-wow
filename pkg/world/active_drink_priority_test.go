package world

import (
	"context"
	"os"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

func TestActiveDrinkDefersRoutineResurrectionButKeepsRealHelp(t *testing.T) {
	for _, mode := range []string{"resurrection", "buff", "owner moving", "renew", "heal", "combat", "fear break", "interrupt", "explicit spell", "explicit resurrection", "unknown receipt", "wrong aura caster", "stale inventory body", "visit changed", "lost lease", "mana restored", "aura ended", "reload"} {
		t.Run(mode, func(t *testing.T) {
			read := func(name string) string {
				b, e := os.ReadFile("../../behaviors/" + name)
				if e != nil {
					t.Fatal(e)
				}
				return string(b)
			}
			p := newFallbackPolicyTest(t, "local encounter_consumables=(function()\n"+read("consumables.lua")+"\nend)()\nlocal encounter_spell_invocation=(function()\n"+read("spell-invocation.lua")+"\nend)()\n")
			obs := standingHealObservation()
			self, owner := obs.Players["4"], obs.Players["3"]
			self.PowerKnown, self.Power, self.MaxPower = true, 20, 100
			self.PositionKnown, self.MovementKnown, self.CombatKnown = true, true, true
			self.HealthKnown, self.Health, self.MaxHealth = true, 100, 100
			owner.MovementKnown, owner.HealthKnown, owner.Health, owner.MaxHealth = true, true, 100, 100
			obs.Healing.Patients[0].Health = 100
			obs.Navigation = &actionsv1.NavigationObservation{OwnerGuid: 3, Following: true, MovementOwner: &actionsv1.MovementOwnerState{}}
			view, _ := consumablePolicyFixture()
			view["sessionId"], view["selfGuid"] = fallbackSession, "4"
			set := view["consumableContext"].(map[string]any)["selfAuras"].(map[string]any)
			set["targetGuid"] = "4"
			step := func() behavior.Decision {
				t.Helper()
				seq, e := p.host.Enqueue(behavior.Event{Kind: "inventory_observation", Value: view})
				if e != nil {
					t.Fatal(e)
				}
				d, e := p.host.Decide(context.Background(), map[string]any{"kind": "encounter", "observationSequence": p.observe(obs), "observationSequences": map[string]any{"inventory": fallbackGUID(seq)}})
				if e != nil {
					t.Fatal(e)
				}
				return d
			}
			action := func(d behavior.Decision) map[string]any { a, _ := d.Output["action"].(map[string]any); return a }
			d := step()
			a := action(d)
			if a["mode"] != "acquire" {
				t.Fatal("no original rest acquisition", d.Output)
			}
			holder := a["owner"].(string)
			settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "acquire", holder, "water-token")
			obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: holder, RemainingMs: 1900}
			d = step()
			a = action(d)
			if a["capability"] != "consume" {
				t.Fatal("no original item use", d.Output)
			}
			original := a["requestId"].(string)
			spell := a["spellId"].(float64)
			id, e := p.host.ReserveAction(d)
			if e != nil {
				t.Fatal(e)
			}
			_, e = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionSettledUnverified, Payload: map[string]any{"capability": "consume", "requestId": original, "reconciliationRequired": true}}})
			if e != nil {
				t.Fatal(e)
			}
			receipt := map[string]any{"requestId": original, "kind": "drink", "spellId": spell, "inventoryConfirmed": true, "auraObserved": true}
			view["lastConsumableUse"] = receipt
			set["auras"] = []any{map[string]any{"spellId": spell, "casterGuid": "4", "positive": true, "durationKnown": true, "remainingMs": 25800}}
			if d = step(); action(d) != nil {
				t.Fatal("healthy original drink was interrupted", d.Output)
			}
			// A physically retained dead-party option is routine, unlike current triage.
			dead := fallbackPlayer(9)
			dead.Alive = proto.Bool(false)
			obs.NearbyCreaturesComplete = true
			self.PositionRevision = 7
			dead.PositionKnown, dead.X = true, self.X+25
			obs.Players["9"] = dead
			obs.Party.Group.Members = append(obs.Party.Group.Members, &partyv1.Member{Guid: 9, Online: true})
			obs.Support = &actionsv1.EncounterSupport{Resurrections: []*actionsv1.ResurrectionOption{{PatientGuid: 9, CastTargetGuid: 9, SpellId: 2006, Ready: true, CanApproach: true, RangeYards: 30}}}
			switch mode {
			case "buff":
				obs.Support.Resurrections = nil
				self.Power = 60
				obs.Spells["1244"] = &actionsv1.EncounterSpell{Known: true, Ready: true, Available: true, MetadataKnown: true, Capability: "buff", TargetRule: "ally", FamilyId: 1243, Rank: 2, Cost: 1, MaxRange: 30}
			case "fear break":
				obs.Support.ControlRecovery = &actionsv1.ControlRecoveryObservation{FleeingKnown: true, Fleeing: true, FearAuras: []*actionsv1.ObservedAura{{Slot: 5, SpellId: 7399, Revision: 1, MetadataKnown: true, Negative: true}}}
				self.RaceKnown, self.RaceId = true, 1
				obs.Spells["59752"] = &actionsv1.EncounterSpell{Known: true, MetadataKnown: true, FamilyId: 59752, Rank: 1, Available: true, Capability: "generic"}
			case "interrupt":
				addFallbackTarget(obs, fallbackNPC, fallbackSelf, 100)
				obs.Support.Interrupts = []*actionsv1.InterruptOption{{TargetGuid: fallbackNPC, SpellId: 1766, CastRevision: 7, RemainingMs: 300, Healing: true, Ready: true, CanApproach: true}}
			case "explicit resurrection":
				if _, e := p.host.Enqueue(behavior.Event{Kind: "resurrection_request", Value: map[string]any{"targetGuid": "9"}}); e != nil {
					t.Fatal(e)
				}
			case "owner moving":
				owner.Moving = true
			case "renew":
				obs.Navigation.MovementOwner.RemainingMs = 500
			case "heal":
				obs.Healing.Patients[0].Health, owner.Health = 20, 20
			case "combat":
				addFallbackTarget(obs, fallbackNPC, fallbackSelf, 100)
			case "explicit spell":
				waitTaskCommand(t, p, map[string]any{"task": "cast_spell", "id": "owner-explicit", "spellId": float64(133), "targets": map[string]any{"mask": float64(2), "objectGuid": "3"}, "requirements": map[string]any{"stationary": false}})
			case "unknown receipt":
				receipt["inventoryConfirmed"], receipt["auraObserved"] = false, false
			case "wrong aura caster":
				set["auras"].([]any)[0].(map[string]any)["casterGuid"] = "3"
			case "stale inventory body":
				view["selfGuid"] = "7"
			case "visit changed":
				obs.VisitId = 2
			case "lost lease":
				obs.Navigation.MovementOwner.Owner = "foreign-current-owner"
			case "mana restored":
				self.Power = 100
			case "aura ended":
				set["auras"] = []any{}
			case "reload":
				if _, e := p.host.Reload(context.Background(), withClassModules(readEncounterWithDrink(t)+"\n-- preserve active drink"), p.host.Status().Revision); e != nil {
					t.Fatal(e)
				}
			}
			d = step()
			a = action(d)
			if a["capability"] == "approach_target" && a["targetGuid"] == "9" {
				if a["minRangeYards"] != 22.5 || a["requireLos"] != true {
					t.Fatal("resurrection lost the landing constraints", a)
				}
				obs.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: 9, VisitId: obs.VisitId,
					MinRangeYards: 22.5, RangeYards: 30, RequireLos: true, Phase: "in_position", Ready: true}
				d = step()
				a = action(d)
			}
			switch mode {
			case "resurrection", "buff", "owner moving", "reload":
				if a != nil || d.Output["followFormation"] != nil || d.Output["portalCatchup"] != nil || d.Output["consumable"].(map[string]any)["hold"] != true {
					t.Fatal("routine work interrupted confirmed active drink", d.Output)
				}
			case "renew":
				if a["capability"] != "movement_owner" || a["mode"] != "renew" || a["token"] != "water-token" {
					t.Fatal("drink could not renew its own finite lease", d.Output)
				}
			case "heal":
				if a["capability"] != "heal" {
					t.Fatal("drink blocked real triage", d.Output)
				}
			case "fear break":
				if a["spellId"] != float64(59752) || a["controlBreak"] != true {
					t.Fatal("drink blocked fear recovery", d.Output)
				}
			case "interrupt":
				if a["capability"] != "interrupt" {
					t.Fatal("drink blocked urgent interrupt", d.Output)
				}
			case "explicit resurrection":
				if a["capability"] != "resurrect" || a["targetGuid"] != "9" {
					t.Fatal("drink blocked explicit resurrection", d.Output)
				}
			case "explicit spell":
				if a["capability"] != "cast_spell" {
					t.Fatal("drink blocked direct owner spell", d.Output)
				}
			case "combat":
				if d.Output["consumable"].(map[string]any)["hold"] == true {
					t.Fatal("drink held through real engagement", d.Output)
				}
			case "unknown receipt", "wrong aura caster", "stale inventory body", "visit changed", "lost lease", "mana restored", "aura ended":
				if a["capability"] != "resurrect" {
					t.Fatal("drink priority fabricated active evidence or outlived its effect", d.Output)
				}
			}
			if mode == "unknown receipt" || mode == "reload" {
				saved, e := p.host.State(context.Background())
				if e != nil {
					t.Fatal(e)
				}
				memory := saved.Checkpoint["data"].(map[string]any)["consumables"].(map[string]any)["data"].(map[string]any)
				attempt := memory["attempt"].(map[string]any)
				if attempt["id"] != original || attempt["sent"] != true {
					t.Fatal("lost original entered item custody", memory)
				}
			}
			if a["capability"] == "consume" {
				t.Fatal("original item use replayed", d.Output)
			}
		})
	}
}

func readEncounterWithDrink(t *testing.T) string {
	t.Helper()
	read := func(n string) string {
		b, e := os.ReadFile("../../behaviors/" + n)
		if e != nil {
			t.Fatal(e)
		}
		return string(b)
	}
	return "local encounter_consumables=(function()\n" + read("consumables.lua") + "\nend)()\nlocal encounter_spell_invocation=(function()\n" + read("spell-invocation.lua") + "\nend)()\n" + readEncounterBundle(t)
}

func TestPriestDrinksBesideMovingLeader(t *testing.T) {
	const token = "nearby-drink-token"
	for _, mode := range []string{"recover", "leader leaves", "leader changes", "leader hurt", "combat", "unknown", "no water", "far", "inferred leader", "unknown health", "unknown motion", "foreign map", "foreign lease", "other class", "enough mana"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			src := withClassModules(readEncounterWithDrink(t))
			host, err := behavior.NewSession(ctx, fallbackSession, src)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(host.Close)
			p := &fallbackPolicyTest{t: t, host: host}
			obs := standingHealObservation()
			self, leader := obs.Players["4"], obs.Players["3"]
			self.ClassKnown, self.ClassId = true, 5
			self.PowerKnown, self.Power, self.MaxPower = true, 152, 4591
			self.MovementKnown, self.PositionKnown, self.CombatKnown = true, true, true
			self.HealthKnown, self.Health, self.MaxHealth = true, 2148, 2987
			leader.CombatKnown, leader.MovementKnown, leader.Moving, leader.PositionKnown = true, true, true, true
			leader.X, leader.Health, obs.Healing.Patients[0].Health = 6, 100, 100
			obs.Navigation = &actionsv1.NavigationObservation{Following: true, OwnerGuid: 3, MovementOwner: &actionsv1.MovementOwnerState{}}
			view, _ := consumablePolicyFixture()
			view["sessionId"], view["selfGuid"] = fallbackSession, "4"
			// Inventory's usable flag includes the item's required level. The
			// higher-ranked but unusable stack must never win.
			view["items"] = append(view["items"].([]any), map[string]any{
				"metadataKnown": true, "item": map[string]any{"itemGuid": "42", "entry": 60003, "stackCount": 10},
				"consumable": map[string]any{"usable": false, "spells": []any{
					map[string]any{"spellId": 432, "drinkSupported": true, "manaPerTick": 80},
				}},
			})
			auraSet := view["consumableContext"].(map[string]any)["selfAuras"].(map[string]any)
			auraSet["targetGuid"] = "4"
			switch mode {
			case "no water":
				view["items"], view["manaDrinkCount"] = []any{}, 0
			case "far":
				leader.X = 30
			case "inferred leader":
				leader.PositionInferred = true
			case "unknown health":
				leader.HealthKnown = false
			case "unknown motion":
				obs.Navigation.MotionUnconfirmed = true
			case "foreign map":
				leader.MapId = proto.Uint32(1)
			case "foreign lease":
				obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "other-task"}
			case "other class":
				self.ClassId = 8
			case "enough mana":
				self.Power = 4000
			}
			step := func() (behavior.Decision, map[string]any) {
				t.Helper()
				seq, err := host.Enqueue(behavior.Event{Kind: "inventory_observation", Value: view})
				if err != nil {
					t.Fatal(err)
				}
				d, err := host.Decide(ctx, map[string]any{"kind": "encounter", "observationSequence": p.observe(obs), "observationSequences": map[string]any{"inventory": fallbackGUID(seq)}})
				if err != nil {
					t.Fatal(err)
				}
				a, _ := d.Output["action"].(map[string]any)
				return d, a
			}
			d, a := step()
			switch mode {
			case "no water", "far", "inferred leader", "unknown health", "unknown motion", "foreign map", "foreign lease", "other class", "enough mana":
				if a["capability"] == "consume" || a["capability"] == "movement_owner" {
					t.Fatal("unexpected rest action", a)
				}
				return
			}
			if a["mode"] != "acquire" || a["leaseMs"] != float64(2000) {
				t.Fatalf("no finite drink lease, consumable=%v action=%v", d.Output["consumable"], a)
			}
			holder := a["owner"].(string)
			settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "acquire", holder, token)
			obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: holder, RemainingMs: 1900}
			view["consumableContext"].(map[string]any)["bodyReady"] = false
			d, a = step()
			if a != nil || d.Output["consumable"].(map[string]any)["phase"] != "awaiting_stationary_body" {
				t.Fatal("item entered before stationary body confirmation", a)
			}
			view["consumableContext"].(map[string]any)["bodyReady"] = true
			d, a = step()
			if a["capability"] != "consume" || a["spellId"] != float64(431) {
				t.Fatal("did not choose strongest usable owned water", a)
			}
			request := a["requestId"].(string)
			id, err := host.ReserveAction(d)
			if err != nil {
				t.Fatal(err)
			}
			outcome := behavior.ActionSettledUnverified
			if mode == "unknown" {
				outcome = behavior.ActionUnknown
			}
			_, err = host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: outcome, Payload: map[string]any{"capability": "consume", "requestId": request, "reconciliationRequired": true}}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = host.Reload(ctx, src+"\n-- same drink request", host.Status().Revision); err != nil {
				t.Fatal(err)
			}
			if mode == "unknown" {
				_, a = step()
				if a != nil || host.Status().Pending != 1 {
					t.Fatal("unknown item was repeated or lost", a, host.Status())
				}
				return
			}
			view["lastConsumableUse"] = map[string]any{"requestId": request, "kind": "drink", "spellId": 431, "inventoryConfirmed": true, "auraObserved": true}
			auraSet["auras"] = []any{map[string]any{"spellId": 431, "casterGuid": "4", "positive": true, "durationKnown": true, "remainingMs": 24000}}
			d, a = step()
			if a != nil || d.Output["consumable"].(map[string]any)["hold"] != true {
				t.Fatal("confirmed drink lost its finite hold", d.Output["consumable"], a)
			}
			switch mode {
			case "recover":
				self.Power = 4200 // back over the priest's recovery target, short of full
			case "leader leaves":
				leader.X, leader.Moving = 30, false
			case "leader changes":
				obs.Navigation.OwnerGuid = 9
			case "leader hurt":
				leader.Health, obs.Healing.Patients[0].Health = 20, 20
			case "combat":
				leader.InCombat = true
			}
			_, a = step()
			if mode == "leader hurt" {
				if a["capability"] != "heal" {
					t.Fatal("healing lost priority", a)
				}
			} else if a["mode"] != "release" || a["token"] != token || a["owner"] != holder {
				t.Fatal("expected exact movement custody to end", mode, a)
			}
		})
	}
}
