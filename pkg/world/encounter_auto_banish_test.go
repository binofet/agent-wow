package world

import (
	"context"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

func automaticBanish(t *testing.T) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse, uint64) {
	t.Helper()
	p, o := newFallbackPolicyTest(t, ""), rawEngagementObservation(fallbackLeader, 10)
	self := o.Players[fallbackGUID(fallbackSelf)]
	self.ClassKnown, self.ClassId, self.PositionKnown, self.MovementKnown = true, 9, true, true
	// The existing shared peel selector sees a currently pressured party member.
	o.Players[fallbackGUID(fallbackLeader)].Health = 500
	o.ObservedOwnerFocus = fallbackNPC
	o.Party.Group.Members = append(o.Party.Group.Members, &partyv1.Member{Guid: 5, Online: true, Roles: 2})
	o.Players["5"] = fallbackPlayer(5)
	o.Players["5"].SelectedTargetGuid = proto.Uint64(fallbackNPC)
	o.CreatureTemplates = map[string]*actionsv1.EncounterCreatureTemplate{"11319": {Entry: 11319, CreatureType: 4}}
	secondary := fallbackNPC + 1
	addAutomaticBanishTarget(o, secondary, 900)
	o.Spells = map[string]*actionsv1.EncounterSpell{"18647": {
		Known: true, Available: true, Ready: true, Capability: "generic", MetadataKnown: true,
		FamilyId: 710, Rank: 2, MaxRange: 30,
	}}
	p.decide(observeSparseEncounter(t, p, o))
	return p, o, secondary
}

func addAutomaticBanishTarget(o *actionsv1.EncounterObservationResponse, id uint64, health uint32) {
	addFallbackTarget(o, id, 0, health)
	n := o.Targets[fallbackGUID(id)]
	n.Entry, n.TemplateEntry, n.X = 11319, proto.Uint32(11319), 12
	n.AttackObservation = &actionsv1.EncounterAttackObservation{VictimKnown: true, VictimGuid: fallbackSelf, AgeMs: 10}
}

func optInBanish(t *testing.T, p *fallbackPolicyTest, id string) {
	t.Helper()
	waitTaskCommand(t, p, map[string]any{"task": "control", "id": id, "technique": "banish", "auto": true, "maintain": true})
}

func banishAction(d behavior.Decision) map[string]any {
	a, _ := d.Output["action"].(map[string]any)
	return a
}

func automaticBanishCast(t *testing.T, p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse, target uint64) behavior.Decision {
	t.Helper()
	o.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: target, VisitId: o.VisitId, RangeYards: 30, RequireLos: true, Ready: true, Phase: "in_position"}
	d := p.decide(observeSparseEncounter(t, p, o))
	a := banishAction(d)
	targets, _ := a["targets"].(map[string]any)
	if a["capability"] != "cast_spell" || a["spellId"] != float64(18647) || targets["mask"] != float64(2) || targets["objectGuid"] != fallbackGUID(target) || d.Output["focusGuid"] != fallbackGUID(fallbackNPC) {
		t.Fatal("automatic Banish did not use the existing generic secondary cast", d.Output)
	}
	return d
}

func noAutomaticBanish(t *testing.T, p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse, target uint64) behavior.Decision {
	t.Helper()
	d := p.decide(observeSparseEncounter(t, p, o))
	a := banishAction(d)
	if a["capability"] == "cast_spell" && a["spellId"] == float64(18647) || a["targetGuid"] == fallbackGUID(target) && (a["capability"] == "approach_target" || a["capability"] == "query_creature_template") {
		t.Fatal("automatic Banish selected an ineligible target or replayed custody", d.Output)
	}
	return d
}

func TestAutomaticBanishRequiresOptInAndCastsLearnedGenericRank(t *testing.T) {
	p, o, target := automaticBanish(t)
	noAutomaticBanish(t, p, o, target)
	optInBanish(t, p, "secondary-auto")
	d := p.decide(observeSparseEncounter(t, p, o))
	if a := banishAction(d); a["capability"] != "approach_target" || a["targetGuid"] != fallbackGUID(target) || a["rangeYards"] != float64(30) || d.Output["focusGuid"] != fallbackGUID(fallbackNPC) {
		t.Fatal("opt-in did not select the witnessed elemental secondary", d.Output)
	}
	automaticBanishCast(t, p, o, target)
}

func TestAutomaticBanishOnlySelectsWitnessedUnprotectedSecondaries(t *testing.T) {
	for _, mode := range []string{"wrong_type", "unknown_type", "selection_only", "foreign_victim", "protected", "owner_focus", "leader_selection", "tank_selection", "offline_tank_selection", "melee_focus", "dead", "unknown_group", "leader_missing", "wrong_class", "unknown_spell", "unavailable_spell"} {
		t.Run(mode, func(t *testing.T) {
			p, o, target := automaticBanish(t)
			optInBanish(t, p, "secondary-auto")
			n := o.Targets[fallbackGUID(target)]
			switch mode {
			case "wrong_type":
				o.CreatureTemplates["11319"].CreatureType = 7
			case "unknown_type":
				o.CreatureTemplates = nil
			case "selection_only":
				n.AttackObservation = &actionsv1.EncounterAttackObservation{TargetKnown: true, TargetGuid: fallbackSelf}
				n.UnitFlagsKnown, n.UnitFlags, n.Health = true, 0, n.MaxHealth
			case "foreign_victim":
				n.AttackObservation.VictimGuid = 99
				n.UnitFlagsKnown, n.UnitFlags, n.Health = true, 0, n.MaxHealth
			case "protected":
				n.Protected = true
			case "owner_focus":
				o.ObservedOwnerFocus = target
			case "leader_selection":
				o.Players[fallbackGUID(fallbackLeader)].SelectedTargetGuid = proto.Uint64(target)
			case "tank_selection":
				o.Players["5"].SelectedTargetGuid = proto.Uint64(target)
			case "offline_tank_selection":
				o.Players["5"].SelectedTargetGuid = proto.Uint64(target)
				o.Party.Group.Members[len(o.Party.Group.Members)-1].Online = false
			case "melee_focus":
				o.ActiveMeleeTargetGuid = target
			case "dead":
				n.Alive = proto.Bool(false)
			case "unknown_group":
				o.Party.Group.Known = false
			case "leader_missing":
				delete(o.Players, fallbackGUID(fallbackLeader))
			case "wrong_class":
				o.Players[fallbackGUID(fallbackSelf)].ClassId = 8
			case "unknown_spell":
				o.Spells["18647"].Known = false
			case "unavailable_spell":
				o.Spells["18647"].Ready, o.Spells["18647"].Available = false, false
			}
			noAutomaticBanish(t, p, o, target)
		})
	}
	// Both supported creature types use the same selector and cast path.
	p, o, target := automaticBanish(t)
	o.CreatureTemplates["11319"].CreatureType = 3
	optInBanish(t, p, "demon-auto")
	automaticBanishCast(t, p, o, target)
}

func TestAutomaticBanishWaitsForNewAddAndRetiresChangedScope(t *testing.T) {
	p, o, target := automaticBanish(t)
	n := o.Targets[fallbackGUID(target)]
	n.AttackObservation = &actionsv1.EncounterAttackObservation{TargetKnown: true, TargetGuid: fallbackSelf}
	n.UnitFlagsKnown, n.UnitFlags, n.Health = true, 0, n.MaxHealth
	optInBanish(t, p, "standing-auto")
	noAutomaticBanish(t, p, o, target)
	if _, err := p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)+"\n-- unbound automatic Banish"), p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	addAutomaticBanishTarget(o, target+1, 950)
	automaticBanishCast(t, p, o, target+1)
	for _, mode := range []string{"group", "leader", "visit", "body"} {
		t.Run(mode, func(t *testing.T) {
			p, o, target := automaticBanish(t)
			optInBanish(t, p, "scoped-auto")
			switch mode {
			case "group":
				o.Party.Group.GroupGuid++
			case "leader":
				o.Party.Group.LeaderGuid = 5
			case "visit":
				o.VisitId++
			case "body":
				o.SelfGuid = 5
			}
			noAutomaticBanish(t, p, o, target)
			o.SelfGuid, o.VisitId = fallbackSelf, 1
			o.Party.Group = fallbackRoster(true)
			o.Party.Group.Members = append(o.Party.Group.Members, &partyv1.Member{Guid: 5, Online: true, Roles: 2})
			noAutomaticBanish(t, p, o, target)
		})
	}
}

func TestAutomaticBanishUnknownAndAuraCustodySurviveReload(t *testing.T) {
	p, o, target := automaticBanish(t)
	optInBanish(t, p, "secondary-auto")
	d := automaticBanishCast(t, p, o, target)
	actionID, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	requestID := d.Output["actionRequestId"]
	settle := func(outcome behavior.ActionOutcome) {
		t.Helper()
		_, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: actionID, Outcome: outcome,
			Payload: map[string]any{"capability": "cast_spell", "policy_request_id": requestID, "spell_id": 18647, "target_guid": fallbackGUID(target)}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	settle(behavior.ActionUnknown)
	if _, err := p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)+"\n-- automatic Banish UNKNOWN"), p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	optInBanish(t, p, "secondary-auto")
	old := o.Targets[fallbackGUID(target)]
	delete(o.Targets, fallbackGUID(target))
	addAutomaticBanishTarget(o, target+1, 1000)
	noAutomaticBanish(t, p, o, target+1)
	settle(behavior.ActionSettledUnverified)
	out := noAutomaticBanish(t, p, o, target+1).Output
	if status, _ := out["controlStatus"].(map[string]any); status["targetGuid"] != fallbackGUID(target) {
		t.Fatal("unverified Banish lost its exact original target", out)
	}
	o.Targets[fallbackGUID(target)] = old
	old.VisibleAuras = &worldv1.VisibleCreatureAuras{Revision: 10, Slots: []*worldv1.VisibleCreatureAura{{Slot: 7, SpellId: 18647, CasterGuid: proto.Uint64(fallbackSelf), RemainingMs: proto.Uint32(24000), Negative: true}}}
	out = noAutomaticBanish(t, p, o, target+1).Output
	if status, _ := out["controlStatus"].(map[string]any); status["phase"] != "control_observed" {
		t.Fatal("actual Banish aura was not retained", out)
	}
	old.VisibleAuras = nil
	noAutomaticBanish(t, p, o, target+1)
	old.VisibleAuras = &worldv1.VisibleCreatureAuras{Revision: 11, ClearedSlots: []uint32{8}}
	noAutomaticBanish(t, p, o, target+1)
	old.VisibleAuras.ClearedSlots = []uint32{7}
	d = automaticBanishCast(t, p, o, target)
	if d.Output["actionRequestId"] == requestID {
		t.Fatal("fresh observed aura removal reused the old action", d.Output)
	}
}

func TestAutomaticBanishHonorsOwnedAuraWithoutLocalCast(t *testing.T) {
	p, o, target := automaticBanish(t)
	addAutomaticBanishTarget(o, target+1, 1000)
	o.Targets[fallbackGUID(target)].VisibleAuras = &worldv1.VisibleCreatureAuras{Revision: 10, Slots: []*worldv1.VisibleCreatureAura{{Slot: 7, SpellId: 18647, CasterGuid: proto.Uint64(fallbackSelf), RemainingMs: proto.Uint32(24000), Negative: true}}}
	optInBanish(t, p, "secondary-auto")
	noAutomaticBanish(t, p, o, target+1)
}

func TestAutomaticBanishRetainsReceivedOnlyCustodyThroughUnknownSnapshots(t *testing.T) {
	for _, mode := range []string{"missing_aura", "missing_target", "same_revision_clear", "older_clear", "unrelated_newer_clear"} {
		t.Run(mode, func(t *testing.T) {
			p, o, target := automaticBanish(t)
			addAutomaticBanishTarget(o, target+1, 1000)
			n := o.Targets[fallbackGUID(target)]
			n.VisibleAuras = &worldv1.VisibleCreatureAuras{Revision: 10, Slots: []*worldv1.VisibleCreatureAura{{Slot: 7, SpellId: 18647, CasterGuid: proto.Uint64(fallbackSelf), RemainingMs: proto.Uint32(24000), Negative: true}}}
			optInBanish(t, p, "secondary-auto")
			noAutomaticBanish(t, p, o, target+1)
			if _, err := p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)+"\n-- received-only Banish custody"), p.host.Status().Revision); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "missing_aura":
				n.VisibleAuras = nil
			case "missing_target":
				delete(o.Targets, fallbackGUID(target))
			case "same_revision_clear":
				n.VisibleAuras = &worldv1.VisibleCreatureAuras{Revision: 10, Complete: true}
			case "older_clear":
				n.VisibleAuras = &worldv1.VisibleCreatureAuras{Revision: 9, Complete: true}
			case "unrelated_newer_clear":
				n.VisibleAuras = &worldv1.VisibleCreatureAuras{Revision: 11, ClearedSlots: []uint32{8}}
			}
			noAutomaticBanish(t, p, o, target+1)
			view, err := p.host.State(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			commands := view.Checkpoint["data"].(map[string]any)["commands"].(map[string]any)["data"].(map[string]any)
			custody := commands["banishCast"].(map[string]any)
			if custody["observedOnly"] != true || custody["target"] != fallbackGUID(target) || custody["slot"] != float64(7) || custody["revision"] != "10" || custody["actionId"] != nil || custody["request"] != nil {
				t.Fatal("received aura became a cast or lost original custody", custody)
			}
			o.Targets[fallbackGUID(target)] = n
			n.VisibleAuras = &worldv1.VisibleCreatureAuras{Revision: 12, ClearedSlots: []uint32{7}}
			automaticBanishCast(t, p, o, target+1)
		})
	}
}

func TestAutomaticBanishReleasesOnlyPositivelyRetiredControl(t *testing.T) {
	for _, mode := range []string{"death_with_cached_aura", "observed_aura_clear_and_evade"} {
		t.Run(mode, func(t *testing.T) {
			p, o, target := automaticBanish(t)
			optInBanish(t, p, "secondary-auto")
			automaticBanishCast(t, p, o, target)
			n := o.Targets[fallbackGUID(target)]
			n.VisibleAuras = &worldv1.VisibleCreatureAuras{Revision: 10, Slots: []*worldv1.VisibleCreatureAura{{Slot: 7, SpellId: 18647, CasterGuid: proto.Uint64(fallbackSelf), RemainingMs: proto.Uint32(24000), Negative: true}}}
			noAutomaticBanish(t, p, o, target+1)
			if mode == "death_with_cached_aura" {
				n.Alive, n.Health = proto.Bool(false), 0
			} else {
				n.VisibleAuras = &worldv1.VisibleCreatureAuras{Revision: 11, ClearedSlots: []uint32{7}}
				n.AttackObservation = &actionsv1.EncounterAttackObservation{TargetKnown: true}
				n.UnitFlagsKnown, n.UnitFlags, n.Health = true, 0, n.MaxHealth
			}
			addAutomaticBanishTarget(o, target+1, 1000)
			automaticBanishCast(t, p, o, target+1)
		})
	}
}
