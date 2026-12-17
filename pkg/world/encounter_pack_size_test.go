package world

import (
	"strings"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// packAround adds mates around the default target (30,10), all within 15 yd.
func packAround(o *actionsv1.EncounterObservationResponse, at [][2]float64) []string {
	var guids []string
	for i, xy := range at {
		g := uint64(0xf130002cca000900) + uint64(i)
		addFallbackTarget(o, g, 0, 1000)
		c := o.Targets[fallbackGUID(g)]
		c.X, c.Y, c.Z = float32(xy[0]), float32(xy[1]), 10
		c.FactionTemplateHostileToSelf = proto.Bool(true)
		c.LevelKnown, c.Level = true, proto.Uint32(60)
		guids = append(guids, fallbackGUID(g))
	}
	return guids
}

// planUntil runs a leader clear_area until stop says so, settling its party
// messages, and returns the plan and every message body it sent.
func planUntil(t *testing.T, p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse, ticks int,
	stop func(plan map[string]any) bool) (map[string]any, []string) {
	t.Helper()
	var plan map[string]any
	var bodies []string
	for i := 0; i < ticks; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "send_party_message" {
			if b, _ := a["body"].(string); b != "" {
				bodies = append(bodies, b)
			}
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
		task, _ := d.Output["task"].(map[string]any)
		if pl, _ := task["plan"].(map[string]any); pl != nil {
			plan = pl
		}
		if plan != nil && stop(plan) {
			break
		}
	}
	return plan, bodies
}

// DMW 16 Dec 20:24: a shot pulled a pack of five home to the anchor, and two
// of them killed the healer. A pack larger than max_pack has its extra
// member crowd-controlled first, by a learned control in the party (here the
// mage's Polymorph), and the shot waits until the control is observed.
func TestBigPackShotWaitsForAPartyCrowdControl(t *testing.T) {
	p, o := startLeaderPlan(t, map[string]any{"task": "clear_area", "id": "clear1", "markIcon": 0})
	mates := packAround(o, [][2]float64{{38, 14}, {38, 6}, {42, 12}})
	mage := o.Players["3"]
	mage.X, mage.ClassKnown, mage.ClassId = 12, true, 8
	plan, bodies := planUntil(t, p, o, 14, func(plan map[string]any) bool {
		return planHistoryHas(plan, "pull_planned", "") || planHistoryHas(plan, "pack_control_planned", "")
	})
	if !planHistoryHas(plan, "pack_control_planned", "") || planHistoryHas(plan, "pull_planned", "") {
		t.Fatalf("want the pack's extra member controlled before the pull: %+v", plan["history"])
	}
	var order string
	for _, b := range bodies {
		if strings.HasPrefix(b, "ccp|") {
			order = b
		}
	}
	if order == "" || !strings.Contains(order, "|polymorph|3") {
		t.Fatalf("want the mage ordered to polymorph a pack member: %v", bodies)
	}
	plan, _ = planUntil(t, p, o, 3, func(map[string]any) bool { return false })
	if planHistoryHas(plan, "pull_planned", "") {
		t.Fatalf("want no pull before the control is observed: %+v", plan["history"])
	}
	for _, g := range mates {
		if strings.Contains(order, g+"|polymorph") {
			o.Targets[g].Protected = true
		}
	}
	plan, _ = planUntil(t, p, o, 6, func(plan map[string]any) bool { return planHistoryHas(plan, "pull_planned", "") })
	if !planHistoryHas(plan, "pack_control_observed", "") || !planHistoryHas(plan, "pull_planned", "") {
		t.Fatalf("want the pull once the control is observed: %+v", plan["history"])
	}
}

// DMW 16 Dec 21:49-23:10: the Highborne room (ten creatures within 25 yd)
// counted as one pack of 7-8 by proximity, and with no crowd control in the
// party every target in it was skipped as pack_too_big: 80 minutes with no
// pull. Proximity does not prove a pack (AGENTS.md); a shot pulls the target
// and whatever the server sends with it. With the party ready and no
// control, the shot goes.
func TestACrowdWithNoControlIsShotWithThePartyReady(t *testing.T) {
	p, o := startLeaderPlan(t, map[string]any{"task": "clear_area", "id": "clear1", "markIcon": 0})
	packAround(o, [][2]float64{{38, 14}, {38, 6}, {42, 12}, {42, 8}, {40, 18}})
	o.Players["3"].X = 12
	plan, _ := planUntil(t, p, o, 14, func(plan map[string]any) bool {
		return planHistoryHas(plan, "pull_planned", "") || planHistoryHas(plan, "target_skipped", "")
	})
	if !planHistoryHas(plan, "pull_planned", "") || planHistoryHas(plan, "target_skipped", "pack_too_big") {
		t.Fatalf("want the shot, not a skip: %+v", plan["history"])
	}
	if !planHistoryHas(plan, "crowd_unconfirmed", "") {
		t.Fatalf("want the proximity crowd noted: %+v", plan["history"])
	}
}

// Grommash, review of 955: with no firing point working and the party ready
// at the anchor, a pack of four (above max_pack, within body_pull_max_pack)
// is body pulled rather than skipped.
func TestBodyPullTakesAFourPackWithThePartyReady(t *testing.T) {
	plan := refuseFiringShot(t, func(o *actionsv1.EncounterObservationResponse) {
		packAround(o, [][2]float64{{38, 14}, {38, 6}, {42, 10}})
	}, nil, nil)
	if !planHistoryHas(plan, "boss_step_started", "no_firing_point_worked") {
		t.Fatalf("want the four pulled by the tank with the party ready: %+v", plan["history"])
	}
}

// A pack's control order names each member: a mage takes only the triplet
// naming it, and a second mage named for another target does not take this
// one. The pull's abort withdraws it.
func TestFollowerTakesOnlyItsOwnPackControl(t *testing.T) {
	other := "17379391151924051999"
	body := "ccp|clear1-1|" + other + "|polymorph|9|" + fallbackGUID(fallbackNPC) + "|polymorph|4"
	// Named nowhere: a mage that is not in the order does not act.
	idle, heard := newFallbackPolicyTest(t, ""), waitTaskObservation()
	heard.Players["4"].ClassKnown, heard.Players["4"].ClassId = true, 8
	heard.Party.Messages = []*actionsv1.PartyAddonMessage{{SenderGuid: fallbackLeader, Sequence: 1,
		Body: "ccp|clear1-1|" + other + "|polymorph|9"}}
	withFields(heard)
	if c, _ := idle.decide(observeSparseEncounter(t, idle, heard)).Output["controlStatus"].(map[string]any); c != nil && c["requestId"] == "sig:clear1-1" {
		t.Fatalf("a member not named took the order: %+v", c)
	}
	p, obs := newFallbackPolicyTest(t, ""), waitTaskObservation()
	obs.Players["4"].ClassKnown, obs.Players["4"].ClassId = true, 8
	obs.Party.Messages = []*actionsv1.PartyAddonMessage{{SenderGuid: fallbackLeader, Sequence: 1, Body: body}}
	withFields(obs)
	out := p.decide(observeSparseEncounter(t, p, obs)).Output
	c, _ := out["controlStatus"].(map[string]any)
	if c == nil || c["requestId"] != "sig:clear1-1" || c["technique"] != "polymorph" || c["targetGuid"] != fallbackGUID(fallbackNPC) {
		t.Fatalf("the named member did not take its control: %+v", out)
	}
	obs.Party.Messages = append(obs.Party.Messages, &actionsv1.PartyAddonMessage{SenderGuid: fallbackLeader, Sequence: 2, Body: "abort|clear1-1"})
	withFields(obs)
	out = p.decide(observeSparseEncounter(t, p, obs)).Output
	if c, _ := out["controlStatus"].(map[string]any); c != nil && c["requestId"] == "sig:clear1-1" {
		t.Fatalf("the control outlived the pull's abort: %+v", out)
	}
}

// DMW 16 Dec 20:57-21:07: ten minutes with no fight in the courtyard, every
// target skipped for want of a floor firing point. A target skipped for
// either floor reason is body pulled, guarded like any body pull (the party
// ready at the anchor, a pack within body_pull_max_pack).
func TestClearAreaBodyPullsATargetWithNoFloorFiringPoint(t *testing.T) {
	for _, c := range []struct {
		reason string
		level  uint32
		floor  func(float64, float64) []any
	}{
		// No walkable floor near the anchor's height anywhere in range.
		{"no_floor_firing_point", 60, func(float64, float64) []any { return []any{float64(-20)} }},
		// The target's aggro reaches past the shot on this floor.
		{"no_floor_point_in_shot_range_outside_aggro", 80, anchorFloor},
	} {
		t.Run(c.reason, func(t *testing.T) {
			p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
			p.decide(observeSparseEncounter(t, p, o)) // own stopped anchor witness
			waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "clear", "spellId": 3018, "settleMs": 0, "markIcon": 0})
			o.Players["3"].X = 12
			npc := o.Targets[fallbackGUID(fallbackNPC)]
			npc.Entry = 4242
			npc.X, npc.Y = 55, 10
			npc.Level = proto.Uint32(c.level)
			packAround(o, [][2]float64{{62, 14}, {62, 6}})
			var plan map[string]any
			for i := 0; i < 10; i++ {
				d := p.decide(observeSparseEncounter(t, p, o))
				if a, _ := d.Output["action"].(map[string]any); a != nil {
					switch a["capability"] {
					case "ground_layers":
						settleSurvey(t, p, d, c.floor)
						continue
					case "line_of_sight":
						settleSight(t, p, d, func(int) bool { return false })
						continue
					case "send_party_message":
						settleSignal(t, p, d, behavior.ActionSettledUnverified)
					}
				}
				task, _ := d.Output["task"].(map[string]any)
				if pl, _ := task["plan"].(map[string]any); pl != nil {
					plan = pl
				}
				if planHistoryHas(plan, "boss_step_started", "") || planHistoryHas(plan, "target_skipped", "") {
					break
				}
			}
			if !planHistoryHas(plan, "boss_step_started", c.reason) || planHistoryHas(plan, "target_skipped", "") {
				t.Fatalf("want a body pull for %s, not a skip: %+v", c.reason, plan["history"])
			}
		})
	}
}

// Grommash, review of 958 (probe): a control order whose abort never came
// stayed alive. ccp p1, then pull p2 and done p2 with no abort p1: the
// order for p1 is withdrawn when the later id arrives.
func TestALaterSignalWithdrawsAStaleControlOrder(t *testing.T) {
	p, obs := newFallbackPolicyTest(t, ""), waitTaskObservation()
	obs.Players["4"].ClassKnown, obs.Players["4"].ClassId = true, 8
	obs.Party.Messages = []*actionsv1.PartyAddonMessage{{SenderGuid: fallbackLeader, Sequence: 1,
		Body: "ccp|clear1-1|" + fallbackGUID(fallbackNPC) + "|polymorph|4"}}
	withFields(obs)
	out := p.decide(observeSparseEncounter(t, p, obs)).Output
	if c, _ := out["controlStatus"].(map[string]any); c == nil || c["requestId"] != "sig:clear1-1" {
		t.Fatalf("want the control taken first: %+v", out)
	}
	obs.Party.Messages = append(obs.Party.Messages,
		&actionsv1.PartyAddonMessage{SenderGuid: fallbackLeader, Sequence: 2, Body: "pull|clear1-2|17379391151924051999|10"})
	withFields(obs)
	p.decide(observeSparseEncounter(t, p, obs))
	obs.Party.Messages = append(obs.Party.Messages,
		&actionsv1.PartyAddonMessage{SenderGuid: fallbackLeader, Sequence: 3, Body: "done|clear1-2"})
	withFields(obs)
	out = p.decide(observeSparseEncounter(t, p, obs)).Output
	if c, _ := out["controlStatus"].(map[string]any); c != nil && c["requestId"] == "sig:clear1-1" {
		t.Fatalf("the stale control order outlived a later pull: %+v", c)
	}
}

// Grommash, review of 958: a fight that starts while the pack's control is
// still unobserved ends that pull with an abort, so no member keeps a
// maintained control on a pack nobody pulls.
func TestPackControlNotObservedInCombatSendsTheAbort(t *testing.T) {
	p, o := startLeaderPlan(t, map[string]any{"task": "clear_area", "id": "clear1", "markIcon": 0})
	packAround(o, [][2]float64{{38, 14}, {38, 6}, {42, 12}})
	mage := o.Players["3"]
	mage.X, mage.ClassKnown, mage.ClassId = 12, true, 8
	plan, _ := planUntil(t, p, o, 14, func(plan map[string]any) bool { return planHistoryHas(plan, "pack_control_planned", "") })
	if !planHistoryHas(plan, "pack_control_planned", "") {
		t.Fatalf("want the control ordered: %+v", plan["history"])
	}
	// A mate wakes and the tank is fought before the control is observed.
	self, mate := o.Players["4"], o.Targets[fallbackGUID(fallbackNPC)]
	mate.Engaged, self.InCombat = true, true
	_, bodies := planUntil(t, p, o, 6, func(map[string]any) bool { return false })
	mate.Engaged, mate.Alive, self.InCombat = false, proto.Bool(false), false
	_, more := planUntil(t, p, o, 6, func(map[string]any) bool { return false })
	bodies = append(bodies, more...)
	found := false
	for _, b := range bodies {
		if b == "abort|clear1-1" || b == "done|clear1-1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("want the pull's abort or done sent, withdrawing the control: %v", bodies)
	}
}
