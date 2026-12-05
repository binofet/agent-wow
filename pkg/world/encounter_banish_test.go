package world

import (
	"context"
	"encoding/json"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func TestExplicitBanishHoldsOnlyTheEngagedSecondary(t *testing.T) {
	p := newFallbackPolicyTest(t, "")
	o := rawEngagementObservation(fallbackLeader, 1)
	self := o.Players[fallbackGUID(fallbackSelf)]
	self.ClassKnown, self.ClassId, self.PositionKnown, self.MovementKnown = true, 9, true, true
	secondary := fallbackNPC + 1
	id, primary := fallbackGUID(secondary), fallbackGUID(fallbackNPC)
	addFallbackTarget(o, secondary, 0, 900)
	target := o.Targets[id]
	target.Entry, target.TemplateEntry, target.X = 11319, proto.Uint32(11319), 12
	template := &actionsv1.EncounterCreatureTemplate{Entry: 11319, CreatureType: 4}
	o.CreatureTemplates = map[string]*actionsv1.EncounterCreatureTemplate{"11319": template}
	target.AttackObservation = &actionsv1.EncounterAttackObservation{TargetKnown: true, TargetGuid: fallbackSelf}
	o.ObservedOwnerFocus = fallbackNPC
	o.Party.Group.Members = append(o.Party.Group.Members, &partyv1.Member{Guid: 5, Online: true, Roles: 2})
	o.Players["5"] = fallbackPlayer(5)
	for rank, spell := range []string{"710", "18647"} {
		o.Spells[spell] = &actionsv1.EncounterSpell{Known: true, Available: true, Ready: true, Capability: "generic",
			MetadataKnown: true, FamilyId: 710, Rank: uint32(rank + 1), MaxRange: 30}
	}
	supportsQuery := false
	tick := func() behavior.Decision {
		raw, err := protojson.Marshal(o)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		if supportsQuery {
			fields["hostCreatureTemplateQuerySupported"] = true
		}
		seq, err := p.host.Enqueue(behavior.Event{Kind: "encounter_observation", Value: fields})
		if err != nil {
			t.Fatal(err)
		}
		return p.decide(fallbackGUID(seq))
	}
	assigned := map[string]any{"task": "control", "id": "second", "technique": "banish", "targetGuid": id}
	action := func(d behavior.Decision) map[string]any {
		a, _ := d.Output["action"].(map[string]any)
		return a
	}
	noBanish := func(label string) {
		t.Helper()
		d := tick()
		a := action(d)
		if a["capability"] == "cast_spell" || a["capability"] == "approach_target" && a["targetGuid"] == id {
			t.Fatalf("%s proposed control: %v", label, a)
		}
	}
	tick()
	waitTaskCommand(t, p, assigned)
	noBanish("selection without a party attack")
	target.AttackObservation.VictimGuid, target.AttackObservation.VictimKnown = fallbackSelf, true
	// Only the explicit, otherwise eligible assignment may request a missing
	// template. An unanswered query must not be repeated or treated as a type.
	target.TemplateEntry, o.CreatureTemplates = nil, nil
	if a := action(tick()); a["capability"] == "query_creature_template" {
		t.Fatal("legacy host was asked to write a query", a)
	}
	supportsQuery = true
	o.Players["5"].SelectedTargetGuid = proto.Uint64(secondary)
	if a := action(tick()); a["capability"] == "query_creature_template" {
		t.Fatal("tank focus was queried for control", a)
	}
	o.Players["5"].SelectedTargetGuid = proto.Uint64(fallbackNPC)
	d := tick()
	query := action(d)
	if query["capability"] != "query_creature_template" || query["targetGuid"] != id || query["entry"] != float64(target.Entry) || d.Output["focusGuid"] != primary {
		t.Fatal("missing exact template query on the witnessed secondary", query, d.Output["controlStatus"])
	}
	requestID, _ := d.Output["actionRequestId"].(string)
	queryID, err := p.host.ReserveAction(d)
	if err != nil || requestID == "" {
		t.Fatal("unreserved template query", requestID, err)
	}
	_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
		SessionID: fallbackSession, ActionID: queryID, Outcome: behavior.ActionNotDispatched,
		Payload: map[string]any{"capability": "query_creature_template", "policy_request_id": requestID,
			"target_guid": id, "phase": "creature_not_observed", "transport_written": false, "worldObservationRevision": fallbackGUID(o.WorldObservationRevision + 2)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if a := action(tick()); a["capability"] == "query_creature_template" {
		t.Fatal("same visibility revision repeated a definitely unwritten query", a)
	}
	o.WorldObservationRevision++
	delete(o.Targets, id)
	if a := action(tick()); a["capability"] == "query_creature_template" {
		t.Fatal("absent target was queried after a visibility refusal", a)
	}
	o.WorldObservationRevision++
	o.Targets[id] = target
	if a := action(tick()); a["capability"] == "query_creature_template" {
		t.Fatal("queued visibility from the selected lookup's own revision repeated the query", a)
	}
	o.WorldObservationRevision++
	d = tick()
	previous := requestID
	requestID, _ = d.Output["actionRequestId"].(string)
	if a := action(d); a["capability"] != "query_creature_template" || a["targetGuid"] != id || requestID == "" || requestID == previous {
		t.Fatal("fresh visible secondary did not get a distinct query after a definite no-write", a, requestID)
	}
	queryID, err = p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
		SessionID: fallbackSession, ActionID: queryID, Outcome: behavior.ActionSettledUnverified,
		Payload: map[string]any{"capability": "query_creature_template", "policy_request_id": requestID, "phase": "write_outcome_unknown", "reconciliationRequired": true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)+"\n-- template wait"), p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	o.WorldObservationRevision++
	if a := action(tick()); a["capability"] == "query_creature_template" || a["capability"] == "cast_spell" {
		t.Fatal("unanswered query was replayed or became a cast", a)
	}
	target.TemplateEntry = proto.Uint32(target.Entry)
	o.CreatureTemplates = map[string]*actionsv1.EncounterCreatureTemplate{"11319": template}
	template.CreatureType = 7
	noBanish("unusable creature type")
	template.CreatureType = 4
	o.ObservedOwnerFocus = secondary
	noBanish("leader's selected target")
	o.ObservedOwnerFocus = fallbackNPC
	o.Players["5"].SelectedTargetGuid = proto.Uint64(secondary)
	noBanish("designated tank's selected target")
	o.Players["5"].SelectedTargetGuid = proto.Uint64(fallbackNPC)
	d = tick()
	if a := action(d); a["capability"] != "approach_target" || a["targetGuid"] != id || a["requireLos"] != true || a["rangeYards"] != float64(30) || d.Output["focusGuid"] != primary {
		t.Fatalf("expected learned range and LOS check on the add with the original focus: %v", d.Output)
	}
	o.TargetMovement = &actionsv1.TargetMovementState{VisitId: 1, TargetGuid: secondary, Phase: "in_position", Ready: true, RequireLos: true, RangeYards: 30}
	d = tick()
	a := action(d)
	targets, _ := a["targets"].(map[string]any)
	requestID, _ = d.Output["actionRequestId"].(string)
	if d.Output["focusGuid"] != primary || a["capability"] != "cast_spell" || a["spellId"] != float64(18647) || targets["mask"] != float64(2) || targets["objectGuid"] != id || requestID == "" {
		t.Fatalf("wrong focus or generic unit cast: %v", d.Output)
	}
	reservation, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	receipt := func(outcome behavior.ActionOutcome) {
		t.Helper()
		_, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
			SessionID: fallbackSession, ActionID: reservation, Outcome: outcome, Payload: map[string]any{
				"capability": "cast_spell", "spell_id": 18647, "target_guid": id, "policy_request_id": requestID,
			},
		}})
		if err != nil {
			t.Fatal(err)
		}
	}
	receipt(behavior.ActionUnknown)
	noBanish("pending unknown")
	if _, err := p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)+"\n-- reload"), p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	waitTaskCommand(t, p, assigned)
	noBanish("duplicate command after reload")
	receipt(behavior.ActionSettledUnverified)
	noBanish("closed callback without an aura")
	waitTaskCommand(t, p, map[string]any{"task": "cancel_control", "id": "second"})
	assigned["id"] = "still-second"
	waitTaskCommand(t, p, assigned)
	noBanish("replacement order while the first cast effect is uncertain")
	target.VisibleAuras = &worldv1.VisibleCreatureAuras{Revision: 10, Slots: []*worldv1.VisibleCreatureAura{
		{Slot: 7, SpellId: 18647, CasterGuid: proto.Uint64(fallbackSelf), Negative: true, RemainingMs: proto.Uint32(24000)},
	}}
	d = tick()
	status, _ := d.Output["controlStatus"].(map[string]any)
	if status["phase"] != "control_observed" || d.Output["focusGuid"] != primary || action(d)["capability"] == "cast_spell" {
		t.Fatalf("received Banish did not hold the add: %v", d.Output)
	}
	observer := newFallbackPolicyTest(t, "")
	seen := observer.decide(observeSparseEncounter(t, observer, o)).Output
	protected, _ := seen["protected"].([]any)
	if len(protected) != 1 || protected[0] != id || seen["focusGuid"] != primary {
		t.Fatalf("a party observer without the assignment lost the actual Banish: %v", seen)
	}
	target.VisibleAuras = nil
	noBanish("missing aura update")
	target.VisibleAuras = &worldv1.VisibleCreatureAuras{Revision: 11, ClearedSlots: []uint32{8}}
	noBanish("unrelated aura removal")
	target.VisibleAuras.ClearedSlots = []uint32{7}
	d = tick()
	if a := action(d); a["capability"] != "cast_spell" || a["spellId"] != float64(18647) || d.Output["actionRequestId"] == requestID || d.Output["focusGuid"] != primary {
		t.Fatalf("observed slot removal did not allow fresh control of the same engaged secondary: %v", d.Output)
	}
}
