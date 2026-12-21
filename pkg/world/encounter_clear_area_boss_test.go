package world

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// decideSettling decides once more after settling each party message the
// decision sends (a body pull first announces the party hold).
func decideSettling(t *testing.T, p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse) behavior.Decision {
	t.Helper()
	d := p.decide(observeSparseEncounter(t, p, o))
	for i := 0; i < 3; i++ {
		a, _ := d.Output["action"].(map[string]any)
		if a == nil || a["capability"] != "send_party_message" {
			break
		}
		settleSignal(t, p, d, behavior.ActionSettledUnverified)
		d = p.decide(observeSparseEncounter(t, p, o))
	}
	return d
}

func planHistoryHas(plan map[string]any, event, reason string) bool {
	history, _ := plan["history"].([]any)
	for _, raw := range history {
		h, _ := raw.(map[string]any)
		if h["event"] == event && (reason == "" || h["reason"] == reason) {
			return true
		}
	}
	return false
}

// Live, Dire Maul West's clear_area skipped Tendris Warpwood because no
// surveyed firing point could see him, then ended with every boss alive. A
// target skipped for want of sight is now body pulled as the plan's own boss
// step child; the plan resumes clearing when that step ends.
func TestClearAreaBodyPullsATargetNoFiringPointCanSee(t *testing.T) {
	// The travel mechanic (instance-entry) is in this bundle, as live.
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	p.decide(observeSparseEncounter(t, p, o)) // own stopped anchor witness
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "clear", "spellId": 3018, "settleMs": 0, "markIcon": 0})
	o.Players["3"].X = 12
	boss := o.Targets[fallbackGUID(fallbackNPC)]
	boss.Entry = 4242
	boss.X, boss.Y = 55, 10
	settleSurvey(t, p, p.decide(observeSparseEncounter(t, p, o)), anchorFloor)
	settleSight(t, p, p.decide(observeSparseEncounter(t, p, o)), func(int) bool { return true })
	// Nothing in the lane sees it: a wider search first, also blocked here.
	settleSurvey(t, p, p.decide(observeSparseEncounter(t, p, o)), anchorFloor)
	settleSight(t, p, p.decide(observeSparseEncounter(t, p, o)), func(int) bool { return true })
	out := decideSettling(t, p, o).Output
	plan := planOf(t, out)
	if !planHistoryHas(plan, "sight_search_widened", "") {
		t.Fatalf("want the wider sight search before the body pull: %+v", plan["history"])
	}
	step, _ := plan["boss"].(map[string]any)
	if plan["result"] != nil || step == nil || step["kind"] != "boss_pull" || step["parentId"] != "clear" {
		t.Fatalf("want a body pull child instead of a skip: %+v", plan)
	}
	if !planHistoryHas(plan, "boss_step_started", "no_sight_firing_point") || planHistoryHas(plan, "target_skipped", "") {
		t.Fatalf("want the step started for want of sight, not a skip: %+v", plan["history"])
	}
	id, _ := step["id"].(string)
	if e, _ := out["engageIntent"].(map[string]any); e == nil || e["id"] != id || e["active"] != true || e["targetGuid"] != fallbackGUID(fallbackNPC) {
		t.Fatalf("want the boss engaged by the step: %+v", out["engageIntent"])
	}
	if step["phase"] != "walking_to_boss" {
		t.Fatalf("want the walk to stop yards short of the boss: %+v", step)
	}
	// The walk is the step's own child; it ends, the boss is observed dead,
	// the step pops and the clear resumes (and finds the area clear).
	waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": id + "-w2"}) // -w1: the hold signal took serial 1
	boss.Alive = proto.Bool(false)
	for i := 0; i < 8 && plan["result"] == nil; i++ {
		plan = planOf(t, decideSettling(t, p, o).Output)
	}
	if plan["result"] != "no_observed_target_in_area" || !planHistoryHas(plan, "boss_step_ended", "boss_dead") {
		t.Fatalf("want the clear resumed after the boss step: %+v", plan)
	}
}

// Illyanna's patrol at the Dire Maul West ramp needs its registered script:
// the clear hands off to that boss_script as its child step.
func illyannaClear(t *testing.T) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse, string) {
	t.Helper()
	p, o := newFallbackPolicyTest(t, ""), leaderPlanObservation()
	o.MapId = proto.Uint32(429)
	for _, pl := range o.Players {
		pl.MapId = proto.Uint32(429)
		pl.X, pl.Y, pl.Z = 96, 520, 28.6
	}
	boss := o.Targets[fallbackGUID(fallbackNPC)]
	boss.MapId, boss.Entry = proto.Uint32(429), 11488
	boss.X, boss.Y, boss.Z = 66, 530, 28.6
	p.decide(observeSparseEncounter(t, p, o)) // own stopped anchor witness
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "clear", "spellId": 3018, "settleMs": 0})
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	plan := planOf(t, out)
	step, _ := plan["boss"].(map[string]any)
	if plan["result"] != nil || step == nil || step["kind"] != "boss_script" || step["script"] != "dmw_illyanna" {
		t.Fatalf("want the registered boss script as the child step: %+v", plan)
	}
	id, _ := step["id"].(string)
	if bs, _ := out["bossScript"].(map[string]any); bs == nil || bs["id"] != id || bs["active"] != true {
		t.Fatalf("want the boss script started under the step's id: %+v", out["bossScript"])
	}
	return p, o, id
}

func TestClearAreaStartsTheRegisteredBossScript(t *testing.T) {
	illyannaClear(t)
}

// cancel_task naming the clear or its boss step ends both: the script is
// withdrawn and no plan is left behind.
func TestClearAreaCancelDuringTheBossStepCleansUpBoth(t *testing.T) {
	for _, which := range []string{"parent", "child"} {
		t.Run(which, func(t *testing.T) {
			p, o, id := illyannaClear(t)
			target := "clear"
			if which == "child" {
				target = id
			}
			waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": target})
			out := p.decide(observeSparseEncounter(t, p, o)).Output
			if bs, _ := out["bossScript"].(map[string]any); bs == nil || bs["id"] != id || bs["active"] != false {
				t.Fatalf("the boss script outlived the cancel: %+v", out["bossScript"])
			}
			plan := planOf(t, out)
			if plan["result"] != "canceled" || plan["boss"] != nil || !planHistoryHas(plan, "boss_step_ended", "canceled") {
				t.Fatalf("want both plans cancelled: %+v", plan)
			}
			if e, _ := out["engageIntent"].(map[string]any); e != nil && e["active"] == true {
				t.Fatalf("an engage order outlived the cancel: %+v", e)
			}
		})
	}
}

// DMW entrance, 15 Dec: every point within the 30 yd pull lane was behind the
// corridor wall, so the tank walked into the pack and fought in a patrol's
// lane. The wider search finds a point that sees around the corner; the tank
// pulls from there and runs back to the anchor.
func TestClearAreaPullsFromAWiderPointWhenTheLaneCannotSee(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "clear", "spellId": 3018, "settleMs": 0, "markIcon": 0})
	o.Players["3"].X = 12
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.X, npc.Y = 55, 10
	settleSurvey(t, p, p.decide(observeSparseEncounter(t, p, o)), anchorFloor)
	settleSight(t, p, p.decide(observeSparseEncounter(t, p, o)), func(int) bool { return true })
	settleSurvey(t, p, p.decide(observeSparseEncounter(t, p, o)), anchorFloor)
	settleSight(t, p, p.decide(observeSparseEncounter(t, p, o)), func(int) bool { return false })
	var plan map[string]any
	for tick := 0; tick < 6; tick++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		plan = planOf(t, d.Output)
		if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "send_party_message" {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
		if task := taskStatus(t, d.Output); task != nil && task["kind"] == "ranged_pull" {
			break
		}
	}
	if !planHistoryHas(plan, "sight_search_widened", "") {
		t.Fatalf("want the wider search: %+v", plan["history"])
	}
	fp, _ := plan["firingPoint"].(map[string]any)
	x, _ := fp["x"].(float64)
	y, _ := fp["y"].(float64)
	if fp == nil || (x-10)*(x-10)+(y-10)*(y-10) <= 29*29 {
		t.Fatalf("want a firing point beyond the normal 30 yd lane: %+v", plan)
	}
	if planHistoryHas(plan, "boss_step_started", "") {
		t.Fatalf("a target seen from the wider point is not body pulled: %+v", plan["history"])
	}
}

// DMW entrance 15 Dec (iterations 1 and 3): the body pull fought where its
// target stood, in the Ironbark patrol's lane. Once the pull is engaged the
// tank now runs it back to the anchor, so the enemies come to the party.
func TestClearAreaBodyPullBringsThePullHome(t *testing.T) {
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
	plan := planOf(t, decideSettling(t, p, o).Output)
	step, _ := plan["boss"].(map[string]any)
	id, _ := step["id"].(string)
	if step == nil || step["phase"] != "walking_to_boss" {
		t.Fatalf("want the body pull walking out: %+v", plan)
	}
	// The tank reached it and it is engaged, 40 yd from the anchor at (10,10).
	waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": id + "-w2"}) // -w1: the hold signal took serial 1
	for _, pl := range o.Players {
		if pl.Guid == fallbackSelf {
			pl.X, pl.Y = 50, 10
		}
	}
	o.Players[fallbackGUID(fallbackSelf)].X = 50
	boss.Engaged = true
	boss.AttackObservation = &actionsv1.EncounterAttackObservation{TargetKnown: true, TargetGuid: fallbackSelf, VictimKnown: true, VictimGuid: fallbackSelf}
	me := o.Players[fallbackGUID(fallbackSelf)]
	me.CombatKnown, me.InCombat = true, true
	var task map[string]any
	for i := 0; i < 6; i++ {
		out := p.decide(observeSparseEncounter(t, p, o)).Output
		plan = planOf(t, out)
		if task = taskStatus(t, out); task != nil && task["kind"] == "go_to" {
			break
		}
	}
	step, _ = plan["boss"].(map[string]any)
	d, _ := task["destination"].(map[string]any)
	if task == nil || d["x"] != float64(10) || d["y"] != float64(10) || !planHistoryHas(step, "boss_return_home", "") {
		t.Fatalf("want the tank sent back to the anchor with the pull: task=%+v step=%+v", task, step)
	}
}

// Khadgar, 16 Dec (pull-back rule): every body pull comes back into the
// healer's reach. A walk home that ends short (here cancelled, the tank still
// 40 yd out and fighting) is sent again, up to boss_return_tries walks.
func TestClearAreaBodyPullSendsTheWalkHomeAgain(t *testing.T) {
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
	step, _ := planOf(t, decideSettling(t, p, o).Output)["boss"].(map[string]any)
	id, _ := step["id"].(string)
	waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": id + "-w2"})
	o.Players[fallbackGUID(fallbackSelf)].X = 50
	boss.Engaged = true
	boss.AttackObservation = &actionsv1.EncounterAttackObservation{TargetKnown: true, TargetGuid: fallbackSelf, VictimKnown: true, VictimGuid: fallbackSelf}
	me := o.Players[fallbackGUID(fallbackSelf)]
	me.CombatKnown, me.InCombat = true, true
	walks := map[string]bool{}
	var plan map[string]any
	for i := 0; i < 16 && len(walks) < 2; i++ {
		out := p.decide(observeSparseEncounter(t, p, o)).Output
		plan = planOf(t, out)
		if task := taskStatus(t, out); task != nil && task["kind"] == "go_to" {
			tid, _ := task["id"].(string)
			if !walks[tid] {
				walks[tid] = true
				// The walk home ends where it stands: still 40 yd out.
				waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": tid})
			}
		}
	}
	step, _ = plan["boss"].(map[string]any)
	if len(walks) < 2 || !planHistoryHas(step, "boss_return_again", "") {
		t.Fatalf("want the walk home sent again: walks=%v step=%+v", walks, step)
	}
}

// DMW entrance 15 Dec (iteration 3b): every firing point's shot drew no GO,
// the target was skipped and the plan ended with it alive. A target no shot
// reaches is body pulled instead (patrol-timed, brought home).
func failEveryFiringPoint(t *testing.T, request map[string]any, before func(*fallbackPolicyTest, *actionsv1.EncounterObservationResponse)) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse, map[string]any) {
	t.Helper()
	p, o := startLeaderPlan(t, request)
	o.Targets[fallbackGUID(fallbackNPC)].Entry = 4242
	if before != nil {
		before(p, o) // the party is not gathered yet: no signal is pressed
	}
	o.Players["3"].X = 12
	var out map[string]any
	var d behavior.Decision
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
	task, _ := out["task"].(map[string]any)
	if task == nil || task["kind"] != "ranged_pull" {
		t.Fatalf("want the pull child: %+v", out)
	}
	// The shot is refused: the child ends without a GO.
	if a, _ := d.Output["action"].(map[string]any); a == nil || a["capability"] != "movement_owner" {
		d = pullAction(t, p, o, "movement_owner")
	}
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "acquire", "spell:ranged:clear1-1-1", "shot-token")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "spell:ranged:clear1-1-1", RemainingMs: 3000}
	rangedShotReceipt(t, p, pullAction(t, p, o, "cast_spell"), behavior.ActionNotDispatched, false)
	d = pullAction(t, p, o, "movement_owner")
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "release", "spell:ranged:clear1-1-1", "")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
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
		if planHistoryHas(plan, "boss_step_started", "no_firing_point_worked") || planHistoryHas(plan, "target_skipped", "no_firing_point_worked") {
			break
		}
	}
	return p, o, plan
}

func TestClearAreaBodyPullsATargetNoFiringPointReached(t *testing.T) {
	_, _, plan := failEveryFiringPoint(t, map[string]any{"task": "clear_area", "id": "clear1", "markIcon": 0}, nil)
	if !planHistoryHas(plan, "boss_step_started", "no_firing_point_worked") || planHistoryHas(plan, "target_skipped", "no_firing_point_worked") {
		t.Fatalf("want a body pull, not a skip: %+v", plan["history"])
	}
	step, _ := plan["boss"].(map[string]any)
	if step == nil || step["kind"] != "boss_pull" {
		t.Fatalf("want the body pull step: %+v", plan)
	}
}

// DMW 15 Dec 19:02: the body pull step waited on an unseen patrol for 5
// minutes. A child step whose target stays unseen ends after bossUnseenMs.
func TestClearAreaBodyPullEndsWhenItsTargetStaysUnseen(t *testing.T) {
	p, o, plan := failEveryFiringPoint(t, map[string]any{"task": "clear_area", "id": "clear1", "markIcon": 0, "bossUnseenMs": 1}, nil)
	if !planHistoryHas(plan, "boss_step_started", "no_firing_point_worked") {
		t.Fatalf("want the body pull step: %+v", plan["history"])
	}
	o.Targets[fallbackGUID(fallbackNPC)].Present = false
	// The step may already have announced the party hold (then the target
	// is gone at the engage) or still wait for it (then it is unobserved).
	ended := func() bool {
		return planHistoryHas(plan, "boss_step_ended", "boss_not_observed") || planHistoryHas(plan, "boss_step_ended", "boss_gone")
	}
	for i := 0; i < 20 && !ended(); i++ {
		time.Sleep(2 * time.Millisecond)
		d := p.decide(observeSparseEncounter(t, p, o))
		if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "send_party_message" {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
		task, _ := d.Output["task"].(map[string]any)
		if pl, _ := task["plan"].(map[string]any); pl != nil {
			plan = pl
		}
	}
	if !ended() {
		t.Fatalf("want the unseen body pull ended: %+v", plan["history"])
	}
}

// Grommash on 857 (and DMW 15 Dec 19:02): walking out after a moving patrol
// is what a patrol catches. A target with an observed patrol track is not
// body pulled for a body_pull_reasons reason; it is skipped. Its path stays
// beyond patrol_ambush_yards of the anchor, so no ambush is planned either.
func TestClearAreaDoesNotBodyPullAnObservedPatrol(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	boss := o.Targets[fallbackGUID(fallbackNPC)]
	boss.Entry = 4242
	boss.FactionTemplateHostileToSelf = proto.Bool(true)
	boss.LevelKnown, boss.Level = true, proto.Uint32(60)
	// Observed walking a path 45-60 yd from the anchor at (10,10), samples
	// patrol_sample_yards (4) apart.
	for _, x := range []float32{55, 62, 70, 78, 86, 92, 86, 78, 70, 62, 55} {
		boss.X, boss.Y = x, 10
		p.decide(observeSparseEncounter(t, p, o))
	}
	boss.X, boss.Y = 55, 10
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "clear", "spellId": 3018, "settleMs": 0, "markIcon": 0})
	o.Players["3"].X = 12
	var plan map[string]any
	for i := 0; i < 8; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		a, _ := d.Output["action"].(map[string]any)
		switch {
		case a != nil && a["capability"] == "ground_layers":
			settleSurvey(t, p, d, anchorFloor)
		case a != nil && a["capability"] == "line_of_sight":
			settleSight(t, p, d, func(int) bool { return true })
		}
		task, _ := d.Output["task"].(map[string]any)
		if pl, _ := task["plan"].(map[string]any); pl != nil {
			plan = pl
		} else if pl, _ := d.Output["plan"].(map[string]any); pl != nil {
			plan = pl
		}
		if planHistoryHas(plan, "target_skipped", "") || planHistoryHas(plan, "boss_step_started", "") {
			break
		}
	}
	if planHistoryHas(plan, "patrol_ambush_planned", "") {
		t.Fatalf("fixture error: the patrol path reached the anchor: %+v", plan["history"])
	}
	if planHistoryHas(plan, "boss_step_started", "") || !planHistoryHas(plan, "target_skipped", "no_sight_firing_point") {
		t.Fatalf("want the patrol skipped, not body pulled: %+v", plan["history"])
	}
}

// Joel, 15 Dec: never stop. DMW 22:28-22:40: a body pull waited for an
// Ironbark whose loop never leaves 80 yd of the target, until the plan ran
// out. After patrol_pass_wait_ms the body pull ends patrol_never_passes and
// the clear takes that patrol first.
func TestClearAreaPullsAPatrolThatNeverPassesFirst(t *testing.T) {
	host, err := behavior.NewSession(context.Background(), fallbackSession,
		strings.Replace(rangedRouteSource(t, ""), "patrol_pass_wait_ms=30000", "patrol_pass_wait_ms=0", 1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	// A patrol walking 15 yd east of the target, 40 yd north to 20 yd south.
	c := addPatrol(o, 70, 40)
	c.Z = 10
	var ys []float32
	for y := float32(40); y >= -20; y -= 3 {
		ys = append(ys, y)
	}
	walkPatrol(t, p, o, c, 70, ys...)
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "clear", "spellId": 3018, "settleMs": 0, "markIcon": 0})
	o.Players["3"].X = 12
	boss := o.Targets[fallbackGUID(fallbackNPC)]
	boss.Entry = 4242
	boss.X, boss.Y = 55, 10
	var plan map[string]any
	for i := 0; i < 30 && !planHistoryHas(plan, "pull_patrol_first", ""); i++ {
		d := decideSettling(t, p, o)
		if a, _ := d.Output["action"].(map[string]any); a != nil {
			switch a["capability"] {
			case "ground_layers":
				settleSurvey(t, p, d, anchorFloor)
				continue
			case "line_of_sight":
				settleSight(t, p, d, func(int) bool { return true })
				continue
			}
		}
		if task, _ := d.Output["task"].(map[string]any); task != nil {
			if pl, _ := task["plan"].(map[string]any); pl != nil {
				plan = pl
			}
		}
	}
	if !planHistoryHas(plan, "boss_step_ended", "patrol_never_passes") || !planHistoryHas(plan, "pull_patrol_first", "") {
		t.Fatalf("want the body pull ended for a patrol that never passes and the patrol taken first: %+v", plan)
	}
	for _, raw := range plan["history"].([]any) {
		if h := raw.(map[string]any); h["event"] == "pull_patrol_first" && h["targetGuid"] != fallbackGUID(clearPatrolNPC) {
			t.Fatalf("want the patrol itself pulled first: %+v", h)
		}
	}
	// DMW 16 Dec 00:26-00:29: the patrol walked out of sight, its pull ended
	// boss_not_observed, and the blocked pull waited on it again, looping.
	// While unseen it no longer holds that pull.
	delete(o.Targets, fallbackGUID(clearPatrolNPC))
	firsts := func() int {
		n := 0
		for _, raw := range plan["history"].([]any) {
			if raw.(map[string]any)["event"] == "pull_patrol_first" {
				n++
			}
		}
		return n
	}
	before := firsts()
	for i := 0; i < 40; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		if a, _ := d.Output["action"].(map[string]any); a != nil {
			switch a["capability"] {
			case "ground_layers":
				settleSurvey(t, p, d, anchorFloor)
				continue
			case "line_of_sight":
				settleSight(t, p, d, func(int) bool { return true })
				continue
			}
		}
		if task, _ := d.Output["task"].(map[string]any); task != nil {
			if pl, _ := task["plan"].(map[string]any); pl != nil {
				plan = pl
			}
		}
		if planHistoryHas(plan, "pull_first_unseen_passed", "") {
			step, _ := plan["boss"].(map[string]any)
			if step != nil && step["phase"] == "walking_to_boss" {
				break
			}
		}
	}
	if !planHistoryHas(plan, "pull_first_unseen_passed", "") {
		t.Fatalf("want the unseen patrol marked passed: %+v", plan["history"])
	}
	if firsts() != before {
		t.Fatalf("want no second patrol-first loop while it is unseen: %+v", plan["history"])
	}
}

// DMW 16 Dec 01:33-01:37: five patrols were due near a body pull, and which
// one patrol_due_at named first changed between ticks. The 30 s cap restarted
// on every change and the pull waited for minutes. The wait is timed from its
// start, whichever patrol is due.
func TestClearAreaPatrolWaitCapSurvivesAlternatingPatrols(t *testing.T) {
	host, err := behavior.NewSession(context.Background(), fallbackSession,
		strings.Replace(rangedRouteSource(t, ""), "patrol_pass_wait_ms=30000", "patrol_pass_wait_ms=60", 1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	c := addPatrol(o, 70, 40)
	c.Z = 10
	var ys []float32
	for y := float32(40); y >= -20; y -= 3 {
		ys = append(ys, y)
	}
	walkPatrol(t, p, o, c, 70, ys...)
	// A second patrol on the same lane, 5 yd east.
	const second = uint64(0xf130002c3700000a)
	addFallbackTarget(o, second, 0, 1000)
	c2 := o.Targets[fallbackGUID(second)]
	c2.FactionTemplateHostileToSelf = proto.Bool(true)
	c2.LevelKnown, c2.Level = true, proto.Uint32(60)
	c2.Z = 10
	walkPatrol(t, p, o, c2, 75, ys...)
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "clear", "spellId": 3018, "settleMs": 0, "markIcon": 0})
	o.Players["3"].X = 12
	boss := o.Targets[fallbackGUID(fallbackNPC)]
	boss.Entry = 4242
	boss.X, boss.Y = 55, 10
	var plan map[string]any
	waited := 0
	for i := 0; i < 60 && !planHistoryHas(plan, "boss_step_ended", "patrol_never_passes"); i++ {
		// Both patrols stay observed; each tick only one stands near the
		// target (the other is 200 yd off), so which one is due alternates.
		near, far := c, c2
		if i%2 == 1 {
			near, far = c2, c
		}
		near.Y = 10
		far.Y = 210
		near.PositionRevision++
		far.PositionRevision++
		d := p.decide(observeSparseEncounter(t, p, o))
		if a, _ := d.Output["action"].(map[string]any); a != nil {
			switch a["capability"] {
			case "ground_layers":
				settleSurvey(t, p, d, anchorFloor)
				continue
			case "line_of_sight":
				settleSight(t, p, d, func(int) bool { return true })
				continue
			}
		}
		if task, _ := d.Output["task"].(map[string]any); task != nil {
			if pl, _ := task["plan"].(map[string]any); pl != nil {
				plan = pl
			}
			if task["phase"] == "waiting_for_patrol_to_pass" {
				waited++
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if waited == 0 {
		t.Fatalf("the test never reached the patrol wait: %+v", plan)
	}
	if !planHistoryHas(plan, "boss_step_ended", "patrol_never_passes") {
		t.Fatalf("want the wait capped although the due patrol alternates (waited %d ticks): %+v", waited, plan["history"])
	}
}

func TestClearAreaBodyPullEndsWhenItsWalkFallsShort(t *testing.T) {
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
	plan := planOf(t, decideSettling(t, p, o).Output)
	step, _ := plan["boss"].(map[string]any)
	id, _ := step["id"].(string)
	if step == nil || step["phase"] != "walking_to_boss" {
		t.Fatalf("want the body pull walking out: %+v", plan)
	}
	// The walk ends with the tank still at the anchor, 45 yd short; no fight.
	waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": id + "-w2"}) // -w1: the hold signal took serial 1
	// DMW 16 Dec 13:22: its goal may lie off the ground mesh; one more walk
	// goes to the target's own position.
	retarget := false
	for i := 0; i < 4 && !retarget; i++ {
		plan = planOf(t, decideSettling(t, p, o).Output)
		retarget = strings.Contains(fmt.Sprint(plan["boss"]), "event:boss_walk_retarget")
	}
	if !retarget || planHistoryHas(plan, "boss_step_ended", "boss_unreachable") {
		t.Fatalf("want one more walk, to the target itself, before giving up: %+v", plan)
	}
	waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": id + "-w3"})
	ended := false
	for i := 0; i < 6 && !ended; i++ {
		plan = planOf(t, decideSettling(t, p, o).Output)
		ended = planHistoryHas(plan, "boss_step_ended", "boss_unreachable")
		if s, _ := plan["boss"].(map[string]any); s != nil && s["phase"] == "waiting_for_boss_engagement" && i > 3 {
			break
		}
	}
	if !ended {
		t.Fatalf("want the body pull ended at once as boss_unreachable: %+v", plan)
	}
}

func TestClearAreaBossScriptAttemptsSpanPlans(t *testing.T) {
	p, o, _ := illyannaClear(t) // attempt 1, plan "clear"
	waitTaskCommand(t, p, map[string]any{"task": "cancel_plan", "id": "clear"})
	p.decide(observeSparseEncounter(t, p, o))
	step := func() map[string]any {
		d := decideSettling(t, p, o)
		if a, _ := d.Output["action"].(map[string]any); a != nil {
			switch a["capability"] {
			case "ground_layers":
				settleSurvey(t, p, d, anchorFloor)
			case "line_of_sight":
				settleSight(t, p, d, func(int) bool { return true })
			}
		}
		task, _ := d.Output["task"].(map[string]any)
		plan, _ := task["plan"].(map[string]any)
		return plan
	}
	started := func(id string) bool {
		waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": id, "spellId": 3018, "settleMs": 0})
		ok := false
		for i := 0; i < 12 && !ok; i++ {
			plan := step()
			if plan != nil && plan["id"] == id {
				s, _ := plan["boss"].(map[string]any)
				ok = s != nil && s["kind"] == "boss_script"
			}
		}
		waitTaskCommand(t, p, map[string]any{"task": "cancel_plan", "id": id})
		for i := 0; i < 20 && step() != nil; i++ {
		}
		return ok
	}
	if !started("clear2") {
		t.Fatal("want the second attempt in a second plan")
	}
	if started("clear3") {
		t.Fatal("want no third start of the boss script in the same visit")
	}
	// Grommash, 889: progress elsewhere gives it one more try, so a boss is
	// never skipped for good. Another creature, seen alive, is seen dead.
	other := addPatrol(o, 140, 140)
	other.MapId = proto.Uint32(429)
	other.Z = 28.6
	if started("clear4") {
		t.Fatal("want no retry before any progress")
	}
	other.Alive = proto.Bool(false)
	if !started("clear5") {
		t.Fatal("want one more try after a kill elsewhere")
	}
	if started("clear6") {
		t.Fatal("want only one more try per kill")
	}
}

func TestClearAreaExcludedBossScriptIsNotStarted(t *testing.T) {
	p, o := newFallbackPolicyTest(t, ""), leaderPlanObservation()
	o.MapId = proto.Uint32(429)
	for _, pl := range o.Players {
		pl.MapId = proto.Uint32(429)
		pl.X, pl.Y, pl.Z = 90, 500, 28.6
	}
	boss := o.Targets[fallbackGUID(fallbackNPC)]
	boss.MapId, boss.Entry = proto.Uint32(429), 11488
	boss.X, boss.Y, boss.Z = 80, 530, 28.6
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "clear", "spellId": 3018, "settleMs": 0, "excludeEntries": []any{11488}})
	plan := planOf(t, p.decide(observeSparseEncounter(t, p, o)).Output)
	if step, _ := plan["boss"].(map[string]any); step != nil {
		t.Fatalf("want no boss step for an excluded entry: %+v", plan)
	}
}

// Grommash, review of 929: the body pull's walk to stopYards had no pack
// check. A pack 12 yd beside the way to the target refuses that body pull
// before it is engaged, through the same way_clear helper as the intercept.
func TestClearAreaBodyPullRefusesAWalkPastAnotherPack(t *testing.T) {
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
	// A pack beside the way, 19 yd from the target (not with it), 32 yd from the tank.
	const pack = 0xf130002cca000777
	addFallbackTarget(o, pack, 0, 1000)
	q := o.Targets[fallbackGUID(pack)]
	q.FactionTemplateHostileToSelf = proto.Bool(true)
	q.LevelKnown, q.Level = true, proto.Uint32(60)
	q.X, q.Y, q.Z = 40, 22, boss.Z
	q.Protected = true
	settleSight(t, p, p.decide(observeSparseEncounter(t, p, o)), func(int) bool { return true })
	var all string
	var last string
	for i := 0; i < 12; i++ {
		last = fmt.Sprint(planOf(t, decideSettling(t, p, o).Output))
		all += last
	}
	t.Logf("starts %d blocked %d skipped %v", strings.Count(last, "event:boss_step_started"), strings.Count(last, "reason:boss_way_blocked"), strings.Contains(last, "target_skipped"))
	if !strings.Contains(all, "reason:boss_way_blocked") || strings.Contains(all, "event:boss_engaged") {
		t.Fatalf("want the body pull refused before its engage, the walk passes a pack: %s", all[max(0, len(all)-1500):])
	}
}

// Gazlowe, 931 follow-up: one danger policy. The routes use the creature
// clearances' level-adjusted radius (movement-points.lua), so way_clear reads
// the same regions instead of a flat 23 yd. A level 66 pack 25 yd beside the
// body pull's way (a 26 yd clearance for the level 60 tank) refuses it.
func TestBodyPullWayUsesTheLevelAdjustedClearance(t *testing.T) {
	module, err := os.ReadFile("../../behaviors/movement-points.lua")
	if err != nil {
		t.Fatal(err)
	}
	p := newRangedRoutePolicy(t, "local encounter_movement_points=(function()\n"+string(module)+"\nend)()\n")
	o := leaderPlanObservation()
	self := o.Players[fallbackGUID(fallbackSelf)]
	self.MapKnown, self.MapId = true, o.MapId
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "clear", "spellId": 3018, "settleMs": 0, "markIcon": 0})
	o.Players["3"].X = 12
	boss := o.Targets[fallbackGUID(fallbackNPC)]
	boss.Entry = 4242
	boss.X, boss.Y = 55, 10
	settleSurvey(t, p, p.decide(observeSparseEncounter(t, p, o)), anchorFloor)
	settleSight(t, p, p.decide(observeSparseEncounter(t, p, o)), func(int) bool { return true })
	settleSurvey(t, p, p.decide(observeSparseEncounter(t, p, o)), anchorFloor)
	const pack = 0xf130002cca000777
	addFallbackTarget(o, pack, 0, 1000)
	q := o.Targets[fallbackGUID(pack)]
	q.FactionTemplateHostileToSelf = proto.Bool(true)
	q.LevelKnown, q.Level = true, proto.Uint32(66)
	q.X, q.Y, q.Z = 40, 35, boss.Z
	q.MapKnown, q.MapId, q.PositionKnown, q.Attackable = true, o.MapId, true, true
	q.Protected = true
	settleSight(t, p, p.decide(observeSparseEncounter(t, p, o)), func(int) bool { return true })
	var all string
	for i := 0; i < 12; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "send_party_message" {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
		all += fmt.Sprint(d.Output["task"])
	}
	if !strings.Contains(all, "reason:boss_way_blocked") || strings.Contains(all, "event:boss_engaged") {
		t.Fatalf("want the walk past the level 66 pack refused: %s", all[max(0, len(all)-1500):])
	}
}

// DMW 16 Dec 16:18 wipe: the party was already fighting when the tank's
// walk ended short, and the step ended boss_unreachable 3 s into the fight.
// A fight the party is in is the step's fight: it does not end unreachable.
func TestClearAreaBodyPullKeepsItsStepWhenThePartyIsFighting(t *testing.T) {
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
	plan := planOf(t, decideSettling(t, p, o).Output)
	step, _ := plan["boss"].(map[string]any)
	id, _ := step["id"].(string)
	if step == nil || step["phase"] != "walking_to_boss" {
		t.Fatalf("want the body pull walking out: %+v", plan)
	}
	waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": id + "-w2"})
	for i := 0; i < 4 && !strings.Contains(fmt.Sprint(plan["boss"]), "event:boss_walk_retarget"); i++ {
		plan = planOf(t, decideSettling(t, p, o).Output)
	}
	// A party member is in combat (something came to the party) as the
	// second walk ends short.
	o.Players["3"].CombatKnown, o.Players["3"].InCombat = true, true
	waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": id + "-w3"})
	for i := 0; i < 6; i++ {
		plan = planOf(t, decideSettling(t, p, o).Output)
	}
	if planHistoryHas(plan, "boss_step_ended", "boss_unreachable") {
		t.Fatalf("want the step kept while the party is fighting: %+v", plan)
	}
	if s, _ := plan["boss"].(map[string]any); s == nil || s["phase"] != "fighting_boss" {
		t.Fatalf("want the step fighting: %+v", plan)
	}
}

// The group may spread around the wait point. The leader needs to start
// close enough to meet the patrol during its short eastward pass.
func TestRavenoakStageDistance(t *testing.T) {
	for _, tc := range []struct {
		name string
		x, y float32
		walk bool
	}{
		{"previousFight", 99.6, 512.6, true}, {"edge", 99, 520, false}, {"outside", 99.01, 520, true}, {"center", 96, 520, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
			o.MapId = proto.Uint32(429)
			for _, u := range o.Players {
				u.MapId = o.MapId
				u.X, u.Y, u.Z = tc.x, tc.y, 28.6
			}
			boss := o.Targets[fallbackGUID(fallbackNPC)]
			boss.MapId, boss.Entry = o.MapId, 11488
			boss.X, boss.Y, boss.Z = tc.x-30, tc.y+10, 28.6
			p.decide(observeSparseEncounter(t, p, o))
			waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "clear", "spellId": 3018, "settleMs": 0})
			out := p.decide(observeSparseEncounter(t, p, o)).Output
			plan := planOf(t, out)
			step, _ := plan["boss"].(map[string]any)
			if step["kind"] != "boss_script" || (step["stage"] == "script_walk") != tc.walk {
				t.Fatalf("stage %v task %v", step, out["task"])
			}
			if tc.walk {
				if bs, _ := out["bossScript"].(map[string]any); bs["active"] == true {
					t.Fatal("script armed before arrival")
				}
			}
		})
	}
}
