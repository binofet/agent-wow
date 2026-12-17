package world

import (
	"strings"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// DMW 16 Dec 11:33: a body pull sent no party hold, so the healer followed
// the tank out into the packs and stood 40 yd off as the tank died coming
// home ("healed 0" in his last 10 s). The pull-back rule: a body pull first
// announces the same pull hold as a shot pull, before its engage and walk.
func TestBodyPullHoldsThePartyAtTheAnchorFirst(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "clear", "spellId": 3018, "settleMs": 0, "markIcon": 0})
	o.Players["3"].X = 12
	boss := o.Targets[fallbackGUID(fallbackNPC)]
	boss.Entry = 4242
	boss.X, boss.Y = 55, 10
	settleSurvey(t, p, p.decide(observeSparseEncounter(t, p, o)), anchorFloor)
	settleSight(t, p, p.decide(observeSparseEncounter(t, p, o)), func(int) bool { return true })
	settleSurvey(t, p, p.decide(observeSparseEncounter(t, p, o)), anchorFloor)
	settleSight(t, p, p.decide(observeSparseEncounter(t, p, o)), func(int) bool { return true })
	d := p.decide(observeSparseEncounter(t, p, o))
	a, _ := d.Output["action"].(map[string]any)
	body, _ := a["body"].(string)
	if a == nil || a["capability"] != "send_party_message" || !strings.HasPrefix(body, "pull|clear-b") || !strings.HasSuffix(body, "|"+fallbackGUID(fallbackNPC)+"|30") {
		t.Fatalf("want the party hold announced before the body pull: %+v", d.Output)
	}
	if e, _ := d.Output["engageIntent"].(map[string]any); e != nil && e["active"] == true {
		t.Fatalf("want no engage before the hold is sent: %+v", e)
	}
	settleSignal(t, p, d, behavior.ActionSettledUnverified)
	plan := planOf(t, p.decide(observeSparseEncounter(t, p, o)).Output)
	if step, _ := plan["boss"].(map[string]any); step == nil || step["phase"] != "walking_to_boss" {
		t.Fatalf("want the body pull walking out after the hold: %+v", plan)
	}
}

// Khadgar, 16 Dec: a healer holding at the anchor on that signal still heals
// the tank 30 yd away, from where it stands: a heal, not a walk out.
func TestHoldingHealerHealsTheTankThirtyYardsOut(t *testing.T) {
	p := newFallbackPolicyTest(t, "local encounter_intent={role='healer'}\n")
	obs := positionedHealObservation()
	tank := obs.Players[fallbackGUID(fallbackLeader)]
	if tank == nil {
		tank = fallbackPlayer(fallbackLeader)
		obs.Players[fallbackGUID(fallbackLeader)] = tank
	}
	tank.PositionKnown, tank.HealthKnown, tank.Health, tank.MaxHealth = true, true, 100, 100
	tank.X, tank.Y, tank.Z = 40, 10, 10
	obs.Healing.Patients = nil
	obs.Players[fallbackGUID(8)].Health = 100
	obs.Party.Messages = []*actionsv1.PartyAddonMessage{{SenderGuid: fallbackLeader, Sequence: 1, Body: "pull|clear-b5|" + fallbackGUID(fallbackNPC) + "|30"}}
	withFields(obs)
	// The hold first: the follower's own wait_for_pull on that signal.
	held := false
	for i := 0; i < 4 && !held; i++ {
		d := p.decide(observeSparseEncounter(t, p, obs))
		tk, _ := d.Output["task"].(map[string]any)
		held = tk != nil && tk["kind"] == "wait_for_pull" && tk["id"] == "sig:clear-b5"
	}
	if !held {
		t.Fatal("want the healer holding on the body pull's signal")
	}
	// The tank, 30 yd out, drops to 25%.
	tank.Health = 25
	obs.Healing.Patients = []*actionsv1.HealingPatient{{Guid: fallbackLeader, Health: 25, MaxHealth: 100, Distance: proto.Float64(30)}}
	d := p.decide(observeSparseEncounter(t, p, obs))
	a, _ := d.Output["action"].(map[string]any)
	if a == nil || a["capability"] != "heal" || a["targetGuid"] != fallbackGUID(fallbackLeader) {
		t.Fatalf("want the tank 30 yd out healed from the hold: %+v", d.Output["action"])
	}
	if tk, _ := d.Output["task"].(map[string]any); tk == nil || tk["id"] != "sig:clear-b5" {
		t.Fatalf("want the hold kept while healing: %+v", d.Output["task"])
	}
}

// Khadgar, 16 Dec: out of reach, the holding healer steps only within the
// cleared area. A tank 25 yd past the 40 yd heal (beyond the 10 yd step from
// the hold): no walk out after him; he brings the pull back. A tank 45 yd
// out (5 past the heal range): the short step inside the area is taken.
func TestHoldingHealerStepsOnlyInsideTheClearedArea(t *testing.T) {
	run := func(x float32) map[string]any {
		p := newFallbackPolicyTest(t, "local encounter_intent={role='healer'}\n")
		obs := positionedHealObservation()
		tank := obs.Players[fallbackGUID(fallbackLeader)]
		tank.PositionKnown, tank.HealthKnown, tank.Health, tank.MaxHealth = true, true, 100, 100
		tank.X, tank.Y, tank.Z = 10+x, 10, 10
		obs.Healing.Patients = nil
		obs.Players[fallbackGUID(8)].Health = 100
		obs.Party.Messages = []*actionsv1.PartyAddonMessage{{SenderGuid: fallbackLeader, Sequence: 1, Body: "pull|clear-b5|" + fallbackGUID(fallbackNPC) + "|30"}}
		withFields(obs)
		for i := 0; i < 3; i++ {
			p.decide(observeSparseEncounter(t, p, obs))
		}
		tank.Health = 25
		obs.Healing.Patients = []*actionsv1.HealingPatient{{Guid: fallbackLeader, Health: 25, MaxHealth: 100, Distance: proto.Float64(float64(x))}}
		return p.decide(observeSparseEncounter(t, p, obs)).Output
	}
	out := run(65)
	if a, _ := out["action"].(map[string]any); a != nil && a["capability"] == "approach_target" {
		t.Fatalf("want no walk out of the cleared area after the tank: %+v", a)
	}
	if h, _ := out["healHold"].(map[string]any); h == nil || h["reason"] != "patient_beyond_cleared_area" {
		t.Fatalf("want the held heal reported: %+v", out["healHold"])
	}
	out = run(45)
	if a, _ := out["action"].(map[string]any); a == nil || a["capability"] != "approach_target" {
		t.Fatalf("want the short step inside the cleared area: %+v", out["action"])
	}
}
