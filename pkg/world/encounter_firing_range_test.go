package world

import (
	"context"
	"math"
	"strings"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// Khadgar, DMW 16 Dec 18:45 wipe: an 11471 wandering 63-75,542-552 was shot at
// from points planned from one snapshot of it, and the server refused both
// shots out of range (97). Every firing point offered must be in shot range of
// every place the target was observed to wander to.
func TestFiringPointsReachAWanderersWholeWander(t *testing.T) {
	// The proximity guard (patrol_evade_yards) is off: this test is the firing points alone.
	host, err := behavior.NewSession(context.Background(), fallbackSession,
		strings.Replace(rangedRouteSource(t, ""), "patrol_evade_yards=20,", "patrol_evade_yards=false,", 1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	// It wanders around (54,10), 40-48 yd from the tank's anchor (10,10,10).
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.Entry = 4242
	npc.X = 50
	p.decide(observeSparseEncounter(t, p, o)) // own stopped anchor witness
	wander := [][2]float64{{50, 10}, {54, 14}, {58, 10}, {54, 6}, {50, 10}}
	for _, w := range wander {
		npc.X, npc.Y = float32(w[0]), float32(w[1])
		p.decide(observeSparseEncounter(t, p, o))
	}
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "clear", "spellId": 3018, "settleMs": 0, "markIcon": 0})
	o.Players["3"].X = 12
	var a map[string]any
	var d behavior.Decision
	for i := 0; i < 6; i++ {
		d = p.decide(observeSparseEncounter(t, p, o))
		a, _ = d.Output["action"].(map[string]any)
		if a != nil && a["capability"] == "send_party_message" {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
			continue
		}
		if a != nil {
			break
		}
	}
	if a == nil || a["capability"] != "ground_layers" {
		t.Fatalf("want a floor survey of the candidate firing points: action=%+v phase=%v task=%+v", a, d.Output["phase"], d.Output["task"])
	}
	// Shoot 30 yd plus both combat reaches (1.5 each) less the 0.5 margin.
	const shot = 32.5
	points, _ := a["points"].([]any)
	if len(points) == 0 {
		t.Fatalf("want candidate firing points: %+v", a)
	}
	for _, raw := range points {
		q := raw.(map[string]any)
		for _, w := range wander {
			if d := math.Hypot(q["x"].(float64)-w[0], q["y"].(float64)-w[1]); d > shot+.01 {
				t.Fatalf("firing point (%.1f,%.1f) is %.1f yd from the wander point %v, beyond Shoot range", q["x"], q["y"], d, w)
			}
		}
	}
}

// refuseFiringShot runs a clear_area whose one firing point's shot is refused,
// with the receipt's extra fields and a hook after the refusal, until the plan
// body pulls, skips or re-plans the target.
func refuseFiringShot(t *testing.T, before func(*actionsv1.EncounterObservationResponse), extra map[string]any,
	after func(*actionsv1.EncounterObservationResponse)) map[string]any {
	t.Helper()
	p, o := startLeaderPlan(t, map[string]any{"task": "clear_area", "id": "clear1", "markIcon": 0})
	o.Targets[fallbackGUID(fallbackNPC)].Entry = 4242
	if before != nil {
		before(o)
	}
	o.Players["3"].X = 12
	var d behavior.Decision
	var out map[string]any
	for i := 0; i < 12; i++ {
		d = p.decide(observeSparseEncounter(t, p, o))
		out = d.Output
		if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "send_party_message" {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
			continue
		}
		if task, _ := out["task"].(map[string]any); task != nil && task["kind"] == "ranged_pull" {
			break
		}
	}
	if task, _ := out["task"].(map[string]any); task == nil || task["kind"] != "ranged_pull" {
		t.Fatalf("want the pull child: %+v", out)
	}
	if a, _ := d.Output["action"].(map[string]any); a == nil || a["capability"] != "movement_owner" {
		d = pullAction(t, p, o, "movement_owner")
	}
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "acquire", "spell:ranged:clear1-1-1", "shot-token")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "spell:ranged:clear1-1-1", RemainingMs: 3000}
	cast := pullAction(t, p, o, "cast_spell")
	id, err := p.host.ReserveAction(cast)
	if err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{"capability": "cast_spell", "policy_request_id": cast.Output["actionRequestId"], "spell_id": 3018,
		"target_guid": fallbackGUID(fallbackNPC), "server_cast_go": false, "transport_written": true, "effect_observed": false}
	for k, v := range extra {
		payload[k] = v
	}
	outcome := behavior.ActionNotDispatched
	if len(extra) > 0 {
		outcome = behavior.ActionFailed
	}
	if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id,
		Outcome: outcome, Payload: payload}}); err != nil {
		t.Fatal(err)
	}
	d = pullAction(t, p, o, "movement_owner")
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "release", "spell:ranged:clear1-1-1", "")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
	if after != nil {
		after(o)
	}
	var plan map[string]any
	for i := 0; i < 12; i++ {
		d = p.decide(observeSparseEncounter(t, p, o))
		if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "send_party_message" {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
		task, _ := d.Output["task"].(map[string]any)
		if pl, _ := task["plan"].(map[string]any); pl != nil {
			plan = pl
		}
		if planHistoryHas(plan, "boss_step_started", "no_firing_point_worked") || planHistoryHas(plan, "target_skipped", "no_firing_point_worked") ||
			planHistoryHas(plan, "firing_point_replanned", "") {
			break
		}
	}
	return plan
}

// Khadgar, DMW 16 Dec 18:45 wipe: the fallback walked into six creatures
// (the pull allowed max_pack 3). More observed creatures within assist reach
// of the target than the pull allows: no body pull, the target is skipped.
func TestBodyPullRefusesMoreCreaturesThanThePullAllows(t *testing.T) {
	plan := refuseFiringShot(t, func(o *actionsv1.EncounterObservationResponse) {
		// Three more beyond the target (30,10), within 15 yd of it.
		for i, at := range [][2]float64{{38, 14}, {38, 6}, {42, 10}} {
			g := uint64(0xf130002cca000800) + uint64(i)
			addFallbackTarget(o, g, 0, 1000)
			c := o.Targets[fallbackGUID(g)]
			c.X, c.Y, c.Z = float32(at[0]), float32(at[1]), 10
			c.FactionTemplateHostileToSelf = proto.Bool(true)
			c.LevelKnown, c.Level = true, proto.Uint32(60)
		}
	}, nil, nil)
	if planHistoryHas(plan, "boss_step_started", "no_firing_point_worked") {
		t.Fatalf("want no body pull into four creatures: %+v", plan["history"])
	}
	if !planHistoryHas(plan, "body_pull_refused", "pack_too_big") {
		t.Fatalf("want the body pull refused for the group's size: %+v", plan["history"])
	}
}

// The same wipe: Arlen stood 12 yd off the anchor, inside the group's reach,
// when the tank walked in. A party member away from the anchor and inside
// the reach of the target's group: no body pull.
func TestBodyPullRefusesWithThePartyInsideTheGroupsReach(t *testing.T) {
	plan := refuseFiringShot(t, nil, nil, func(o *actionsv1.EncounterObservationResponse) {
		// 18 yd off the anchor (10,10), 25 yd from the target (30,10).
		o.Players["3"].X, o.Players["3"].Y = 12, 28
	})
	if planHistoryHas(plan, "boss_step_started", "no_firing_point_worked") {
		t.Fatalf("want no body pull with the party inside the reach: %+v", plan["history"])
	}
	if !planHistoryHas(plan, "body_pull_refused", "party_in_reach") {
		t.Fatalf("want the body pull refused for the party: %+v", plan["history"])
	}
}

// Server-refused shots out of range (97) re-plan the firing point, once per
// target, with no body pull on that pass.
func TestOutOfRangeRefusalsReplanTheFiringPoint(t *testing.T) {
	plan := refuseFiringShot(t, nil, map[string]any{"server_failure_known": true, "server_failure": 97}, nil)
	if planHistoryHas(plan, "boss_step_started", "no_firing_point_worked") {
		t.Fatalf("want no body pull after out-of-range refusals: %+v", plan["history"])
	}
	if !planHistoryHas(plan, "firing_point_replanned", "") {
		t.Fatalf("want the firing point re-planned: %+v", plan["history"])
	}
}
