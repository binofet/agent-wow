package world

import (
	"context"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
	"reflect"
	"testing"
	"time"
)

// This is a synthetic canonical opportunity, not the historical full wipe:
// a living priest, an observed owned corpse in spell range, and a released
// patient whose ghost is absent or on another map. Rank10881 is a real learned
// Resurrection rank (10s cast,30yd range), not a fabricated instant spell.
func automaticPriestResurrection(t *testing.T) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse, string) {
	t.Helper()
	p, _, source := ownerGoalPolicy(t)
	o := supportResObservation()
	own := o.Players["4"]
	own.ClassKnown, own.ClassId, own.LevelKnown, own.Level = true, 5, true, 60
	own.PositionKnown, own.PositionRevision, own.MovementKnown, own.CombatKnown = true, 7, true, true
	own.HealthKnown, own.Health, own.MaxHealth, own.PowerKnown, own.Power, own.MaxPower = true, 2557, 2557, true, 4561, 4561
	own.FactionTemplate = 1
	o.NearbyCreaturesComplete = true
	o.Spells = map[string]*actionsv1.EncounterSpell{"10881": {Known: true, Available: true, Ready: true, MetadataKnown: true, Capability: "resurrect", FamilyId: 2006, Rank: 4, CastTimeMs: 10000, MaxRange: 30}}
	o.Support = &actionsv1.EncounterSupport{Resurrections: []*actionsv1.ResurrectionOption{{PatientGuid: 3, CastTargetGuid: 0xf101000000000035, SpellId: 10881, Ready: true, CanApproach: true, RangeYards: 30}}}
	o.Navigation = &actionsv1.NavigationObservation{}
	return p, o, source
}
func TestAutomaticPriestResurrectionInRangeNeedsNoMovement(t *testing.T) {
	for _, mode := range []string{"no_prior_move", "surface_unknown", "ghost_other_map", "ghost_missing"} {
		t.Run(mode, func(t *testing.T) {
			p, o, _ := automaticPriestResurrection(t)
			switch mode {
			case "surface_unknown":
				o.Navigation.MovementPoints = &actionsv1.MovementPointsState{Reason: "observed_effect_clearance_unknown"}
			case "ghost_other_map":
				o.Players["3"].PlayerFlags = 16
				o.Players["3"].MapId = proto.Uint32(1)
			case "ghost_missing":
				delete(o.Players, "3")
			}
			out := p.decide(observeSparseEncounter(t, p, o)).Output
			a, _ := out["action"].(map[string]any)
			if a["capability"] != "resurrect" || a["spellId"] != float64(10881) || a["targetGuid"] != "3" || a["castTargetGuid"] != fallbackGUID(o.Support.Resurrections[0].CastTargetGuid) {
				t.Fatal("in-range automatic resurrection was stranded behind unnecessary movement", mode, out)
			}
		})
	}
}

func TestAutomaticPriestResurrectionKeepsUnknownAndAcceptsOnlyRealOffer(t *testing.T) {
	p, o, source := automaticPriestResurrection(t)
	delete(o.Players, "3")
	first := p.decide(observeSparseEncounter(t, p, o))
	a := first.Output["action"].(map[string]any)
	if a["capability"] != "resurrect" {
		t.Fatal("fixture did not select automatic cast", first.Output)
	}
	id, err := p.host.ReserveButtonPress(first)
	if err != nil {
		t.Fatal(err)
	}
	receipt := func(outcome behavior.ActionOutcome) {
		t.Helper()
		_, e := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: outcome, Payload: map[string]any{"capability": "resurrect", "target_guid": "3", "spell_id": float64(10881), "transport_written": true}}})
		if e != nil {
			t.Fatal(e)
		}
	}
	receipt(behavior.ActionUnknown)
	if err = p.host.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	pending := p.host.Outstanding()
	if len(pending) != 1 {
		t.Fatal("original unconfirmed cast was not retained", pending)
	}
	if _, err = p.host.Reload(context.Background(), source+"\n-- preserve original automatic resurrection", p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		out := p.decide(observeSparseEncounter(t, p, o)).Output
		if out["action"] != nil || !reflect.DeepEqual(pending, p.host.Outstanding()) {
			t.Fatal("reload replayed or rewrote original unknown resurrection", out, p.host.Outstanding())
		}
	}
	// The native contract independently proves a real server offer, not life.
	receipt(behavior.ActionConfirmed)
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if out["action"] != nil || o.Players["3"] != nil {
		t.Fatal("offer receipt was treated as observed life or another cast", out)
	}
	receiver, err := behavior.NewSessionWithOptions(context.Background(), fallbackSession, source, behavior.SessionOptions{ExecutionLimit: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer receiver.Close()
	r := &fallbackPolicyTest{t: t, host: receiver}
	ghost := supportResObservation()
	ghost.SelfGuid = 3
	ghost.MapId = proto.Uint32(1)
	ghost.Support = nil
	ghost.Players = map[string]*actionsv1.EncounterPlayer{"3": {Guid: 3, Present: true, MapKnown: true, MapId: proto.Uint32(1), AliveKnown: true, Alive: proto.Bool(false), HealthKnown: true, Health: 1, MaxHealth: 1000, PlayerFlags: 16, PositionKnown: true, PositionRevision: 1}}
	ghost.Recovery = &actionsv1.RecoveryState{Enabled: true, DeathEpoch: 1, GhostObserved: true}
	// No offer means no accept; the released recipient keeps normal recovery.
	out = r.decide(observeSparseEncounter(t, r, ghost)).Output
	if next, _ := out["action"].(map[string]any); next["capability"] == "accept_resurrection" {
		t.Fatal("recipient fabricated an offer", out)
	}
	ghost.Recovery.ResurrectionOffer = &actionsv1.ResurrectionOffer{CasterGuid: 4, Revision: 7, DeathEpoch: 1}
	accepted := r.decide(observeSparseEncounter(t, r, ghost))
	accept, _ := accepted.Output["action"].(map[string]any)
	if accept["capability"] != "accept_resurrection" || accept["casterGuid"] != "4" || accept["expectedOfferRevision"] != "7" || accept["deathEpoch"] != "1" {
		t.Fatal("real party offer did not trigger exact automatic acceptance", accepted.Output)
	}
	responseID, err := receiver.ReserveAction(accepted)
	if err != nil {
		t.Fatal(err)
	}
	_, err = receiver.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: responseID, Outcome: behavior.ActionSettledUnverified, Payload: map[string]any{"capability": "accept_resurrection", "self_guid": "3", "death_epoch": "1", "offer_revision": "7"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = receiver.Reload(context.Background(), source+"\n-- retain exact offer response", receiver.Status().Revision); err != nil {
		t.Fatal(err)
	}
	out = r.decide(observeSparseEncounter(t, r, ghost)).Output
	if out["action"] != nil || out["deathRecovery"].(map[string]any)["phase"] != "waiting_for_actual_life_after_offer_acceptance" {
		t.Fatal("acceptance receipt/reload invented life or replayed response", out)
	}
	ghost.Players["3"].Alive = proto.Bool(true)
	ghost.Players["3"].Health = 1000
	ghost.Players["3"].PlayerFlags = 0
	ghost.Recovery.GhostObserved = false
	ghost.Recovery.ResurrectionOffer = nil
	out = r.decide(observeSparseEncounter(t, r, ghost)).Output
	if out["deathRecovery"].(map[string]any)["phase"] != "alive" {
		t.Fatal("positive actual life did not finish normal recovery", out)
	}
	patient := fallbackPlayer(3)
	patient.Alive = proto.Bool(true)
	o.Players["3"] = patient
	out = p.decide(observeSparseEncounter(t, p, o)).Output
	if next, _ := out["action"].(map[string]any); next["capability"] == "resurrect" {
		t.Fatal("living patient was resurrected again", out)
	}
	patient.Alive = proto.Bool(false)
	o.Support.Resurrections[0].CastTargetGuid++
	out = p.decide(observeSparseEncounter(t, p, o)).Output
	if next, _ := out["action"].(map[string]any); next["capability"] != "resurrect" || next["castTargetGuid"] != fallbackGUID(o.Support.Resurrections[0].CastTargetGuid) {
		t.Fatal("new observed death lost its new corpse binding", out)
	}
}
func TestAutomaticPriestResurrectionPreservesCasterPatientAndNeededApproach(t *testing.T) {
	for _, mode := range []string{"caster_dead", "caster_combat", "patient_alive", "patient_offline", "no_corpse_option", "foreign_session", "approach_needed", "unknown_surface_for_approach"} {
		t.Run(mode, func(t *testing.T) {
			p, o, _ := automaticPriestResurrection(t)
			switch mode {
			case "caster_dead":
				o.Players["4"].Alive = proto.Bool(false)
			case "caster_combat":
				o.Support.CasterInCombat = true
			case "patient_alive":
				o.Players["3"].Alive = proto.Bool(true)
			case "patient_offline":
				o.Party.Group.Members[1].Online = false
			case "no_corpse_option":
				o.Support.Resurrections = nil
			case "foreign_session":
				o.SessionId = "different-body"
			case "approach_needed":
				o.Support.Resurrections[0].Ready = false
			case "unknown_surface_for_approach":
				o.Support.Resurrections[0].Ready = false
				o.Navigation.MovementPoints = &actionsv1.MovementPointsState{Reason: "observed_effect_clearance_unknown"}
			}
			out := p.decide(observeSparseEncounter(t, p, o)).Output
			a, _ := out["action"].(map[string]any)
			if a["capability"] == "resurrect" {
				t.Fatal("automatic selection ignored current caster/patient/approach facts", mode, out)
			}
			if mode == "approach_needed" && (a["capability"] != "approach_target" || a["targetGuid"] != fallbackGUID(o.Support.Resurrections[0].CastTargetGuid)) {
				t.Fatal("needed corpse approach was lost", out)
			}
			if mode == "unknown_surface_for_approach" && a["capability"] == "approach_target" {
				t.Fatal("cast-only bypass leaked into actual movement", out)
			}
		})
	}
}

func TestAutomaticPriestResurrectionDoesNotReplaceNewerExplicitSpell(t *testing.T) {
	p, o, _ := automaticPriestResurrection(t)
	p.decide(observeSparseEncounter(t, p, o)) // An unreserved routine proposal owns no action.
	waitTaskCommand(t, p, map[string]any{"task": "cast_spell", "id": "new-explicit-resurrection", "spellId": 10881,
		"requirements": map[string]any{"stationary": false}, "targets": map[string]any{"mask": 2, "objectGuid": fallbackGUID(o.Support.Resurrections[0].CastTargetGuid)}})
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	a, _ := out["action"].(map[string]any)
	if a["capability"] != "cast_spell" || out["spellInvocation"].(map[string]any)["id"] != "new-explicit-resurrection" {
		t.Fatal("routine support overwrote the newer explicit owner spell", out)
	}
}
