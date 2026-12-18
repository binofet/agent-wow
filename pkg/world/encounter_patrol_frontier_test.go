package world

import (
	"context"
	"fmt"
	"strings"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// DMW run 3b, 15 Dec 2026: two Ironbark Protectors patrol a ring 32 yd from
// the entrance anchor. Every advance route crossed their observed path, so
// clear_area skipped all 25 frontier candidates and ended with
// nothing_left_to_advance_toward while the patrols and everything behind
// them stayed alive. A live, pullable patrol whose path blocks the advance is
// pulled from the anchor first, like a creature whose aggro range blocks it.
func TestLeaderPlanPullsThePatrolWhosePathBlocksTheAdvance(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)].X = 110
	o.Players["3"].X = 12
	patrol := uint64(0xf130002c37000003)
	addFallbackTarget(o, patrol, 0, 1000)
	walker := o.Targets[fallbackGUID(patrol)]
	walker.FactionTemplateHostileToSelf = proto.Bool(true)
	walker.LevelKnown, walker.Level = true, proto.Uint32(60)
	// Observed walking a path 37 yd north of the anchor, just outside its
	// danger band, then away.
	for _, q := range [][2]float32{{10, 85}, {10, 72}, {10, 60}, {10, 53}, {10, 47}, {16, 46}, {10, 53}, {10, 60}, {10, 53}} {
		walker.X, walker.Y, walker.Z = q[0], q[1], 10
		walker.PositionRevision++
		p.decide(observeSparseEncounter(t, p, o))
	}
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 1})
	// Joel, DMW 15 Dec: patrols first. The patrol whose loop comes into shot
	// range is ambushed before any advance is planned across its path.
	expectPatrolAmbush(t, p, o, fallbackGUID(patrol))
}

func expectPatrolAmbush(t *testing.T, p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse, patrol string) map[string]any {
	t.Helper()
	var d behavior.Decision
	var child map[string]any
	for i := 0; i < 8 && child == nil; i++ {
		d = p.decide(observeSparseEncounter(t, p, o))
		if task, _ := d.Output["task"].(map[string]any); task["kind"] == "ranged_pull" {
			child = task
		}
		if sig, _ := d.Output["action"].(map[string]any); sig != nil && sig["capability"] == "ground_layers" {
			t.Fatalf("planned firing points for a recorded patrol: %+v", d.Output)
		}
		if sig, _ := d.Output["action"].(map[string]any); sig != nil && sig["capability"] == "send_party_message" {
			id, err := p.host.ReserveAction(d)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id,
				Outcome: behavior.ActionSettledUnverified, Payload: map[string]any{"capability": "send_party_message", "policy_request_id": d.Output["actionRequestId"], "transport_written": true}}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if child == nil || child["targetGuid"] != patrol {
		t.Fatalf("want a ranged pull of the patrol: %+v", d.Output["task"])
	}
	// Joel, DMW 15 Dec: fire when the patrol walks into shot range toward
	// you. The 30 yd Shoot (minus a 3 yd margin) bounds the trigger, and only
	// a closing patroller is shot (the old 40 yd trigger was beyond range).
	if ambush, _ := child["ambush"].(map[string]any); ambush == nil || ambush["triggerYards"] != float64(27) || ambush["closing"] != true {
		t.Fatalf("want the patrol ambushed from the anchor inside shot range as it closes: %+v", child)
	}
	return child
}

// DMW run 3b, 15 Dec 2026: an ambush from the anchor fired while the tank
// faced away from the patrol, and the shot went straight out
// (SPELL_FAILED_UNIT_NOT_INFRONT, twice). Without an outbound walk to turn
// the body, the ambush cast first prepares range, sight and facing.
func TestRangedPullAnchorAmbushPreparesFacingBeforeTheShot(t *testing.T) {
	p, o := newRangedRoutePolicy(t, "local encounter_intent={role='tank'}\n"), pullBackObservation()
	self := o.Players["4"]
	self.ClassKnown, self.ClassId = true, 1
	self.PositionRevision = 11
	self.GroundRunSpeed = proto.Float32(7)
	self.HealthKnown, self.Health, self.MaxHealth = true, 1000, 1000
	self.Orientation = 3.1 // Facing west; the patrol comes from the east.
	o.Navigation.BodyMovementSupported, o.Navigation.CreatureClearancesSupported = true, true
	o.Spells["3018"] = &actionsv1.EncounterSpell{Known: true, Ready: true, Available: true, MetadataKnown: true, MinRange: 5, MaxRange: 30}
	patrol := o.Targets[fallbackGUID(fallbackNPC)]
	patrol.X, patrol.PositionAgeMs = 30, proto.Uint64(400) // 20 yards east of the anchor.
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "ranged_pull", "id": "amb", "targetGuid": fallbackGUID(fallbackNPC), "spellId": 3018,
		"anchor": map[string]any{"sessionId": fallbackSession, "selfGuid": "4", "visitId": "1", "mapId": 0, "positionRevision": "11", "x": 10, "y": 10, "z": 10},
		"ambush": map[string]any{"triggerYards": 40}})
	var seen []any
	for i := 0; i < 12; i++ {
		d := p.decide(observeRanged(t, p, o, true))
		a, _ := d.Output["action"].(map[string]any)
		task, _ := d.Output["task"].(map[string]any)
		seen = append(seen, a["capability"], task["phase"])
		switch a["capability"] {
		case "line_of_sight":
			settleSight(t, p, d, allClear)
		case "cast_spell":
			t.Fatalf("ambush shot sent without facing preparation: %v %+v", seen, d.Output)
		case "movement_owner":
			settleWaitOwnership(t, p, d, behavior.ActionConfirmed, a["mode"].(string), a["owner"].(string), "tok")
			if a["mode"] == "acquire" {
				o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: a["owner"].(string), RemainingMs: 3000}
			} else {
				o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
			}
		case "approach_target":
			// The native range/sight/facing preparation: the shot waits for it.
			if a["targetGuid"] != fallbackGUID(fallbackNPC) {
				t.Fatal("prepared toward another target", a)
			}
			return
		case nil:
		default:
			t.Fatalf("unexpected ambush step %v: %+v", seen, d.Output)
		}
	}
	t.Fatalf("no ambush shot preparation: %v", seen)
}

// DMW run 3b, 15 Dec 2026, 04:56: the blocking patrol was out of sight on the
// far side of its loop, so it could not be pulled, and every frontier was
// skipped again (nothing_left_to_advance_toward). An unseen recorded patrol
// whose path blocks the advance is waited for at the anchor instead.
func TestLeaderPlanWaitsForAnUnseenBlockingPatrol(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)].X = 110
	o.Players["3"].X = 12
	patrol := uint64(0xf130002c37000003)
	addFallbackTarget(o, patrol, 0, 1000)
	walker := o.Targets[fallbackGUID(patrol)]
	walker.FactionTemplateHostileToSelf = proto.Bool(true)
	walker.LevelKnown, walker.Level = true, proto.Uint32(60)
	for _, y := range []float32{85, 72, 60, 53, 47, 53, 60} {
		walker.X, walker.Y, walker.Z = 10, y, 10
		walker.PositionRevision++
		p.decide(observeSparseEncounter(t, p, o))
	}
	delete(o.Targets, fallbackGUID(patrol)) // Out of sight on its loop.
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 1})
	d := p.decide(observeSparseEncounter(t, p, o))
	plan := settleAdvanceRoute(t, p, o, d, [3]float64{10, 10, 10}, [3]float64{10, 80, 10}, [3]float64{110, 80, 10})
	if plan["phase"] != "waiting_for_blocking_patrol" || plan["result"] != nil {
		t.Fatalf("want the plan holding for the unseen patrol: %+v", plan)
	}
	plan = planOf(t, p.decide(observeSparseEncounter(t, p, o)).Output)
	if plan["phase"] != "waiting_for_blocking_patrol" || plan["result"] != nil {
		t.Fatalf("the hold did not last: %+v", plan)
	}
}

// DMW run 3b, 15 Dec 2026, 05:09: the second Protector walked into the clear
// area and was chosen as an ordinary target. Firing points planned against
// where it stood were out of range (97) and out of sight (47) by the time the
// tank reached them. A target recorded patrolling past the anchor is ambushed
// at the anchor instead.
func TestLeaderPlanAmbushesAnInAreaPatroller(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	delete(o.Targets, fallbackGUID(fallbackNPC))
	o.Players["3"].X = 12
	patrol := uint64(0xf130002c37000003)
	addFallbackTarget(o, patrol, 0, 1000)
	walker := o.Targets[fallbackGUID(patrol)]
	walker.FactionTemplateHostileToSelf = proto.Bool(true)
	walker.LevelKnown, walker.Level = true, proto.Uint32(60)
	for _, q := range [][2]float32{{10, 85}, {10, 72}, {10, 60}, {10, 53}, {10, 47}, {16, 46}, {10, 53}, {10, 60}, {10, 53}} {
		walker.X, walker.Y, walker.Z = q[0], q[1], 10
		walker.PositionRevision++
		p.decide(observeSparseEncounter(t, p, o))
	}
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 45, "maxAdvances": 0})
	expectPatrolAmbush(t, p, o, fallbackGUID(patrol))
}

// DMW run 3b, 15 Dec 2026, 05:28: the ambush of the second Protector ended
// without a shot (positioning_timeout), and the plan skipped that patrol for
// good: every later advance stopped at its path until the plan ended. A
// failed ambush is retried on the patrol's next pass before it is skipped.
func TestLeaderPlanPullsAPatrolWhereItStandsAfterAFailedAmbush(t *testing.T) {
	// The plan's watchdog ends the ambush child at once: a failed pull, not
	// an owner cancel.
	host, err := behavior.NewSession(context.Background(), fallbackSession,
		strings.Replace(rangedRouteSource(t, ""), "ambush_child_ms=50000", "ambush_child_ms=0", 1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	delete(o.Targets, fallbackGUID(fallbackNPC))
	o.Players["3"].X = 12
	patrol := uint64(0xf130002c37000003)
	addFallbackTarget(o, patrol, 0, 1000)
	walker := o.Targets[fallbackGUID(patrol)]
	walker.FactionTemplateHostileToSelf = proto.Bool(true)
	walker.LevelKnown, walker.Level = true, proto.Uint32(60)
	for _, q := range [][2]float32{{10, 85}, {10, 72}, {10, 60}, {10, 53}, {10, 47}, {16, 46}, {10, 53}, {10, 60}, {10, 53}} {
		walker.X, walker.Y, walker.Z = q[0], q[1], 10
		walker.PositionRevision++
		p.decide(observeSparseEncounter(t, p, o))
	}
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 45, "maxAdvances": 0})
	// DMW 15 Dec c419: a wanderer that never came within trigger range was
	// ambushed again and again. After one failed ambush, the next attempt
	// surveys firing points against where the patroller now stands.
	var plan map[string]any
	retried, surveyed := false, false
	for i := 0; i < 60 && !surveyed; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		sig, _ := d.Output["action"].(map[string]any)
		if sig != nil && sig["capability"] == "send_party_message" {
			id, err := p.host.ReserveAction(d)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id,
				Outcome: behavior.ActionSettledUnverified, Payload: map[string]any{"capability": "send_party_message", "policy_request_id": d.Output["actionRequestId"], "transport_written": true}}}); err != nil {
				t.Fatal(err)
			}
		}
		if task, _ := d.Output["task"].(map[string]any); task["kind"] == "clear_area" {
			plan, _ = task["plan"].(map[string]any)
		}
		history, _ := plan["history"].([]any)
		for _, h := range history {
			if h.(map[string]any)["event"] == "ambush_retry" {
				retried = true
			}
		}
		if retried && sig != nil && sig["capability"] == "ground_layers" {
			surveyed = true
		}
	}
	if !retried || !surveyed {
		t.Fatalf("want a firing-point survey after the failed ambush (retried=%v surveyed=%v): %+v", retried, surveyed, plan)
	}
	ambushes := 0
	history, _ := plan["history"].([]any)
	for _, h := range history {
		if h.(map[string]any)["event"] == "patrol_ambush_planned" {
			ambushes++
		}
	}
	if ambushes != 1 {
		t.Fatalf("want one ambush before the direct pull, got %d: %+v", ambushes, plan)
	}
}

// DMW run 3b, 15 Dec 2026, 07:14-07:27: a creature wandering 60-71 yd from the
// anchor had one recorded sample 35 yd out (while it chased someone). That
// single sample made it an ambush target; it never came within 40 yd, and
// four plans in a row waited out their ambush. A path passes the anchor only
// when at least two samples come within range; otherwise the ordinary
// firing-point pull is planned.
func TestLeaderPlanDoesNotAmbushOnOneCloseSample(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	delete(o.Targets, fallbackGUID(fallbackNPC))
	o.Players["3"].X = 12
	wanderer := uint64(0xf130002c37000003)
	addFallbackTarget(o, wanderer, 0, 1000)
	w := o.Targets[fallbackGUID(wanderer)]
	w.FactionTemplateHostileToSelf = proto.Bool(true)
	w.LevelKnown, w.Level = true, proto.Uint32(60)
	for _, y := range []float32{60, 55, 45, 55, 60, 53, 52} {
		w.X, w.Y, w.Z = 10, y, 10
		w.PositionRevision++
		p.decide(observeSparseEncounter(t, p, o))
	}
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 45, "maxAdvances": 0})
	for i := 0; i < 8; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		if task, _ := d.Output["task"].(map[string]any); task["kind"] == "ranged_pull" && task["ambush"] != nil {
			t.Fatalf("ambushed a wanderer on one close sample: %+v", task)
		}
		if a, _ := d.Output["action"].(map[string]any); a["capability"] == "ground_layers" {
			return // The ordinary firing-point survey.
		}
	}
	t.Fatal("no firing-point pull planned for the wanderer")
}

// The frontier path still guards a plan with patrols_first=false (Grommash,
// review of 859): the advance is not planned across the observed patrol path,
// and the patrol whose path blocks it is chosen as the frontier pull.
func TestLeaderPlanPullsThePatrolWhosePathBlocksTheAdvanceWithoutPatrolsFirst(t *testing.T) {
	source := strings.Replace(rangedRouteSource(t, ""), "patrol_ambush_first=true,", "patrol_ambush_first=true,patrols_first=false,", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, source)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)].X = 110
	o.Players["3"].X = 12
	patrol := uint64(0xf130002c37000003)
	addFallbackTarget(o, patrol, 0, 1000)
	walker := o.Targets[fallbackGUID(patrol)]
	walker.FactionTemplateHostileToSelf = proto.Bool(true)
	walker.LevelKnown, walker.Level = true, proto.Uint32(60)
	for _, q := range [][2]float32{{10, 85}, {10, 72}, {10, 60}, {10, 53}, {10, 47}, {16, 46}, {10, 53}, {10, 60}, {10, 53}} {
		walker.X, walker.Y, walker.Z = q[0], q[1], 10
		walker.PositionRevision++
		p.decide(observeSparseEncounter(t, p, o))
	}
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 1})
	d := p.decide(observeSparseEncounter(t, p, o))
	plan := settleAdvanceRoute(t, p, o, d, [3]float64{10, 10, 10}, [3]float64{10, 80, 10}, [3]float64{110, 80, 10})
	if plan["advanceTo"] != nil {
		t.Fatalf("advanced across the observed patrol path: %+v", plan)
	}
	if plan["frontierPull"] != fallbackGUID(patrol) || plan["phase"] != "pulling_frontier_blocker" {
		t.Fatalf("want the patrol whose path blocks the advance chosen for a pull: %+v", plan)
	}
	expectPatrolAmbush(t, p, o, fallbackGUID(patrol))
}

// Grommash, review of 870: Joel's 60 s starts when combat ends, not when the
// ambush child starts. With the idle budget already spent, the ambush ends at
// once although ambush_child_ms (50 s) has not passed, and the next attempt
// surveys firing points against where the patrol stands.
func TestLeaderPlanEndsAnAmbushWhenTheIdleBudgetIsSpent(t *testing.T) {
	host, err := behavior.NewSession(context.Background(), fallbackSession,
		strings.Replace(rangedRouteSource(t, ""), "idle_budget_ms=60000", "idle_budget_ms=15000", 1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	delete(o.Targets, fallbackGUID(fallbackNPC))
	o.Players["3"].X = 12
	patrol := uint64(0xf130002c37000003)
	addFallbackTarget(o, patrol, 0, 1000)
	walker := o.Targets[fallbackGUID(patrol)]
	walker.FactionTemplateHostileToSelf = proto.Bool(true)
	walker.LevelKnown, walker.Level = true, proto.Uint32(60)
	for _, q := range [][2]float32{{10, 85}, {10, 72}, {10, 60}, {10, 53}, {10, 47}, {16, 46}, {10, 53}, {10, 60}, {10, 53}} {
		walker.X, walker.Y, walker.Z = q[0], q[1], 10
		walker.PositionRevision++
		p.decide(observeSparseEncounter(t, p, o))
	}
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 45, "maxAdvances": 0})
	var plan map[string]any
	watchdog, surveyed := false, false
	for i := 0; i < 60 && !surveyed; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		sig, _ := d.Output["action"].(map[string]any)
		if sig != nil && sig["capability"] == "send_party_message" {
			id, err := p.host.ReserveAction(d)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id,
				Outcome: behavior.ActionSettledUnverified, Payload: map[string]any{"capability": "send_party_message", "policy_request_id": d.Output["actionRequestId"], "transport_written": true}}}); err != nil {
				t.Fatal(err)
			}
		}
		if task, _ := d.Output["task"].(map[string]any); task["kind"] == "clear_area" {
			plan, _ = task["plan"].(map[string]any)
		}
		if planHistoryHas(plan, "pull_child_watchdog", "") {
			watchdog = true
		}
		if watchdog && sig != nil && sig["capability"] == "ground_layers" {
			surveyed = true
		}
	}
	if !watchdog || !surveyed {
		t.Fatalf("want the ambush ended on the idle budget and a firing-point survey (watchdog=%v surveyed=%v): %+v", watchdog, surveyed, plan)
	}
}

func expiredPatrolPlan(t *testing.T, neighbor bool) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse, *actionsv1.EncounterCreature) {
	t.Helper()
	host, err := behavior.NewSession(context.Background(), fallbackSession,
		strings.Replace(rangedRouteSource(t, ""), "idle_budget_ms=60000", "idle_budget_ms=15000", 1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)].X = 110
	o.Players["3"].X = 12
	patrol := uint64(0xf130002c37000003)
	addFallbackTarget(o, patrol, 0, 1000)
	walker := o.Targets[fallbackGUID(patrol)]
	walker.FactionTemplateHostileToSelf = proto.Bool(true)
	walker.LevelKnown, walker.Level = true, proto.Uint32(60)
	if neighbor {
		addFallbackTarget(o, patrol+1, 0, 1000)
	}
	for _, y := range []float32{85, 72, 60, 53, 47, 53, 60} {
		if neighbor {
			second := o.Targets[fallbackGUID(patrol+1)]
			second.X, second.Y, second.Z = 10, y+3.2, 10
			second.PositionRevision++
			second.FactionTemplateHostileToSelf = proto.Bool(true)
			second.LevelKnown, second.Level = true, proto.Uint32(60)
		}
		walker.X, walker.Y, walker.Z = 10, y, 10
		walker.PositionRevision++
		p.decide(observeSparseEncounter(t, p, o))
	}
	delete(o.Targets, fallbackGUID(patrol)) // Out of sight on its loop.
	delete(o.Targets, fallbackGUID(patrol+1))
	return p, o, walker
}

// West-05, 04:44. A second patrol stopped each walk seven yards into
// the first unseen patrol's lane. Gather immediately retreated from it.
// A landing inside that lane is also unsafe when the distance cap stops us.
func TestExpiredPatrolHoldDoesNotPermitRestInTheLane(t *testing.T) {
	for _, neighbor := range []bool{true, false} {
		t.Run(fmt.Sprintf("second_patrol_%t", neighbor), func(t *testing.T) {
			p, o, _ := expiredPatrolPlan(t, neighbor)
			other := uint64(0xf130002c37000005)
			addFallbackTarget(o, other, 0, 1000)
			n := o.Targets[fallbackGUID(other)]
			n.X, n.Y, n.Z = -110, 10, 10
			n.FactionTemplateHostileToSelf = proto.Bool(true)
			n.LevelKnown, n.Level = true, proto.Uint32(60)
			waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 1})
			d := p.decide(observeSparseEncounter(t, p, o))
			plan := settleAdvanceRoute(t, p, o, d, [3]float64{10, 10, 10}, [3]float64{10, 80, 10}, [3]float64{110, 80, 10})
			if !planHistoryHas(plan, "patrol_hold_expired", "") || plan["advanceTo"] != nil || plan["phase"] == "advancing_anchor" {
				t.Fatalf("would advance to an immediate retreat: %v, %v", plan["advanceTo"], plan["history"])
			}
			d = p.decide(observeSparseEncounter(t, p, o))
			plan = settleAdvanceRoute(t, p, o, d, [3]float64{10, 10, 10}, [3]float64{-110, 10, 10})
			to, _ := plan["advanceTo"].(map[string]any)
			var towards any
			for _, event := range plan["history"].([]any) {
				if h := event.(map[string]any); h["event"] == "advance_route" {
					towards = h["towards"]
				}
			}
			if towards != fallbackGUID(other) || to == nil || to["x"].(float64) >= 0 || plan["phase"] != "advancing_anchor" {
				t.Fatalf("safe alternate lost its only advance: %v", plan)
			}
		})
	}
}

// Grommash, review of 870: when the hold for an unseen blocking patrol runs
// out, the plan must not skip its only frontier target into
// nothing_left_to_advance_toward. It walks on past the patrol's recorded
// path; the mid-walk check stops it where the patrol shows up.
func TestLeaderPlanWalksPastAnUnseenPatrolWhenTheHoldRunsOut(t *testing.T) {
	p, o, walker := expiredPatrolPlan(t, false)
	patrol := uint64(0xf130002c37000003)
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 1})
	d := p.decide(observeSparseEncounter(t, p, o))
	// Turning at 70 leaves 40 yards to clear the 33-yard patrol margin
	// before the 100-yard cap. The previous turn at 80 is covered above.
	plan := settleAdvanceRoute(t, p, o, d, [3]float64{10, 10, 10}, [3]float64{10, 70, 10}, [3]float64{110, 70, 10})
	if plan["result"] != nil || !planHistoryHas(plan, "patrol_hold_expired", "") {
		t.Fatalf("want the hold ended on the idle budget, not the plan: %+v", plan)
	}
	to, _ := plan["advanceTo"].(map[string]any)
	if to == nil || to["x"].(float64) < 43 || plan["phase"] != "advancing_anchor" {
		t.Fatalf("want an advance past the unseen patrol's path: %+v", plan)
	}
	// DMW 16 Dec 00:3x: the mid-walk check then cancelled that walk at the
	// same unseen patrol's recorded path. While the patrol stays unseen it is
	// passed (plan.patrolPassed, shared with the pull-first patrols of 884).
	for i := 0; i < 4; i++ {
		plan = planOf(t, p.decide(observeSparseEncounter(t, p, o)).Output)
		if planHistoryHas(plan, "advance_blocked_mid_walk", "") {
			t.Fatalf("want the walk past the unseen patrol kept: %+v", plan["history"])
		}
	}
	// Seen again, the patrol stops the walk where it shows up.
	walker.X, walker.Y, walker.Z = 10, 53, 10
	walker.PositionRevision++
	o.Targets[fallbackGUID(patrol)] = walker
	blocked := false
	for i := 0; i < 4 && !blocked; i++ {
		plan = planOf(t, p.decide(observeSparseEncounter(t, p, o)).Output)
		blocked = planHistoryHas(plan, "advance_blocked_mid_walk", "")
	}
	if !blocked {
		t.Fatalf("want the walk stopped once the patrol is seen again: %+v", plan["history"])
	}
}

// DMW 15 Dec 21:45: random-movement wanderers (observed span 15-19 yd) were
// recorded as patrols; their zones and avoid rules held a real ambush for
// minutes. A creature whose walked positions span under
// patrol_min_span_yards is not a patrol.
func TestLeaderPlanDoesNotTreatAWandererAsAPatrol(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	delete(o.Targets, fallbackGUID(fallbackNPC))
	o.Players["3"].X = 12
	wanderer := uint64(0xf130002c37000003)
	addFallbackTarget(o, wanderer, 0, 1000)
	walker := o.Targets[fallbackGUID(wanderer)]
	walker.FactionTemplateHostileToSelf = proto.Bool(true)
	walker.LevelKnown, walker.Level = true, proto.Uint32(60)
	for _, q := range [][2]float32{{10, 60}, {10, 53}, {10, 47}, {16, 46}, {10, 53}, {10, 60}, {10, 53}} {
		walker.X, walker.Y, walker.Z = q[0], q[1], 10
		walker.PositionRevision++
		p.decide(observeSparseEncounter(t, p, o))
	}
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 45, "maxAdvances": 0})
	for i := 0; i < 4; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		out := fmt.Sprint(d.Output)
		if strings.Contains(out, "patrol_ambush_planned") || strings.Contains(out, "anchor_in_patrol_path") {
			t.Fatal("a 15 yd wanderer was handled as a patrol", d.Output)
		}
	}
}

// Grommash, review of 869: a slow real patrol seen for only a few samples
// (15 yd so far, under the 35 yd patrol span) is still a danger zone. An
// advance across the route it is walking is not planned, though it is not
// yet a patrol for the ambush or the avoid list.
func TestLeaderPlanKeepsAShortObservedPatrolAsADangerZone(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)].X = 110
	o.Players["3"].X = 12
	patrol := uint64(0xf130002c37000003)
	addFallbackTarget(o, patrol, 0, 1000)
	walker := o.Targets[fallbackGUID(patrol)]
	walker.FactionTemplateHostileToSelf = proto.Bool(true)
	walker.LevelKnown, walker.Level = true, proto.Uint32(60)
	for _, y := range []float32{70, 65, 60, 55} {
		walker.X, walker.Y, walker.Z = 10, y, 10
		walker.PositionRevision++
		p.decide(observeSparseEncounter(t, p, o))
	}
	delete(o.Targets, fallbackGUID(patrol))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 1})
	d := p.decide(observeSparseEncounter(t, p, o))
	plan := settleAdvanceRoute(t, p, o, d, [3]float64{10, 10, 10}, [3]float64{10, 80, 10}, [3]float64{110, 80, 10})
	// Its zone (aggro 20 + 3 + patrol margin 10) reaches y 22 from y 55.
	if to, _ := plan["advanceTo"].(map[string]any); to != nil && to["y"].(float64) > 22.5 {
		t.Fatalf("an advance was planned into a short-observed patrol's path: %v", to)
	}
	if out := fmt.Sprint(plan); strings.Contains(out, "patrol_ambush_planned") {
		t.Fatalf("a 15 yd patrol was ambushed: %+v", plan)
	}
}
