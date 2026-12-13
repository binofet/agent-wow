package world

import (
	"context"
	"errors"
	"os"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

func warriorPolicy(t *testing.T, intent string) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	raw, err := os.ReadFile("../../behaviors/classes/warrior.lua")
	if err != nil {
		t.Fatal(err)
	}
	p := newFallbackPolicyTest(t, "local encounter_warrior=(function()\n"+string(raw)+"\nend)()\nlocal encounter_intent="+intent+"\n")
	obs := fallbackObservation()
	self := obs.Players["4"]
	self.ClassKnown, self.ClassId, self.PositionKnown, self.PowerKnown, self.PowerType, self.Power, self.MaxPower = true, 1, true, true, 1, 1000, 1000
	self.HealthKnown, self.Health, self.MaxHealth = true, 100, 100
	obs.MeleeKnown = true
	obs.ActiveMeleeTargetGuid = fallbackNPC
	obs.Spells = map[string]*actionsv1.EncounterSpell{}
	addFallbackTarget(obs, fallbackNPC, fallbackSelf, 1000)
	target := obs.Targets[fallbackGUID(fallbackNPC)]
	target.X = 3
	target.MeleeReady = true
	return p, obs
}
func warriorRank(family, rank uint32, cost uint64) *actionsv1.EncounterSpell {
	return &actionsv1.EncounterSpell{Known: true, MetadataKnown: true, FamilyId: family, Rank: rank, Ready: true, Available: true, Capability: "generic", PowerType: 1, Cost: cost, MaxRange: 5, GlobalCooldownMs: 1500}
}
func warriorShield(t *testing.T, p *fallbackPolicyTest) {
	t.Helper()
	_, err := p.host.Enqueue(behavior.Event{Kind: "inventory_observation", Value: map[string]any{"sessionId": fallbackSession, "selfGuid": "4", "equipmentKnown": true,
		"equipment": []any{map[string]any{"slot": 16, "slotKnown": true, "metadataKnown": true, "entry": 100}}, "gearContext": map[string]any{"templates": map[string]any{"100": map[string]any{"available": true, "itemClass": 4, "subclass": 6}}}}})
	if err != nil {
		t.Fatal(err)
	}
}
func TestWarriorProtectionUsesKnownRankRageAndExistingJournalSoloOrParty(t *testing.T) {
	for _, group := range []bool{false, true} {
		t.Run(map[bool]string{false: "solo", true: "Arlen-led"}[group], func(t *testing.T) {
			p, obs := warriorPolicy(t, `{spec="protection",role="tank"}`)
			warriorShield(t, p)
			if group {
				obs.Party = &actionsv1.EncounterParty{Group: &partyv1.Group{Known: true, InGroup: true, GroupGuid: 7, LeaderGuid: 1, Members: []*partyv1.Member{{Guid: 1, Online: true}, {Guid: 4, Self: true, Online: true}}}}
			}
			obs.Spells["23922"] = warriorRank(23922, 1, 200)
			obs.Spells["25258"] = warriorRank(23922, 4, 200)
			d := p.decide(p.observe(obs))
			a, _ := d.Output["action"].(map[string]any)
			if a["capability"] != "cast_spell" || a["spellId"] != float64(25258) || a["targets"].(map[string]any)["objectGuid"] != fallbackGUID(fallbackNPC) {
				t.Fatal(d.Output)
			}
			if _, err := p.host.ReserveAction(d); err != nil {
				t.Fatal(err)
			}
			before := p.host.Status().Revision
			if _, err := p.host.Reload(context.Background(), withClassModules("local encounter_warrior=(function()\n"+func() string { b, _ := os.ReadFile("../../behaviors/classes/warrior.lua"); return string(b) }()+"\nend)()\nlocal encounter_intent={spec='protection',role='tank'}\n"+readEncounterBundle(t)), before); err != nil {
				t.Fatal(err)
			}
			out := p.decide(p.observe(obs)).Output
			if out["action"] != nil || p.host.Status().Pending != 1 {
				t.Fatal("pending/UNKNOWN cast replaced", out, p.host.Status())
			}
		})
	}
}
func TestWarriorSafetyRageShieldAndProtectedTarget(t *testing.T) {
	for _, mode := range []string{"rage", "shield", "protected", "unlearned", "not-ready", "other-class", "overflow", "outside-range", "not-facing"} {
		t.Run(mode, func(t *testing.T) {
			p, obs := warriorPolicy(t, `{spec="protection",role="tank"}`)
			if mode != "shield" {
				warriorShield(t, p)
			}
			obs.Spells["23922"] = warriorRank(23922, 1, 200)
			switch mode {
			case "rage":
				obs.Players["4"].Power = 199
			case "protected":
				obs.Targets[fallbackGUID(fallbackNPC)].Protected = true
			case "unlearned":
				obs.Spells["23922"].Known = false
			case "not-ready":
				obs.Spells["23922"].Ready = false
			case "other-class":
				obs.Players["4"].ClassId = 5
			case "overflow":
				obs.TargetProtectionOverflow = true
			case "outside-range":
				obs.Targets[fallbackGUID(fallbackNPC)].X = 20
			case "not-facing":
				obs.Players["4"].Orientation = 3.14159265
			}
			out := p.decide(p.observe(obs)).Output
			a, _ := out["action"].(map[string]any)
			if a["capability"] == "cast_spell" {
				t.Fatal(mode, out)
			}
		})
	}
}
func TestWarriorTauntRequiresExplicitTankRoleAndObservedTeammateVictim(t *testing.T) {
	for _, role := range []string{"tank", "damage"} {
		t.Run(role, func(t *testing.T) {
			p, obs := warriorPolicy(t, `{role="`+role+`"}`)
			obs.Spells["355"] = warriorRank(355, 1, 0)
			obs.Spells["355"].MaxRange = 30
			obs.Party = &actionsv1.EncounterParty{Group: &partyv1.Group{Known: true, InGroup: true, GroupGuid: 7, LeaderGuid: 1, Members: []*partyv1.Member{{Guid: 1, Online: true}, {Guid: 4, Self: true, Online: true}}}}
			obs.Players["1"] = fallbackPlayer(1)
			obs.Engagement[fallbackGUID(fallbackNPC)].VictimGuid = 1
			out := p.decide(p.observe(obs)).Output
			a, _ := out["action"].(map[string]any)
			if role == "tank" && a["spellId"] != float64(355) || role != "tank" && a["spellId"] == float64(355) {
				t.Fatal(out)
			}
		})
	}
}
func TestWarriorArmsAndFuryUseLearnedSpecializationWithoutAoE(t *testing.T) {
	for _, family := range []uint32{12294, 23881} {
		p, obs := warriorPolicy(t, `{}`)
		obs.Spells["40000"] = warriorRank(family, 1, 300)
		out := p.decide(p.observe(obs)).Output
		a, _ := out["action"].(map[string]any)
		if a["spellId"] != float64(40000) {
			t.Fatal(family, out)
		}
	}
}

func TestWarriorTauntsWitnessedSecondAttackerWithoutSwitchingKillTarget(t *testing.T) {
	const companion, attacker = uint64(8), fallbackNPC + 1
	for _, mode := range []string{"peel", "first_dead", "target_only", "conflicting_victim", "dead_teammate", "protected", "out_of_range", "prior_swing_needs_stop"} {
		t.Run(mode, func(t *testing.T) {
			p, obs := warriorPolicy(t, `{spec="protection",role="tank"}`)
			obs.Party = &actionsv1.EncounterParty{Group: fallbackRoster(true)}
			obs.Party.Group.Members = append(obs.Party.Group.Members, &partyv1.Member{Guid: companion, Online: true})
			obs.Players[fallbackGUID(companion)] = fallbackPlayer(companion)
			focus := obs.Targets[fallbackGUID(fallbackNPC)]
			focus.Entry, focus.Health, focus.MaxHealth = 11461, 907, 6891
			focus.AttackObservation = &actionsv1.EncounterAttackObservation{VictimKnown: true, VictimGuid: fallbackSelf, TargetKnown: true, TargetGuid: fallbackSelf}
			addFallbackTarget(obs, attacker, 0, 8613)
			second := obs.Targets[fallbackGUID(attacker)]
			second.Entry, second.MaxHealth, second.X = 11465, 8613, 12
			second.AttackObservation = &actionsv1.EncounterAttackObservation{VictimKnown: true, VictimGuid: companion, TargetKnown: true, TargetGuid: companion}
			taunt := warriorRank(355, 1, 0)
			taunt.MaxRange, taunt.GlobalCooldownMs, taunt.CategoryCooldownMs = 30, 0, 8000
			obs.Spells["355"] = taunt
			switch mode {
			case "first_dead":
				focus.Alive, focus.Health = proto.Bool(false), 0
			case "target_only":
				second.AttackObservation.VictimKnown = false
			case "conflicting_victim":
				second.AttackObservation.TargetGuid = fallbackSelf
			case "dead_teammate":
				obs.Players[fallbackGUID(companion)].Alive = proto.Bool(false)
			case "protected":
				second.Protected = true
			case "out_of_range":
				second.X = 31
			case "prior_swing_needs_stop":
				obs.ActiveMeleeTargetGuid = attacker
			}
			seq := p.observe(obs)
			d := p.decide(seq)
			action, _ := d.Output["action"].(map[string]any)
			if mode == "first_dead" {
				if d.Output["focusGuid"] != fallbackGUID(attacker) || action["capability"] != "melee_stop" || action["targetGuid"] != fallbackGUID(fallbackNPC) {
					t.Fatal("dead first target must yield its existing swing", d.Output)
				}
				id, err := p.host.ReserveAction(d)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: obs.SessionId, ActionID: id, Outcome: behavior.ActionConfirmed}}); err != nil {
					t.Fatal(err)
				}
				obs.ActiveMeleeTargetGuid = 0
				out := p.decide(p.observe(obs)).Output
				next, _ := out["action"].(map[string]any)
				if out["focusGuid"] != fallbackGUID(attacker) || next["spellId"] != float64(355) || next["targetGuid"] != fallbackGUID(attacker) {
					t.Fatal("surviving witnessed attacker did not take over", out)
				}
				return
			}
			if mode == "out_of_range" {
				// Joel: a tank rounds up an add it cannot taunt by walking to it.
				threat, _ := d.Output["tankThreatFocus"].(map[string]any)
				if d.Output["focusGuid"] != fallbackGUID(attacker) || threat["targetGuid"] != fallbackGUID(attacker) ||
					threat["killFocusGuid"] != fallbackGUID(fallbackNPC) || action["spellId"] == float64(355) {
					t.Fatal("tank did not go after the add loose on a teammate beyond Taunt range", d.Output)
				}
				return
			}
			if d.Output["focusGuid"] != fallbackGUID(fallbackNPC) {
				t.Fatal("kill focus changed", d.Output)
			}
			if mode != "peel" {
				if action["spellId"] == float64(355) || mode == "prior_swing_needs_stop" && action["capability"] != "melee_stop" {
					t.Fatal("unsafe Taunt or missing cleanup", mode, d.Output)
				}
				return
			}
			targets, _ := action["targets"].(map[string]any)
			if action["capability"] != "cast_spell" || action["spellId"] != float64(355) || action["targetGuid"] != fallbackGUID(attacker) ||
				targets["mask"] != float64(2) || targets["objectGuid"] != fallbackGUID(attacker) || action["observationSequence"] != seq ||
				action["sessionId"] != obs.SessionId || action["selfGuid"] != fallbackGUID(obs.SelfGuid) || action["visitId"] != fallbackGUID(obs.VisitId) {
				t.Fatalf("expected Taunt on the second attacker while keeping the first kill target: %+v", d.Output)
			}
			id, err := p.host.ReserveAction(d)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: obs.SessionId, ActionID: id, Outcome: behavior.ActionUnknown}}); err != nil {
				t.Fatal(err)
			}
			next := p.decide(p.observe(obs))
			approach, _ := next.Output["action"].(map[string]any)
			if approach["capability"] != "approach_target" || approach["targetGuid"] != fallbackGUID(fallbackNPC) || next.Output["focusGuid"] != fallbackGUID(fallbackNPC) {
				t.Fatal("UNKNOWN Taunt suppressed defense or replaced the kill target", next.Output)
			}
			wantUnknown := behavior.ActionReceipt{SessionID: obs.SessionId, ActionID: id, Outcome: behavior.ActionUnknown,
				Action: map[string]any{"capability": "cast_spell", "sessionId": obs.SessionId, "selfGuid": "4",
					"visitId": fallbackGUID(obs.VisitId), "targetGuid": fallbackGUID(attacker), "spellId": float64(355)}}
			assertUnchangedPolicyUnknown(t, p.host, wantUnknown)
			if _, err := p.host.ReserveAction(d); !errors.Is(err, behavior.ErrFenced) {
				t.Fatal("original Taunt decision could be replayed", err)
			}
			approachID, err := p.host.ReserveAction(next)
			if err != nil || approachID == id {
				t.Fatal("fresh defense did not get independent custody", approachID, err)
			}
			assertUnchangedPolicyUnknown(t, p.host, wantUnknown)
		})
	}
}

func TestWarriorBeginsOrdinarySwingBeforeSpendingRage(t *testing.T) {
	p, obs := warriorPolicy(t, `{spec="protection",role="tank"}`)
	warriorShield(t, p)
	obs.ActiveMeleeTargetGuid = 0
	obs.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: fallbackNPC, VisitId: 1, RangeYards: 3.5, RequireLos: true, Ready: true, Phase: "in_position"}
	obs.Spells["23922"] = warriorRank(23922, 1, 200)
	out := p.decide(p.observe(obs)).Output
	a, _ := out["action"].(map[string]any)
	if a["capability"] != "melee_start" || a["targetGuid"] != fallbackGUID(fallbackNPC) {
		t.Fatal(out)
	}
}

func TestActiveMeleeRechecksFacingAfterTargetCrossesBehind(t *testing.T) {
	p, obs := warriorPolicy(t, `{spec="protection",role="tank"}`)
	self := obs.Players[fallbackGUID(fallbackSelf)]
	target := obs.Targets[fallbackGUID(fallbackNPC)]
	self.Orientation = 2.25555
	target.X, target.Y = 0.8127, -0.0253
	obs.Spells["78"] = warriorRank(78, 1, 150)
	obs.TargetMovement = &actionsv1.TargetMovementState{
		TargetGuid: fallbackNPC, VisitId: obs.VisitId, RangeYards: 3.5, RequireLos: true, Ready: true, Phase: "in_position",
	}

	seq := p.observe(obs)
	turn := p.decide(seq)
	action, _ := turn.Output["action"].(map[string]any)
	if turn.Output["phase"] != "engaged_defense" || action["capability"] != "approach_target" ||
		action["sessionId"] != fallbackSession || action["selfGuid"] != fallbackGUID(fallbackSelf) ||
		action["visitId"] != fallbackGUID(obs.VisitId) || action["observationSequence"] != seq ||
		action["targetGuid"] != fallbackGUID(fallbackNPC) || action["requireLos"] != true {
		t.Fatalf("expected a turn toward the active melee target despite its old Ready receipt: %+v", turn.Output)
	}
	id, err := p.host.ReserveAction(turn)
	if err != nil {
		t.Fatal(err)
	}
	p.expectNoAction(p.observe(obs))
	receipt := func(outcome behavior.ActionOutcome) {
		t.Helper()
		_, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
			SessionID: fallbackSession, ActionID: id, Outcome: outcome,
		}})
		if err != nil {
			t.Fatal(err)
		}
	}
	receipt(behavior.ActionUnknown)
	self.Orientation = 6.2520647 // New own heading toward the same target.
	independentDecision := p.decide(p.observe(obs))
	independent := independentDecision.Output
	press, _ := independent["action"].(map[string]any)
	rows := p.host.Outstanding()
	if press["capability"] != "cast_spell" || press["spellId"] != float64(78) || press["targetGuid"] != fallbackGUID(fallbackNPC) ||
		len(rows) != 1 || rows[0].ActionID != id || rows[0].Outcome != behavior.ActionUnknown {
		t.Fatal("current facing did not permit a distinct strike beside retained turn UNKNOWN", independent, rows)
	}
	pressID, err := p.host.ReserveAction(independentDecision)
	if err != nil {
		t.Fatal(err)
	}
	receipt(behavior.ActionSettledUnverified)
	out := p.decide(p.observe(obs)).Output
	rows = p.host.Outstanding()
	if out["action"] != nil || len(rows) != 1 || rows[0].ActionID != pressID || rows[0].Outcome != behavior.ActionReserved {
		t.Fatal("settling the old turn repeated or erased the distinct entered strike", out, rows)
	}
}

func TestWarriorShieldBlockUsesImplicitSelfOnlyUnderObservedPressure(t *testing.T) {
	p, obs := warriorPolicy(t, `{spec="protection",role="tank"}`)
	warriorShield(t, p)
	obs.Players["4"].Health = 40
	obs.Spells["2565"] = warriorRank(2565, 1, 0)
	out := p.decide(p.observe(obs)).Output
	a, _ := out["action"].(map[string]any)
	targets, _ := a["targets"].(map[string]any)
	if a["spellId"] != float64(2565) || len(targets) != 0 || a["targetGuid"] != "4" {
		t.Fatal(out)
	}
}

func warriorPack(t *testing.T, intent string, size int) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	p, obs := warriorPolicy(t, intent)
	obs.Players["4"].MovementKnown = true
	obs.NearbyCreaturesComplete = true
	obs.Party = &actionsv1.EncounterParty{Group: fallbackRoster(true)}
	obs.Players["3"] = fallbackPlayer(fallbackLeader)
	obs.Players["3"].ClassKnown, obs.Players["3"].ClassId = true, 8
	for i := 0; i < size; i++ {
		guid := fallbackNPC + uint64(i)
		addFallbackTarget(obs, guid, 0, uint32(650+i*20))
		mob := obs.Targets[fallbackGUID(guid)]
		victim := fallbackSelf
		if i == size-1 && size > 1 {
			victim = fallbackLeader
		}
		mob.AttackObservation = &actionsv1.EncounterAttackObservation{VictimKnown: true, VictimGuid: victim}
		mob.X, mob.Y, mob.CombatReach = 3, float32(i%3), proto.Float32(1.5)
	}
	obs.Spells["8205"] = warriorRank(6343, 4, 200)
	obs.Spells["8205"].MaxRange, obs.Spells["8205"].CategoryCooldownMs = 0, 6000
	obs.Spells["11608"] = warriorRank(845, 3, 200)
	obs.Spells["11608"].GlobalCooldownMs = 0
	return p, obs
}

func TestWarriorTankChoosesClapAndCleaveWithSeparateReceipts(t *testing.T) {
	// A compact pack includes an attacker on the mage. Observed attack relations
	// admit each creature independently; a cast receipt never supplies them.
	p, obs := warriorPack(t, `{spec="protection",role="tank"}`, 6)
	obs.Spells["6343"] = warriorRank(6343, 1, 200)
	obs.Spells["845"] = warriorRank(845, 1, 200)
	obs.Spells["845"].GlobalCooldownMs = 0
	obs.Spells["7386"] = warriorRank(7386, 1, 150)
	first := p.decide(p.observe(obs))
	clap, _ := first.Output["action"].(map[string]any)
	targets, _ := clap["targets"].(map[string]any)
	if clap["capability"] != "cast_spell" || clap["spellId"] != float64(8205) || clap["targetGuid"] != "4" || len(targets) != 0 {
		t.Fatal("expected highest learned caster-centered Thunder Clap", first.Output)
	}
	reserve := func(d behavior.Decision) uint64 {
		t.Helper()
		id, err := p.host.ReserveAction(d)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	receipt := func(id uint64, outcome behavior.ActionOutcome, spell float64, target string, goSeen bool) {
		t.Helper()
		if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
			SessionID: fallbackSession, ActionID: id, Outcome: outcome, Payload: map[string]any{
				"capability": "cast_spell", "spell_id": spell, "target_guid": target, "server_cast_go": goSeen,
			},
		}}); err != nil {
			t.Fatal(err)
		}
	}
	clapID := reserve(first)
	receipt(clapID, behavior.ActionUnknown, 8205, "0", false)
	second := p.decide(p.observe(obs))
	cleave, _ := second.Output["action"].(map[string]any)
	targets, _ = cleave["targets"].(map[string]any)
	if cleave["spellId"] != float64(11608) || cleave["targetGuid"] != fallbackGUID(fallbackNPC) ||
		targets["mask"] != float64(2) || targets["objectGuid"] != cleave["targetGuid"] {
		t.Fatal("expected a learned Cleave on the active swing during the global cooldown", second.Output)
	}
	wantClap := behavior.ActionReceipt{SessionID: obs.SessionId, ActionID: clapID, Outcome: behavior.ActionUnknown,
		Action: map[string]any{"capability": "cast_spell", "sessionId": obs.SessionId, "selfGuid": "4",
			"visitId": fallbackGUID(obs.VisitId), "targetGuid": "4", "spellId": float64(8205)}}
	assertUnchangedPolicyUnknown(t, p.host, wantClap)
	if _, err := p.host.ReserveAction(first); !errors.Is(err, behavior.ErrFenced) {
		t.Fatal("original Thunder Clap decision could be replayed", err)
	}
	cleaveID := reserve(second)
	if cleaveID == clapID {
		t.Fatal("Cleave reused the UNKNOWN Thunder Clap reservation")
	}
	receipt(cleaveID, behavior.ActionUnknown, 11608, fallbackGUID(fallbackNPC), false)
	out := p.decide(p.observe(obs)).Output
	// A fresh decision may intentionally choose the same button again. It is
	// not a replay of the original reservation and must not resolve either cast.
	if a, _ := out["action"].(map[string]any); a["capability"] != "cast_spell" || a["spellId"] != float64(11608) ||
		a["targetGuid"] != fallbackGUID(fallbackNPC) || a["observationSequence"] == cleave["observationSequence"] {
		t.Fatal("UNKNOWN pack casts suppressed a distinct current Cleave decision", out)
	}
	if _, err := p.host.ReserveAction(second); !errors.Is(err, behavior.ErrFenced) {
		t.Fatal("original Cleave decision could be replayed", err)
	}
	wantCleave := behavior.ActionReceipt{SessionID: obs.SessionId, ActionID: cleaveID, Outcome: behavior.ActionUnknown,
		Action: map[string]any{"capability": "cast_spell", "sessionId": obs.SessionId, "selfGuid": "4",
			"visitId": fallbackGUID(obs.VisitId), "targetGuid": fallbackGUID(fallbackNPC), "spellId": float64(11608)}}
	assertUnchangedPolicyUnknown(t, p.host, wantClap)
	assertUnchangedPolicyUnknown(t, p.host, wantCleave)
	// The correlated Clap GO settles only that operation without inventing an
	// effect or consuming the independent next-swing UNKNOWN.
	receipt(clapID, behavior.ActionSettledUnverified, 8205, "0", true)
	out = p.decide(p.observe(obs)).Output
	assertUnchangedPolicyUnknown(t, p.host, wantCleave)
	if p.host.Status().Pending != 1 {
		t.Fatal("Clap settlement changed the independent Cleave custody", p.host.Outstanding())
	}
	receipt(cleaveID, behavior.ActionSettledUnverified, 11608, fallbackGUID(fallbackNPC), false)
	out = p.decide(p.observe(obs)).Output
	if a, _ := out["action"].(map[string]any); a["capability"] == "cast_spell" {
		t.Fatal("replayed an unresolved next swing", out)
	}
	obs.Spells["845"].Ready, obs.Spells["11608"].Ready = false, false
	out = p.decide(p.observe(obs)).Output
	if a, _ := out["action"].(map[string]any); a["capability"] == "cast_spell" {
		t.Fatal("queuing Cleave cleared the running global cooldown", out)
	}
}

func TestWarriorPackGeometryAndProtection(t *testing.T) {
	const tank = `{spec="protection",role="tank"}`
	const marked = `{spec="protection",role="tank",plan={id="marks",groupGuid="7",leaderGuid="3",
		killOrder={"skull","moon"},controls={{mark="moon",technique="polymorph",casterGuid="3",spellId=118}}}}`
	const clap, cleave, swing = 8205, 11608, 78
	type sample struct {
		*actionsv1.EncounterObservationResponse
		second, bystander *actionsv1.EncounterCreature
	}
	move := func(s sample) {
		self := s.Players["4"]
		self.Moving, self.PositionAgeKnown, self.GroundRunSpeed = true, true, proto.Float32(7)
	}
	tests := []struct {
		name, intent         string
		adjust               func(sample)
		wantClap, wantCleave float64
	}{
		{"two close attackers", tank, nil, clap, cleave},
		{"moving in an engaged pack", tank, func(s sample) {
			move(s)
			delete(s.Targets, fallbackGUID(s.bystander.Guid))
		}, clap, cleave},
		{"moving with a distant unpulled creature", tank, move, clap, swing},
		{"moving across an unpulled creature's clearance", tank, func(s sample) { move(s); s.bystander.X = 15 }, swing, swing},
		{"stale moving pose", tank, func(s sample) { move(s); s.Players["4"].PositionAgeMs = 2000 }, swing, swing},
		{"unknown motion", tank, func(s sample) { s.Players["4"].MovementKnown = false }, swing, swing},
		{"only one attacker", tank, func(s sample) { delete(s.Targets, fallbackGUID(s.second.Guid)) }, swing, swing},
		{"second behind", tank, func(s sample) { s.second.X = -3 }, clap, swing},
		{"second outside clap", tank, func(s sample) { s.second.X = 9 }, swing, cleave},
		{"second on another floor", tank, func(s sample) { s.second.Z = 20 }, swing, swing},
		{"idle third", tank, func(s sample) { s.bystander.X = 5 }, swing, swing},
		{"observed non-hostile critter", tank, func(s sample) {
			s.bystander.X, s.bystander.FactionTemplateHostileToSelf = 5, proto.Bool(false)
		}, clap, cleave},
		{"engaged attacker still charging", tank, func(s sample) {
			s.second.Trajectory = &worldv1.CreatureTrajectory{Known: true, DurationMs: 2000, DestinationKnown: true, DestinationX: 3}
		}, clap, cleave},
		{"one attacker loose on the healer", tank, func(s sample) {
			delete(s.Targets, fallbackGUID(s.second.Guid))
			s.Targets[fallbackGUID(fallbackNPC)].AttackObservation = s.second.AttackObservation
		}, clap, swing},
		{"uncertain bystander position", tank, func(s sample) { s.bystander.PositionKnown = false }, swing, swing},
		{"moving bystander", tank, func(s sample) {
			s.bystander.Trajectory = &worldv1.CreatureTrajectory{Known: true, DurationMs: 2000, DestinationKnown: true, DestinationX: 3}
		}, swing, swing},
		{"unknown bystander hitbox", tank, func(s sample) { s.bystander.CombatReach = nil }, swing, swing},
		// Joel: a patrol or wanderer far across the room must not cancel AoE.
		{"distant moving patrol", tank, func(s sample) {
			s.bystander.X = 50
			s.bystander.Trajectory = &worldv1.CreatureTrajectory{Known: true, DurationMs: 2000, DestinationKnown: true, DestinationX: 48}
		}, clap, cleave},
		{"distant unknown hitbox", tank, func(s sample) { s.bystander.X, s.bystander.CombatReach = 50, nil }, clap, cleave},
		{"large idle hitbox", tank, func(s sample) { s.bystander.X, s.bystander.CombatReach = 14, proto.Float32(5) }, swing, swing},
		{"glyph and leeway margin", tank, func(s sample) { s.bystander.X = 13 }, swing, cleave},
		{"observed control aura", tank, func(s sample) {
			s.bystander.X, s.bystander.AttackObservation = 3, s.second.AttackObservation
			s.ProtectedAuras = []*actionsv1.ProtectedTarget{{TargetGuid: s.bystander.Guid, CasterGuid: fallbackLeader, SpellId: 118, Revision: 1}}
		}, swing, swing},
		{"reserved moon before control lands", marked, func(s sample) {
			s.bystander.X, s.bystander.AttackObservation = 3, s.second.AttackObservation
			s.Party.RaidTargets = &partyv1.RaidTargetState{Complete: true, GroupGuid: fallbackGroup, Revision: 1,
				Marks: []*partyv1.RaidTarget{{Icon: 8, TargetGuid: fallbackNPC}, {Icon: 5, TargetGuid: s.bystander.Guid}}}
		}, swing, swing},
		{"partial nearby view", tank, func(s sample) { s.NearbyCreaturesComplete = false }, swing, swing},
		{"unconfirmed motion", tank, func(s sample) { s.Navigation = &actionsv1.NavigationObservation{MotionUnconfirmed: true} }, swing, swing},
		{"damage role", `{spec="protection",role="damage"}`, nil, swing, swing},
		{"cleave reserve boundary", tank, func(s sample) { s.Players["4"].Power = 500 }, clap, cleave},
		{"cleave needs no heroic strike reserve", tank, func(s sample) { s.Players["4"].Power = 499 }, clap, cleave},
		{"unavailable rank", tank, func(s sample) { s.Spells["8205"].Available, s.Spells["11608"].Available = false, false }, swing, swing},
		{"no usable mainhand", tank, func(s sample) { s.MeleeKnown = false }, 0, 0},
	}
	for _, tc := range tests {
		for rank, want := range map[string]float64{"8205": tc.wantClap, "11608": tc.wantCleave} {
			t.Run(tc.name+"/"+rank, func(t *testing.T) {
				p, obs := warriorPack(t, tc.intent, 2)
				obs.Spells["8205"].Ready, obs.Spells["11608"].Ready = rank == "8205", rank == "11608"
				obs.Spells["78"] = warriorRank(78, 1, 150)
				addFallbackTarget(obs, fallbackNPC+2, 0, 1000)
				bystander := obs.Targets[fallbackGUID(fallbackNPC+2)]
				bystander.X, bystander.CombatReach = 30, proto.Float32(1.5)
				if tc.adjust != nil {
					tc.adjust(sample{obs, obs.Targets[fallbackGUID(fallbackNPC+1)], bystander})
				}
				out := p.decide(p.observe(obs)).Output
				a, _ := out["action"].(map[string]any)
				if want == 0 && a["capability"] == "cast_spell" || want != 0 && a["spellId"] != want {
					t.Fatalf("want spell %v, got %+v", want, out)
				}
			})
		}
	}
}

func TestCreepingSludgeHonorsAssignedTankAndExplicitRangedOrder(t *testing.T) {
	for _, mode := range []string{"tank", "backline", "explicit_ranged"} {
		t.Run(mode, func(t *testing.T) {
			role := "tank"
			if mode == "backline" {
				role = "damage"
			}
			p, obs := warriorPolicy(t, `{spec="protection",role="`+role+`"}`)
			warriorShield(t, p)
			obs.MapId = proto.Uint32(349)
			for _, unit := range obs.Players {
				unit.MapId = proto.Uint32(349)
			}
			obs.Navigation = &actionsv1.NavigationObservation{BodyMovementSupported: true, MovementOwner: &actionsv1.MovementOwnerState{}}
			obs.Spells["23922"] = warriorRank(23922, 1, 200)
			n := obs.Targets[fallbackGUID(fallbackNPC)]
			n.Entry, n.MapId, n.PositionRevision = 12222, proto.Uint32(349), 1
			n.AttackObservation = &actionsv1.EncounterAttackObservation{VictimKnown: true, VictimGuid: 4}
			if mode == "explicit_ranged" {
				waitTaskCommand(t, p, map[string]any{"task": "ranged_only", "id": "assigned-tank-at-range", "mapId": 349, "visitId": "1", "creatureEntry": 12222,
					"minRangeYards": 14, "maxRangeYards": 36, "clearanceYards": 2, "durationMs": 60000})
			}
			out := p.decide(observeRanged(t, p, obs, false)).Output
			a, _ := out["action"].(map[string]any)
			if mode == "tank" {
				if a["capability"] != "cast_spell" || a["spellId"] != float64(23922) || out["encounterPrior"] != nil {
					t.Fatal("assigned tank lost its ordinary Shield Slam", out)
				}
			} else if a["capability"] != "melee_stop" {
				t.Fatal("backline or explicitly ranged warrior kept swinging", out)
			}
			if mode == "explicit_ranged" && out["rangedStance"].(map[string]any)["origin"] != "explicit" {
				t.Fatal(out)
			}
		})
	}
}

// Joel: the tank has an instant rage generator. With no rage at the start of a
// pull he must press Bloodrage so Thunder Clap/Cleave/Revenge can follow.
func TestWarriorTankOpensWithBloodrageWhenOutOfRage(t *testing.T) {
	bloodrage := func(p *fallbackPolicyTest, obs *actionsv1.EncounterObservationResponse) any {
		a, _ := p.decide(p.observe(obs)).Output["action"].(map[string]any)
		return a["spellId"]
	}
	setup := func() (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
		p, obs := warriorPack(t, `{spec="protection",role="tank"}`, 2)
		obs.Spells["2687"] = warriorRank(2687, 1, 160)
		obs.Spells["2687"].PowerType, obs.Spells["2687"].GlobalCooldownMs, obs.Spells["2687"].MaxRange = -2, 0, 0
		// Live rows: the native resource check compares health cost with rage, so
		// Bloodrage is never reported ready/available. Lua owns this press.
		obs.Spells["2687"].Ready, obs.Spells["2687"].Available = false, false
		obs.Players["4"].Power = 0
		return p, obs
	}
	p, obs := setup()
	if got := bloodrage(p, obs); got != float64(2687) {
		t.Fatalf("out of rage: want Bloodrage, got %v", got)
	}
	p, obs = setup()
	obs.Players["4"].Health = 40
	if got := bloodrage(p, obs); got == float64(2687) {
		t.Fatal("Bloodrage below its health floor")
	}
	p, obs = setup()
	obs.Players["4"].Power = 500
	if got := bloodrage(p, obs); got != float64(8205) {
		t.Fatalf("with rage the tank should Thunder Clap, got %v", got)
	}
}

// Joel: with two enemies on the tank, Thunder Clap holds both even when the
// kill-order target (a ranged boss) is standing outside the clap.
func TestWarriorTankClapsTwoAttackersWhileKillTargetIsAway(t *testing.T) {
	p, obs := warriorPack(t, `{spec="protection",role="tank"}`, 3)
	obs.Spells["8205"].Ready = true
	obs.Spells["78"] = warriorRank(78, 1, 150)
	focus := obs.Targets[fallbackGUID(fallbackNPC)]
	focus.X = 20
	third := obs.Targets[fallbackGUID(fallbackNPC+2)]
	third.AttackObservation = &actionsv1.EncounterAttackObservation{VictimKnown: true, VictimGuid: fallbackSelf}
	out := p.decide(p.observe(obs)).Output
	if out["focusGuid"] != fallbackGUID(fallbackNPC) {
		t.Fatal("fixture kill focus", out)
	}
	a, _ := out["action"].(map[string]any)
	if a["spellId"] != float64(8205) || a["targetGuid"] != "4" {
		t.Fatal("tank did not clap the two attackers around it", out)
	}
}

func TestWarriorTankChallengingShoutsTwoAddsOnAlliesWithoutTaunt(t *testing.T) {
	p, obs := warriorPack(t, `{spec="protection",role="tank"}`, 3)
	for id, row := range obs.Spells {
		if row.FamilyId == 355 {
			delete(obs.Spells, id)
		}
	}
	obs.Spells["1161"] = warriorRank(1161, 1, 50)
	obs.Spells["1161"].MaxRange = 0
	obs.Spells["1160"] = warriorRank(1160, 1, 100)
	obs.Spells["1160"].MaxRange = 0
	second := obs.Targets[fallbackGUID(fallbackNPC+1)]
	second.AttackObservation = &actionsv1.EncounterAttackObservation{VictimKnown: true, VictimGuid: fallbackLeader}
	out := p.decide(p.observe(obs)).Output
	a, _ := out["action"].(map[string]any)
	if a["spellId"] != float64(1161) || a["targetGuid"] != "4" {
		t.Fatal("tank did not Challenging Shout two adds on the mage", out)
	}
}

func TestWarriorTankShieldBashesTheFocusCast(t *testing.T) {
	p, obs := warriorPack(t, `{spec="protection",role="tank"}`, 1)
	warriorShield(t, p)
	obs.Spells["72"] = warriorRank(72, 1, 100)
	focus := obs.Targets[fallbackGUID(fallbackNPC)]
	focus.ActiveCast = &worldv1.CreatureCast{SpellId: 9672, RemainingMs: 1800}
	out := p.decide(p.observe(obs)).Output
	a, _ := out["action"].(map[string]any)
	if a["spellId"] != float64(72) || a["targetGuid"] != fallbackGUID(fallbackNPC) {
		t.Fatal("tank did not Shield Bash the observed cast", out)
	}
}

func warriorSelfSpell(family uint32, auraActive bool) *actionsv1.EncounterSpell {
	s := warriorRank(family, 1, 0)
	s.MaxRange, s.GlobalCooldownMs, s.SelfAuraKnown, s.SelfAuraActive = 0, 0, true, auraActive
	return s
}

// Live, Dire Maul West 13 Dec: after repeated revives the tank stood in no
// stance, so the server refused Taunt, Revenge, Shield Block and Shield Wall
// for whole boss attempts. The observed stance aura puts it back first.
func TestWarriorTankRestoresDefensiveStanceBeforeAnythingElse(t *testing.T) {
	spell := func(p *fallbackPolicyTest, obs *actionsv1.EncounterObservationResponse) any {
		a, _ := p.decide(p.observe(obs)).Output["action"].(map[string]any)
		if a["spellId"] == float64(71) && (a["targetGuid"] != "4" || len(a["targets"].(map[string]any)) != 0) {
			t.Fatalf("stance must be an implicit self cast: %+v", a)
		}
		return a["spellId"]
	}
	setup := func(active bool) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
		p, obs := warriorPolicy(t, `{spec="protection",role="tank"}`)
		warriorShield(t, p)
		obs.SpellbookKnown = true
		obs.Spells["71"] = warriorSelfSpell(71, active)
		obs.Spells["2457"] = warriorSelfSpell(2457, false)
		obs.Spells["7386"] = warriorRank(7386, 1, 150)
		return p, obs
	}
	p, obs := setup(false)
	if got := spell(p, obs); got != float64(71) {
		t.Fatalf("no stance: want Defensive Stance, got %v", got)
	}
	// The press is not repeated on the next decision while its aura arrives.
	if got := spell(p, obs); got == float64(71) {
		t.Fatal("Defensive Stance pressed again before its aura could be observed")
	}
	p, obs = setup(true)
	if got := spell(p, obs); got != float64(7386) {
		t.Fatalf("in Defensive Stance the rotation continues, got %v", got)
	}
	// An unknown aura state is not evidence of a missing stance.
	p, obs = setup(false)
	obs.Spells["71"].SelfAuraKnown = false
	if got := spell(p, obs); got == float64(71) {
		t.Fatal("pressed a stance on an unknown aura observation")
	}
	// A damage warrior with no stance takes Battle Stance, never Defensive.
	p, obs = setup(false)
	p2, obs2 := warriorPolicy(t, `{spec="arms",role="dps"}`)
	obs2.SpellbookKnown, obs2.Spells["71"], obs2.Spells["2457"] = true, obs.Spells["71"], obs.Spells["2457"]
	if got := spell(p2, obs2); got != float64(2457) {
		t.Fatalf("stanceless damage warrior: want Battle Stance, got %v", got)
	}
}

// Joel: "This should have been a success if he had used shield wall or last
// stand". The tank answers its own observed health with both.
func TestWarriorTankUsesShieldWallThenLastStandOnLowHealth(t *testing.T) {
	spell := func(p *fallbackPolicyTest, obs *actionsv1.EncounterObservationResponse) any {
		a, _ := p.decide(p.observe(obs)).Output["action"].(map[string]any)
		if (a["spellId"] == float64(871) || a["spellId"] == float64(12975)) && a["targetGuid"] != "4" {
			t.Fatalf("survival cooldown must target self: %+v", a)
		}
		return a["spellId"]
	}
	setup := func(health uint32) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
		p, obs := warriorPolicy(t, `{spec="protection",role="tank"}`)
		warriorShield(t, p)
		obs.SpellbookKnown = true
		obs.Spells["71"] = warriorSelfSpell(71, true)
		obs.Spells["871"] = warriorSelfSpell(871, false)
		obs.Spells["871"].CooldownMs = 300000
		// Live row: Last Stand reports no power type.
		obs.Spells["12975"] = warriorSelfSpell(12975, false)
		obs.Spells["12975"].PowerType, obs.Spells["12975"].CategoryCooldownMs = 0, 180000
		obs.Spells["7386"] = warriorRank(7386, 1, 150)
		obs.Players["4"].Health = health
		return p, obs
	}
	p, obs := setup(80)
	if got := spell(p, obs); got != float64(7386) {
		t.Fatalf("healthy tank keeps its cooldowns, got %v", got)
	}
	p, obs = setup(40)
	if got := spell(p, obs); got != float64(871) {
		t.Fatalf("at 40%% health: want Shield Wall, got %v", got)
	}
	// The server accepted it: the observed row is no longer ready. Deeper still, Last Stand follows.
	obs.Spells["871"].Ready = false
	obs.Players["4"].Health = 25
	if got := spell(p, obs); got != float64(12975) {
		t.Fatalf("at 25%% health with Shield Wall used: want Last Stand, got %v", got)
	}
	obs.Spells["12975"].Ready = false
	if got := spell(p, obs); got == float64(12975) || got == float64(871) {
		t.Fatalf("cooldowns pressed again while on cooldown: %v", got)
	}
	// A refused press (the row stays ready) is not repeated on the very next
	// decision, and is not locked out for the spell's full cooldown either.
	p, obs = setup(40)
	if got := spell(p, obs); got != float64(871) {
		t.Fatalf("want Shield Wall, got %v", got)
	}
	if got := spell(p, obs); got == float64(871) {
		t.Fatal("Shield Wall repeated on the very next decision")
	}
	// Between the two thresholds only Shield Wall is spent.
	p, obs = setup(40)
	obs.Spells["871"].Ready = false
	if got := spell(p, obs); got == float64(12975) {
		t.Fatal("Last Stand spent above its own threshold")
	}
	// A damage warrior does not spend tank cooldowns.
	p, obs = setup(25)
	p2, obs2 := warriorPolicy(t, `{spec="protection",role="dps"}`)
	warriorShield(t, p2)
	obs2.Spells, obs2.SpellbookKnown = obs.Spells, true
	obs2.Players["4"].Health = 25
	if got := spell(p2, obs2); got == float64(871) || got == float64(12975) {
		t.Fatalf("non-tank spent a tank cooldown: %v", got)
	}
}
