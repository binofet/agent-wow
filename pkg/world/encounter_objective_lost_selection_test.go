package world

import (
	"context"
	"strings"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
)

func clockedObjective(t *testing.T, p *fallbackPolicyTest, source string) string {
	t.Helper()
	const start = "local function decide(frame)\n"
	src := strings.Replace(source, start, start+"    frame.clock.monotonicMs=frame.input.testMs or (tonumber(frame.input.observationSequence) or 0)*250\n", 1)
	if _, err := p.host.Reload(context.Background(), src, p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	return src
}

func savedObjectiveLead(t *testing.T, p *fallbackPolicyTest) map[string]any {
	t.Helper()
	st, err := p.host.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return st.Checkpoint["data"].(map[string]any)["commands"].(map[string]any)["data"].(map[string]any)["leadObjective"].(map[string]any)
}

// An unseen selection held the same World lead for over 29,000 sequences
// with a stopped earlier UNKNOWN approach and other candidates still queued.
func TestLeaderObjectiveLostPickChoosesFreshTargetAndKeepsUnknown(t *testing.T) {
	p, o := leadObjectiveFixture(t, fallbackSelf)
	first, second := fallbackGUID(fallbackNPC), fallbackGUID(fallbackNPC+1)
	o.MeleeKnown, o.Spells = true, nil
	objectiveTick(t, p, o, "guardian_selected")
	src := clockedObjective(t, p, withClassModules(readEncounterBundle(t)))
	d := objectiveTick(t, p, o, "waiting_for_action_receipt")
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	request := d.Output["actionRequestId"]
	receipt := behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionUnknown, Payload: map[string]any{
		"policy_request_id": request, "target_guid": first, "capability": "approach_target",
		"phase": "dispatch_unconfirmed_no_retry", "transport_written": false,
	}}
	if _, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &receipt}); err != nil {
		t.Fatal(err)
	}
	delete(o.Targets, first)
	for i := uint64(4); i < 18; i++ {
		addFallbackTarget(o, fallbackNPC+i, 0, 1000)
		n := o.Targets[fallbackGUID(fallbackNPC+i)]
		n.Entry, n.X = 900, float32(i)
	}
	o.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: fallbackNPC, VisitId: 1, Phase: "approaching"}
	for range 24 {
		d = objectiveTick(t, p, o, "waiting_for_action_receipt")
		if d.Output["action"] != nil {
			t.Fatal("changed an open approach")
		}
	}
	pending := p.host.Outstanding()
	if len(pending) != 1 || pending[0].ActionID != id || pending[0].Outcome != behavior.ActionUnknown {
		t.Fatal("missing original UNKNOWN", pending)
	}
	o.TargetMovement.Phase = "stopped"
	for range 32 {
		d = p.decide(observeSparseEncounter(t, p, o))
		lead := d.Output["leadObjective"].(map[string]any)
		if d.Output["action"] != nil {
			t.Fatal("pressed before choosing a new target", lead)
		}
		if lead["selectedGuid"] == second {
			break
		}
	}
	lead := d.Output["leadObjective"].(map[string]any)
	if lead["selectedGuid"] != second || lead["phase"] != "guardian_selected" {
		t.Fatal("lost selection still owns the lead", lead)
	}
	if _, err = p.host.Reload(context.Background(), src+"\n-- retained selection", p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	d = objectiveTick(t, p, o, "waiting_for_action_receipt")
	a, _ := d.Output["action"].(map[string]any)
	if a["capability"] != "approach_target" || a["targetGuid"] != second || d.Output["actionRequestId"] == nil || d.Output["actionRequestId"] == request {
		t.Fatal("no distinct approach to the available target", a)
	}
	assertUnchangedPolicyUnknown(t, p.host, pending[0])
	saved := savedObjectiveLead(t, p)
	history, _ := saved["unknownApproach"].([]any)
	if len(history) != 1 || history[0].(map[string]any)["requestId"] != request || saved["observed"].(map[string]any)[first] == nil || saved["defeated"].(map[string]any)[first] != nil {
		t.Fatal("lost the receipt or inferred an unseen death", saved)
	}
}

func lostPickDecision(t *testing.T, p *fallbackPolicyTest, seq string, ms int, phase, selected string) behavior.Decision {
	t.Helper()
	d, err := p.host.Decide(context.Background(), map[string]any{"kind": "encounter", "observationSequence": seq, "testMs": ms})
	if err != nil {
		t.Fatal(err)
	}
	lead := d.Output["leadObjective"].(map[string]any)
	id, _ := lead["selectedGuid"].(string)
	if id != selected || lead["phase"] != phase {
		t.Fatalf("at %d wanted %s/%s, got %s/%s", ms, phase, selected, lead["phase"], id)
	}
	if phase == "waiting_for_fresh_objective_target" {
		if lead["goalStatus"] != "blocked" || lead["reason"] != "selected_target_unavailable" || d.Output["action"] != nil {
			t.Fatal("missing planner notice or unexpected action", lead)
		}
	} else if lead["goalStatus"] == "blocked" {
		t.Fatal("stale target notice overrode current work", lead)
	}
	return d
}

func TestLeaderObjectiveLostPickDefersWithoutClaimingDeath(t *testing.T) {
	for _, mode := range []string{"cooldown", "alternative", "combat", "replacement"} {
		t.Run(mode, func(t *testing.T) {
			p, o := leadObjectiveFixture(t, fallbackSelf)
			first, second := fallbackGUID(fallbackNPC), fallbackGUID(fallbackNPC+1)
			o.Targets[second].Protected = true
			objectiveTick(t, p, o, "guardian_selected")
			src := clockedObjective(t, p, withClassModules(readEncounterBundle(t)))
			old := o.Targets[first]
			delete(o.Targets, first)
			tick := func(ms int, phase, id string) behavior.Decision {
				t.Helper()
				return lostPickDecision(t, p, observeSparseEncounter(t, p, o), ms, phase, id)
			}
			seq := observeSparseEncounter(t, p, o)
			lostPickDecision(t, p, seq, 1000, "guardian_selected", first)
			// A repeated decision and one fresh observation are still only two samples.
			lostPickDecision(t, p, seq, 4000, "guardian_selected", first)
			tick(4000, "guardian_selected", first)
			if _, err := p.host.Reload(context.Background(), src+"\n-- in grace", p.host.Status().Revision); err != nil {
				t.Fatal(err)
			}
			const waiting = "waiting_for_fresh_objective_target"
			tick(4100, waiting, "")
			if _, err := p.host.Reload(context.Background(), src+"\n-- in cooldown", p.host.Status().Revision); err != nil {
				t.Fatal(err)
			}
			o.Targets[first] = old
			tick(5000, waiting, "")
			switch mode {
			case "cooldown":
				tick(19099, waiting, "")
				tick(19100, "guardian_selected", first)
			case "alternative":
				o.Targets[second].Protected = false
				tick(5100, "guardian_selected", second)
			case "combat":
				addFallbackTarget(o, fallbackNPC, fallbackLeader, 500)
				o.Targets[first].Entry = 800
				d := tick(5100, "defending_current_encounter", "")
				a, _ := d.Output["action"].(map[string]any)
				if a["targetGuid"] != first || d.Output["actionRequestId"] != nil {
					t.Fatal("cooldown prevented defense", a)
				}
			case "replacement":
				commandLeadObjective(t, p, "replacement")
				tick(5100, "guardian_selected", first)
			}
		})
	}
}

// Four route refusals were still attached to the old selection. Once
// the native movement view changes, that counter alone cannot dislodge it.
func TestLeaderObjectiveLostPickAfterPartialRouteRefusal(t *testing.T) {
	p, o, source, receipt := objectiveRouteRefusalFixture(t, false, false)
	for range 4 {
		p.decide(observeRanged(t, p, o, true))
	}
	before := savedObjectiveLead(t, p)
	blocked, _ := before["routeBlocked"].(map[string]any)
	if blocked["decisions"] != float64(4) || before["operation"] != nil {
		t.Fatal("expected four standing refusal decisions", blocked)
	}
	clockedObjective(t, p, source)
	first := fallbackGUID(fallbackNPC)
	delete(o.Targets, first)
	o.TargetMovement.Phase = "stopped"
	for _, ms := range []int{1000, 2000, 3999} {
		lostPickDecision(t, p, observeRanged(t, p, o, true), ms, "guardian_selected", first)
	}
	lostPickDecision(t, p, observeRanged(t, p, o, true), 4000, "waiting_for_fresh_objective_target", "")
	after := savedObjectiveLead(t, p)
	if after["routeBlocked"] != nil || after["lastRouteGiveUp"] != nil || !objectiveRetainsAction(after["lastRejectedMovement"], receipt.ActionID, string(receipt.Outcome)) {
		t.Fatal("invented a route failure or discarded prior refusal", after)
	}
}

func TestLeaderObjectiveLostPickRequiresContinuousIdleEvidence(t *testing.T) {
	for _, mode := range []string{"brief", "incomplete", "moving", "unready", "pending", "issued"} {
		t.Run(mode, func(t *testing.T) {
			p, o := leadObjectiveFixture(t, fallbackSelf)
			first := fallbackGUID(fallbackNPC)
			objectiveTick(t, p, o, "guardian_selected")
			clockedObjective(t, p, withClassModules(readEncounterBundle(t)))
			tick := func(ms int, phase string) behavior.Decision {
				t.Helper()
				return lostPickDecision(t, p, observeSparseEncounter(t, p, o), ms, phase, first)
			}
			if mode == "pending" || mode == "issued" {
				d := tick(500, "waiting_for_action_receipt")
				if mode == "pending" {
					if _, err := p.host.ReserveAction(d); err != nil {
						t.Fatal(err)
					}
				} else {
					settleObjectiveAction(t, p, d, first, behavior.ActionConfirmed)
				}
			}
			old := o.Targets[first]
			delete(o.Targets, first)
			phase := "guardian_selected"
			if mode == "pending" {
				phase = "waiting_for_action_receipt"
			}
			if mode == "issued" {
				phase = "waiting_for_engagement"
			}
			tick(1000, phase)
			tick(2000, phase)
			if mode == "brief" {
				tick(3999, phase)
				o.Targets[first] = old
				d := tick(4000, "waiting_for_action_receipt")
				if a, _ := d.Output["action"].(map[string]any); a["targetGuid"] != first {
					t.Fatal("brief loss displaced the original selection", a)
				}
				return
			}
			switch mode {
			case "incomplete":
				o.NearbyCreaturesComplete = false
				phase = "waiting_for_current_encounter"
			case "moving":
				o.Players["4"].Moving = true
				phase = "waiting_for_stopped_body"
			case "unready":
				o.Players["3"].Power = 1
				phase = "waiting_for_party_readiness"
			}
			for _, ms := range []int{4000, 8000, 12000} {
				if d := tick(ms, phase); d.Output["action"] != nil {
					t.Fatal("pressed through a hold", d.Output["action"])
				}
			}
			if mode != "pending" && mode != "issued" {
				o.NearbyCreaturesComplete, o.Players["4"].Moving, o.Players["3"].Power = true, false, 100
				tick(16000, "guardian_selected")
			}
		})
	}
}
