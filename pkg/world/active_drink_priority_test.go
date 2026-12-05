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
				obs.Support.ControlRecovery = &actionsv1.ControlRecoveryObservation{FleeingKnown: true, Fleeing: true, FearAuras: []*actionsv1.ObservedAura{{Slot: 5, SpellId: 7399, Revision: 1, MetadataKnown: true, Negative: true}}, Options: []*actionsv1.ControlBreakOption{{SpellId: 59752, Ready: true}}}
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
				if a["capability"] != "fear_break" {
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
