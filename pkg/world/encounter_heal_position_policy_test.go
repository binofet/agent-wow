package world

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func positionedHealObservation() *actionsv1.EncounterObservationResponse {
	obs := standingHealObservation()
	const patient = uint64(8)
	obs.Party.Group.Members = append(obs.Party.Group.Members, &partyv1.Member{Guid: patient, Online: true})
	self := obs.Players[fallbackGUID(fallbackSelf)]
	self.PositionKnown, self.MovementKnown = true, true
	self.X, self.Y, self.Z = 10, 10, 10
	ally := fallbackPlayer(patient)
	ally.PositionKnown, ally.HealthKnown, ally.Health, ally.MaxHealth = true, true, 20, 100
	ally.X, ally.Y, ally.Z = 15, 10, 10
	obs.Players[fallbackGUID(patient)] = ally
	obs.Spells = map[string]*actionsv1.EncounterSpell{"6063": {Known: true, Ready: true, Available: true,
		Capability: "heal", MetadataKnown: true, FamilyId: 2054, MaxRange: 40}}
	obs.Healing.Patients = []*actionsv1.HealingPatient{{Guid: patient, Health: 20, MaxHealth: 100, Distance: proto.Float64(5)}}
	obs.Healing.Spells = []*actionsv1.HealingRank{{SpellId: 6063, Rank: proto.Uint32(2), Level: proto.Uint32(26),
		Cost: proto.Uint32(10), Amount: 400, CastMs: proto.Uint32(3000), MinRange: proto.Float64(0), MaxRange: proto.Float64(40)}}
	// A previous enemy approach is not a prerequisite for healing this ally.
	obs.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: fallbackNPC, VisitId: 1, RangeYards: 30, RequireLos: true}
	return obs
}

func observeSparseEncounter(t *testing.T, p *fallbackPolicyTest, obs *actionsv1.EncounterObservationResponse) string {
	t.Helper()
	raw, err := protojson.Marshal(obs)
	if err != nil {
		t.Fatal(err)
	}
	var value map[string]any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	seq, err := p.host.Enqueue(behavior.Event{Kind: "encounter_observation", Value: value})
	if err != nil {
		t.Fatal(err)
	}
	return fallbackGUID(seq)
}

func TestEncounterHealingApproachesOnlyWhenSelectedRankNeedsIt(t *testing.T) {
	for _, mode := range []string{"in_range", "out_of_range", "self_range_zero", "unknown_range", "unknown_range_self_only"} {
		t.Run(mode, func(t *testing.T) {
			p, obs := newFallbackPolicyTest(t, ""), positionedHealObservation()
			want, patient := "heal", uint64(8)
			switch mode {
			case "out_of_range":
				want = "approach_target"
				obs.Healing.Patients[0].Distance = proto.Float64(45)
				obs.Players["8"].X = 55
			case "self_range_zero":
				patient = fallbackSelf
				obs.Players[fallbackGUID(patient)].HealthKnown = true
				obs.Players[fallbackGUID(patient)].Health, obs.Players[fallbackGUID(patient)].MaxHealth = 20, 100
				obs.Healing.Patients[0].Guid, obs.Healing.Patients[0].Distance = patient, proto.Float64(0)
				obs.Healing.Spells[0].SelfOnly, obs.Healing.Spells[0].MaxRange = true, proto.Float64(0)
				obs.Spells["6063"].MaxRange = 0
			case "unknown_range", "unknown_range_self_only":
				obs.Healing.Patients[0].Distance = nil
				obs.Players[fallbackGUID(fallbackSelf)].PositionKnown = false
				obs.Players[fallbackGUID(fallbackSelf)].MovementKnown = false
				if mode == "unknown_range_self_only" {
					obs.Healing.Spells[0].SelfOnly = true
					p.expectNoAction(observeSparseEncounter(t, p, obs))
					return
				}
			}
			action, _ := p.decide(observeSparseEncounter(t, p, obs)).Output["action"].(map[string]any)
			if action["capability"] != want || action["targetGuid"] != fallbackGUID(patient) ||
				want == "heal" && action["spellId"] != float64(6063) ||
				want == "approach_target" && action["rangeYards"] != float64(40) {
				t.Fatal("selected healing rank was replaced by unnecessary movement", action)
			}
		})
	}
}

func TestEncounterUnknownRangeRejectionKeepsOtherPatientsEligible(t *testing.T) {
	p, obs := newFallbackPolicyTest(t, ""), positionedHealObservation()
	patient := obs.Healing.Patients[0]
	self := obs.Players[fallbackGUID(fallbackSelf)]
	self.PositionKnown, self.MovementKnown, patient.Distance = false, false, nil
	heal := func(target string) behavior.Decision {
		t.Helper()
		out := p.decide(observeSparseEncounter(t, p, obs))
		action, _ := out.Output["action"].(map[string]any)
		if action["capability"] != "heal" || action["targetGuid"] != target || action["spellId"] != float64(6063) {
			t.Fatal("current injured patient was excluded from exact healing selection", out.Output)
		}
		return out
	}
	first := heal("8")
	id, err := p.host.ReserveAction(first)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
		SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionFailed,
		Payload: map[string]any{"capability": "heal", "target_guid": "8", "spell_id": 6063, "phase": "server_rejected_no_replay"},
	}}); err != nil {
		t.Fatal(err)
	}
	// A definite rejection describes the old press; it does not blacklist the
	// patient from a fresh current observation or make the old decision reusable.
	heal("8")
	if _, err := p.host.ReserveAction(first); err != behavior.ErrFenced {
		t.Fatal("original rejected heal decision could be replayed", err)
	}
	if len(p.host.Outstanding()) != 0 {
		t.Fatal("definite rejection remained pending", p.host.Outstanding())
	}
	if _, err := p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)+"\n"), p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	obs.Healing.Patients = nil
	p.expectNoAction(observeSparseEncounter(t, p, obs))
	obs.Healing.Patients = []*actionsv1.HealingPatient{patient}
	heal("8")
	obs.Interaction = &actionsv1.InteractionObservation{Owner: "supply", Token: "supply-turn"}
	obs.Healing.Caster.Ready, obs.Spells["6063"].Ready = false, false
	obs.Healing.Reason = "healing_caster_busy"
	releaseAccess := func() {
		t.Helper()
		release, _ := p.decide(observeSparseEncounter(t, p, obs)).Output["action"].(map[string]any)
		if release["capability"] != "release_interaction" {
			t.Fatal("current injured patient did not receive healing access", release)
		}
	}
	releaseAccess()
	// Older builds omit busy heal rows. Current raw party vitals still prove
	// that the same injured patient needs access, despite its earlier rejection.
	ranks := obs.Healing.Spells
	obs.Healing.Patients, obs.Healing.Spells = nil, nil
	obs.Players[fallbackGUID(fallbackLeader)].Health = obs.Players[fallbackGUID(fallbackLeader)].MaxHealth
	releaseAccess()
	self.HealthKnown, self.Health, self.MaxHealth = true, 40, 100
	releaseAccess()
	obs.Interaction, obs.Healing.Reason, obs.Healing.Spells = nil, "", ranks
	obs.Healing.Caster.Ready, obs.Spells["6063"].Ready = true, true
	obs.Healing.Patients = []*actionsv1.HealingPatient{patient}
	ownPatient := &actionsv1.HealingPatient{Guid: fallbackSelf, Health: 40, MaxHealth: 100, Distance: proto.Float64(0)}
	obs.Healing.Patients = append(obs.Healing.Patients, ownPatient)
	heal(fallbackGUID(fallbackSelf))
	// Once fresh observations show the self restored, ordinary triage returns
	// to the injured ally and its actual 45-yard measurement requires catch-up.
	self.Health, ownPatient.Health = 100, 100
	self.PositionKnown, self.MovementKnown, patient.Distance = true, true, proto.Float64(45)
	action, _ := p.decide(observeSparseEncounter(t, p, obs)).Output["action"].(map[string]any)
	if action["capability"] != "approach_target" || action["targetGuid"] != "8" || action["rangeYards"] != float64(40) {
		t.Fatal("fresh out-of-range measurement did not restore ordinary catch-up", action)
	}
}

func TestUnknownRangeHealUsesCurrentNeedsAfterUnwrittenBusyResult(t *testing.T) {
	p, obs := newFallbackPolicyTest(t, ""), positionedHealObservation()
	obs.Healing.Patients[0].Distance = nil
	self := obs.Players[fallbackGUID(fallbackSelf)]
	self.PositionKnown, self.MovementKnown = false, false
	cast := p.decide(observeSparseEncounter(t, p, obs))
	id, err := p.host.ReserveAction(cast)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
		SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionNotDispatched,
		Payload: map[string]any{"capability": "heal", "target_guid": "8", "spell_id": 6063, "phase": "admission_rejected",
			"grpc_status": "FailedPrecondition", "grpc_message": "healing_caster_busy", "transport_written": false},
	}}); err != nil {
		t.Fatal(err)
	}
	heal := func() {
		t.Helper()
		action, _ := p.decide(observeSparseEncounter(t, p, obs)).Output["action"].(map[string]any)
		if action["capability"] != "heal" || action["targetGuid"] != "8" || action["spellId"] != float64(6063) {
			t.Fatal("fresh ready observation did not permit a new exact selection", action)
		}
	}
	// A stale busy result cannot demand a future busy->ready transition when
	// this new observation already says that the caster and rank are ready.
	heal()
	if _, err := p.host.ReserveAction(cast); err != behavior.ErrFenced {
		t.Fatal("original unwritten heal decision could be replayed", err)
	}
	if len(p.host.Outstanding()) != 0 {
		t.Fatal("definite unsent result remained pending", p.host.Outstanding())
	}
	// A busy caster report is an observation, not a veto: the heal is pressed.
	obs.Healing.Caster.Ready, obs.Spells["6063"].Ready, obs.Healing.Reason = false, false, "healing_caster_busy"
	heal()
}

func TestEncounterFailedHealRepositionsThenResumesOnFreshReadyFeed(t *testing.T) {
	p, obs := newFallbackPolicyTest(t, ""), positionedHealObservation()
	decide := func(want string) behavior.Decision {
		t.Helper()
		out := p.decide(observeSparseEncounter(t, p, obs))
		action, _ := out.Output["action"].(map[string]any)
		if action["capability"] != want || action["targetGuid"] != "8" {
			t.Fatal("wrong healing retry action", want, out.Output)
		}
		return out
	}
	settle := func(decision behavior.Decision, outcome behavior.ActionOutcome, capability string) {
		t.Helper()
		id, err := p.host.ReserveAction(decision)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
			SessionID: fallbackSession, ActionID: id, Outcome: outcome,
			Payload: map[string]any{"capability": capability, "target_guid": "8", "effect_observed": false},
		}}); err != nil {
			t.Fatal(err)
		}
	}
	settle(decide("heal"), behavior.ActionFailed, "heal")
	settle(decide("approach_target"), behavior.ActionSettledUnverified, "approach_target")
	// The ordinary busy feed may briefly contain no ranks. It must not erase
	// the failed cast's need to recheck the patient's position.
	ranks := obs.Healing.Spells
	obs.Healing.Caster.Ready, obs.Spells["6063"].Ready = false, false
	obs.Healing.Spells = nil
	p.expectNoAction(observeSparseEncounter(t, p, obs))
	obs.Healing.Caster.Ready, obs.Spells["6063"].Ready = true, true
	obs.Healing.Spells = ranks
	obs.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: 8, VisitId: 1, RangeYards: 40, RequireLos: true}
	decide("approach_target")
	// A transport receipt alone is insufficient. The actual native ready
	// observation plus current geometry permits the next exact heal.
	obs.TargetMovement.Ready, obs.TargetMovement.Phase = true, "in_position"
	decide("heal")
}

func TestEncounterRejectedRegularSelfHealRetriesDirectly(t *testing.T) {
	p, obs := newFallbackPolicyTest(t, ""), positionedHealObservation()
	self := obs.Players[fallbackGUID(fallbackSelf)]
	self.HealthKnown, self.Health, self.MaxHealth = true, 20, 100
	obs.Healing.Patients[0].Guid = fallbackSelf
	obs.Healing.Patients[0].Distance = proto.Float64(0)
	// Keep the ordinary 40-yard rank, not a range-zero/self-only ability.
	decide := func() behavior.Decision {
		t.Helper()
		out := p.decide(observeSparseEncounter(t, p, obs))
		action, _ := out.Output["action"].(map[string]any)
		if action["capability"] != "heal" || action["targetGuid"] != fallbackGUID(fallbackSelf) || action["spellId"] != float64(6063) {
			t.Fatal("regular self-heal was replaced with spatial recovery", out.Output)
		}
		return out
	}
	first := decide()
	id, err := p.host.ReserveAction(first)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
		SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionFailed,
		Payload: map[string]any{"capability": "heal", "target_guid": fallbackGUID(fallbackSelf), "effect_observed": false},
	}}); err != nil {
		t.Fatal(err)
	}
	decide()
}

func TestEncounterFreshHealKeepsOlderUnknownAndRejectsLateReceiptRebinding(t *testing.T) {
	p, obs := newFallbackPolicyTest(t, ""), positionedHealObservation()
	obs.Healing.Patients[0].Distance = nil
	self := obs.Players[fallbackGUID(fallbackSelf)]
	self.PositionKnown, self.MovementKnown = false, false
	choose := func() behavior.Decision {
		t.Helper()
		d := p.decide(observeSparseEncounter(t, p, obs))
		a, _ := d.Output["action"].(map[string]any)
		if a["capability"] != "heal" || a["targetGuid"] != "8" || a["spellId"] != float64(6063) {
			t.Fatal("fresh continued need did not select an exact new heal", d.Output)
		}
		return d
	}
	receive := func(id uint64, outcome behavior.ActionOutcome) {
		t.Helper()
		if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
			SessionID: fallbackSession, ActionID: id, Outcome: outcome,
			Payload: map[string]any{"capability": "heal", "target_guid": "8", "spell_id": 6063, "effect_observed": false}}}); err != nil {
			t.Fatal(err)
		}
	}
	wantUnknown := func(id uint64) behavior.ActionReceipt {
		return behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionUnknown,
			Action: map[string]any{"capability": "heal", "sessionId": fallbackSession, "selfGuid": fallbackGUID(fallbackSelf),
				"visitId": fallbackGUID(obs.VisitId), "targetGuid": "8", "spellId": float64(6063)}}
	}
	proposal := func() any {
		t.Helper()
		state, err := p.host.State(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return state.Checkpoint["data"].(map[string]any)["healing"].(map[string]any)["data"].(map[string]any)["proposed"]
	}
	first := choose()
	firstID, err := p.host.ReserveButtonPress(first)
	if err != nil {
		t.Fatal(err)
	}
	receive(firstID, behavior.ActionUnknown)
	second := choose()
	assertUnchangedPolicyUnknown(t, p.host, wantUnknown(firstID))
	if _, err := p.host.ReserveButtonPress(first); !errors.Is(err, behavior.ErrFenced) {
		t.Fatal("original heal decision could be replayed", err)
	}
	secondID, err := p.host.ReserveButtonPress(second)
	if err != nil || secondID == firstID {
		t.Fatal("new heal reused an old operation", secondID, err)
	}
	currentProposal := proposal()
	// A later same-spell/same-target result is correlated to the original ID.
	// It must not attach that old ID or an outcome to the newer proposal.
	receive(firstID, behavior.ActionSettledUnverified)
	if err := p.host.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(proposal(), currentProposal) {
		t.Fatal("late original receipt rebound a newer healing proposal", currentProposal, proposal())
	}
	if pending := p.host.Outstanding(); len(pending) != 1 || pending[0].ActionID != secondID || pending[0].Outcome != behavior.ActionReserved {
		t.Fatal("original settlement consumed the new reservation", pending)
	}
	receive(secondID, behavior.ActionUnknown)
	if _, err := p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)+"\n-- retain healing custody"), p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	third := choose()
	assertUnchangedPolicyUnknown(t, p.host, wantUnknown(secondID))
	thirdID, err := p.host.ReserveButtonPress(third)
	if err != nil || thirdID == secondID || thirdID == firstID {
		t.Fatal("post-reload fresh need did not receive a new identity", thirdID, err)
	}
	assertUnchangedPolicyUnknown(t, p.host, wantUnknown(secondID))
	if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
		SessionID: fallbackSession, ActionID: firstID, Outcome: behavior.ActionConfirmed}}); !errors.Is(err, behavior.ErrInvalidReceipt) {
		t.Fatal("retired original result was accepted for a newer heal", err)
	}
}

// Arlen let the tank die while one unconfirmed approach stayed pending: no
// earlier pending or UNKNOWN action may fence a new heal press.
func TestPendingUnconfirmedApproachNeverBlocksAHeal(t *testing.T) {
	p, obs := newFallbackPolicyTest(t, ""), positionedHealObservation()
	obs.Healing.Patients[0].Distance = proto.Float64(45)
	approach := p.decide(observeSparseEncounter(t, p, obs))
	if a, _ := approach.Output["action"].(map[string]any); a["capability"] != "approach_target" {
		t.Fatal("out-of-range patient did not start an approach", approach.Output)
	}
	if _, err := p.host.ReserveAction(approach); err != nil {
		t.Fatal(err)
	}
	if len(p.host.Outstanding()) != 1 {
		t.Fatal("approach is not pending", p.host.Outstanding())
	}
	obs.Healing.Patients[0].Distance = proto.Float64(10) // Outcome never confirmed.
	action, _ := p.decide(observeSparseEncounter(t, p, obs)).Output["action"].(map[string]any)
	if action["capability"] != "heal" || action["targetGuid"] != "8" {
		t.Fatal("pending approach blocked the heal", action)
	}
}
