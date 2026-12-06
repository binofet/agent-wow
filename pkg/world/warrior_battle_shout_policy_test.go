package world

import (
	"context"
	"errors"
	"os"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
)

func warriorShout(t *testing.T) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	p, obs := warriorPolicy(t, `{spec="protection",role="tank"}`)
	obs.Spells["6673"] = warriorRank(6673, 1, 100)
	obs.Spells["11550"] = warriorRank(6673, 5, 100)
	for _, rank := range obs.Spells {
		rank.SelfAuraKnown = true
		// Isolate the absence/receipt lifecycle from the already-tested GCD.
		rank.GlobalCooldownMs = 0
	}
	return p, obs
}

func TestWarriorBattleShoutUsesKnownMissingAuraAndExactRage(t *testing.T) {
	for _, mode := range []string{"affordable", "rage99", "rage100", "active", "unknown-aura", "unknown-book", "unlearned", "unavailable", "not-ready", "no-focus"} {
		t.Run(mode, func(t *testing.T) {
			p, obs := warriorShout(t)
			switch mode {
			case "rage99":
				obs.Players["4"].Power = 99
			case "rage100":
				obs.Players["4"].Power = 100
			case "active":
				for _, rank := range obs.Spells {
					rank.SelfAuraActive = true
				}
			case "unknown-aura":
				for _, rank := range obs.Spells {
					rank.SelfAuraKnown = false
				}
			case "unknown-book":
				obs.SpellbookKnown = false
			case "unlearned":
				for _, rank := range obs.Spells {
					rank.Known = false
				}
			case "unavailable":
				for _, rank := range obs.Spells {
					rank.Available = false
				}
			case "not-ready":
				for _, rank := range obs.Spells {
					rank.Ready = false
				}
			case "no-focus":
				delete(obs.Targets, fallbackGUID(fallbackNPC))
				delete(obs.Engagement, fallbackGUID(fallbackNPC))
				obs.ActiveMeleeTargetGuid = 0
			}
			seq := p.observe(obs)
			out := p.decide(seq).Output
			a, _ := out["action"].(map[string]any)
			want := mode == "affordable" || mode == "rage100"
			if !want {
				if a["spellId"] == float64(11550) || a["spellId"] == float64(6673) {
					t.Fatal("unsafe shout", mode, out)
				}
				return
			}
			targets, _ := a["targets"].(map[string]any)
			if a["capability"] != "cast_spell" || a["spellId"] != float64(11550) || a["targetGuid"] != "4" || len(targets) != 0 ||
				a["sessionId"] != obs.SessionId || a["visitId"] != fallbackGUID(obs.VisitId) || a["observationSequence"] != seq ||
				out["focusGuid"] != fallbackGUID(fallbackNPC) || out["actionRequestId"] == nil {
				t.Fatal("expected highest learned implicit-self shout, preserving kill focus", out)
			}
		})
	}
}

func TestWarriorBattleShoutPreservesTauntAutoswingAndEmergencyDefense(t *testing.T) {
	for _, mode := range []string{"taunt", "start-autoswing", "shield-block"} {
		t.Run(mode, func(t *testing.T) {
			p, obs := warriorShout(t)
			switch mode {
			case "taunt":
				obs.Spells["355"] = warriorRank(355, 1, 0)
				obs.Spells["355"].MaxRange = 30
				obs.Party = &actionsv1.EncounterParty{Group: &partyv1.Group{Known: true, InGroup: true, GroupGuid: 7, LeaderGuid: 1, Members: []*partyv1.Member{{Guid: 1, Online: true}, {Guid: 4, Self: true, Online: true}}}}
				obs.Players["1"] = fallbackPlayer(1)
				obs.Engagement[fallbackGUID(fallbackNPC)].VictimGuid = 1
			case "start-autoswing":
				obs.ActiveMeleeTargetGuid = 0
			case "shield-block":
				warriorShield(t, p)
				obs.Players["4"].Health = 40
				obs.Spells["2565"] = warriorRank(2565, 1, 0)
			}
			out := p.decide(p.observe(obs)).Output
			a, _ := out["action"].(map[string]any)
			if a["spellId"] == float64(11550) || mode == "taunt" && a["spellId"] != float64(355) || mode == "shield-block" && a["spellId"] != float64(2565) {
				t.Fatal("shout displaced higher priority work", mode, out)
			}
		})
	}
}

func reloadShoutPolicy(t *testing.T, p *fallbackPolicyTest) {
	t.Helper()
	raw, err := os.ReadFile("../../behaviors/classes/warrior.lua")
	if err != nil {
		t.Fatal(err)
	}
	source := withClassModules("local encounter_warrior=(function()\n" + string(raw) + "\nend)()\nlocal encounter_intent={spec='protection',role='tank'}\n" + readEncounterBundle(t))
	if _, err := p.host.Reload(context.Background(), source, p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
}

func TestWarriorBattleShoutWaitsForObservedAuraAcrossUnknownAndReload(t *testing.T) {
	p, obs := warriorShout(t)
	d := p.decide(p.observe(obs))
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	receipt := func(outcome behavior.ActionOutcome) {
		t.Helper()
		_, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: obs.SessionId, ActionID: id, Outcome: outcome,
			Payload: map[string]any{"capability": "cast_spell", "spell_id": 11550, "target_guid": "0", "policy_request_id": d.Output["actionRequestId"], "transport_written": true, "server_cast_go": true}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	receipt(behavior.ActionUnknown)
	wantUnknown := behavior.ActionReceipt{SessionID: obs.SessionId, ActionID: id, Outcome: behavior.ActionUnknown,
		Action: map[string]any{"capability": "cast_spell", "sessionId": obs.SessionId, "selfGuid": "4",
			"visitId": fallbackGUID(obs.VisitId), "targetGuid": "4", "spellId": float64(11550)}}
	defend := func() behavior.Decision {
		t.Helper()
		next := p.decide(p.observe(obs))
		a, _ := next.Output["action"].(map[string]any)
		if a["capability"] != "approach_target" || a["targetGuid"] != fallbackGUID(fallbackNPC) || next.Output["focusGuid"] != fallbackGUID(fallbackNPC) {
			t.Fatal("UNKNOWN shout suppressed defense of the current target", next.Output)
		}
		assertUnchangedPolicyUnknown(t, p.host, wantUnknown)
		return next
	}
	approach := defend()
	if _, err := p.host.ReserveAction(d); !errors.Is(err, behavior.ErrFenced) {
		t.Fatal("original shout decision could be replayed", err)
	}
	approachID, err := p.host.ReserveAction(approach)
	if err != nil || approachID == id {
		t.Fatal("distinct defensive approach did not get independent custody", approachID, err)
	}
	assertUnchangedPolicyUnknown(t, p.host, wantUnknown)
	if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
		SessionID: obs.SessionId, ActionID: approachID, Outcome: behavior.ActionNotDispatched}}); err != nil {
		t.Fatal(err)
	}
	reloadShoutPolicy(t, p)
	defend()
	receipt(behavior.ActionSettledUnverified)
	noShout := func() {
		t.Helper()
		out := p.decide(p.observe(obs)).Output
		a, _ := out["action"].(map[string]any)
		if a["spellId"] == float64(6673) || a["spellId"] == float64(11550) {
			t.Fatal("repeated shout before an observed aura", out)
		}
	}
	noShout()
	if p.host.Status().Pending != 0 {
		t.Fatal("fixture did not retire original UNKNOWN")
	}
	for i := 0; i < 3; i++ {
		noShout()
	}
	reloadShoutPolicy(t, p)
	noShout()
	for _, rank := range obs.Spells {
		rank.SelfAuraActive = true
	}
	noShout()
	for _, rank := range obs.Spells {
		rank.SelfAuraActive = false
	}
	next := p.decide(p.observe(obs)).Output
	a, _ := next["action"].(map[string]any)
	if a["spellId"] != float64(11550) || next["actionRequestId"] == d.Output["actionRequestId"] {
		t.Fatal("new observed absence did not allow a distinct cast", next)
	}
}

func TestWarriorBattleShoutOnlyRearmsOnMatchingDefiniteRejection(t *testing.T) {
	for _, mode := range []string{"not-written", "native-rejected", "failed-ambiguous", "wrong-request"} {
		t.Run(mode, func(t *testing.T) {
			p, obs := warriorShout(t)
			d := p.decide(p.observe(obs))
			id, err := p.host.ReserveAction(d)
			if err != nil {
				t.Fatal(err)
			}
			outcome := behavior.ActionFailed
			payload := map[string]any{"capability": "cast_spell", "spell_id": 11550, "target_guid": "0", "policy_request_id": d.Output["actionRequestId"], "transport_written": true}
			switch mode {
			case "not-written":
				outcome = behavior.ActionNotDispatched
				payload["transport_written"] = false
			case "native-rejected":
				payload["phase"] = "server_rejected_no_replay"
			case "wrong-request":
				outcome = behavior.ActionNotDispatched
				payload["policy_request_id"] = "old-unrelated"
				payload["transport_written"] = false
			}
			if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: obs.SessionId, ActionID: id, Outcome: outcome, Payload: payload}}); err != nil {
				t.Fatal(err)
			}
			out := p.decide(p.observe(obs)).Output
			a, _ := out["action"].(map[string]any)
			want := mode == "not-written" || mode == "native-rejected"
			if (a["spellId"] == float64(11550)) != want {
				t.Fatal("rejection custody", mode, out)
			}
		})
	}
}
