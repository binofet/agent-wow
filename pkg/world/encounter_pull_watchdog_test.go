package world

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// Live in Dire Maul West a ranged_pull child sat for minutes after a confirmed
// cast GO whose target never came, and the clear plan waited on it forever.
// The plan cancels its own stuck pull child and keeps going; that is not an
// owner cancel, so the plan does not end.
func TestLeaderPlanCancelsAStuckPullChildAndContinues(t *testing.T) {
	source := strings.Replace(readEncounterBundle(t), "pull_child_ms=45000", "pull_child_ms=1", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, withClassModules(source))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "clear1", "spellId": 3018, "settleMs": 0})
	o.Players["3"].X = 12
	settleSignal(t, p, p.decide(observeSparseEncounter(t, p, o)), behavior.ActionSettledUnverified) // mark
	settleSignal(t, p, p.decide(observeSparseEncounter(t, p, o)), behavior.ActionSettledUnverified) // pull announcement
	p.decide(observeSparseEncounter(t, p, o))
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if task, _ := out["task"].(map[string]any); task == nil || task["kind"] != "ranged_pull" {
		t.Fatalf("want the pull child: %+v", out)
	}
	// The child never finishes; the plan's watchdog cancels it.
	var plan map[string]any
	for i := 0; i < 6; i++ {
		time.Sleep(5 * time.Millisecond)
		out = p.decide(observeSparseEncounter(t, p, o)).Output
		if plan = planOf(t, out); plan["child"] == nil {
			break
		}
	}
	fired := false
	for _, h := range plan["history"].([]any) {
		if e, _ := h.(map[string]any); e["event"] == "pull_child_watchdog" {
			fired = true
		}
	}
	if !fired || plan["child"] != nil || plan["stage"] == "end" || plan["result"] != nil {
		t.Fatalf("stuck pull child was not canceled, or the plan ended: %+v", plan)
	}
}

// Khadgar, DMW 16 Dec 03:24: each retry of a pull child that timed out cost
// 50 s. After one timeout on a target the plan skips it and goes on.
func TestLeaderPlanSkipsATargetWhosePullTimedOut(t *testing.T) {
	host, err := behavior.NewSession(context.Background(), fallbackSession,
		strings.Replace(rangedRouteSource(t, ""), "pull_child_ms=45000", "pull_child_ms=0", 1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "clear1", "spellId": 3018, "settleMs": 0})
	o.Players["3"].X = 12
	settleSignal(t, p, p.decide(observeSparseEncounter(t, p, o)), behavior.ActionSettledUnverified) // mark
	settleSignal(t, p, p.decide(observeSparseEncounter(t, p, o)), behavior.ActionSettledUnverified) // pull announcement
	p.decide(observeSparseEncounter(t, p, o))
	var plan map[string]any
	for i := 0; i < 60; i++ {
		time.Sleep(5 * time.Millisecond)
		d := p.decide(observeSparseEncounter(t, p, o))
		// The pull's own movement hold and the abort message settle; the
		// pull itself never comes.
		if a, _ := d.Output["action"].(map[string]any); a != nil && (a["capability"] == "send_party_message" || a["capability"] == "movement_owner") {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
		plan = planOf(t, d.Output)
		if planHistoryHas(plan, "target_skipped_after_timeout", "") {
			break
		}
	}
	if !planHistoryHas(plan, "pull_child_watchdog", "") || !planHistoryHas(plan, "target_skipped_after_timeout", "") {
		t.Fatalf("want the timed-out target skipped: %+v", plan)
	}
}

// DMW 16 Dec 03:21-03:32: a plan that had ended walked home with a go_to child
// the body could never finish (every body input refused). The plan sat at
// stage "end" for 11 minutes, so the driver never started the next one. A
// walk home is bounded by end_home_ms: the plan cancels it and stops waiting
// on it (an ended plan then retires where the body stands; otherwise the
// failed return counts toward anchor_unreachable).
func TestLeaderPlanBoundsAStalledWalkHome(t *testing.T) {
	source := strings.Replace(rangedRouteSource(t, ""), "end_home_ms=30000", "end_home_ms=1", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, source)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "party_pull", "id": "away", "targetGuid": fallbackGUID(fallbackNPC), "spellId": 3018, "settleMs": 10000, "markIcon": 0})
	o.Players["3"].X = 12
	settleSignal(t, p, p.decide(observeSparseEncounter(t, p, o)), behavior.ActionSettledUnverified)
	p.decide(observeSparseEncounter(t, p, o))
	// The body stands 20 yd from the anchor and never moves: every walk home stalls.
	o.Players["4"].X = 30
	sawHome := false
	var out map[string]any
	for i := 0; i < 200; i++ {
		time.Sleep(2 * time.Millisecond)
		d := p.decide(observeSparseEncounter(t, p, o))
		if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "instance_entry_status" {
			rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
		}
		out = d.Output
		if task := taskStatus(t, out); task != nil && task["kind"] == "go_to" {
			sawHome = true
		}
		if planHistoryHas(planOf(t, out), "end_home_timed_out", "") {
			break
		}
	}
	plan := planOf(t, out)
	if !sawHome || !planHistoryHas(plan, "end_home_timed_out", "") || plan["phase"] == "returning_to_anchor" {
		t.Fatalf("want the stalled walk home canceled and the plan moving on: sawHome %v %+v", sawHome, plan)
	}
}

// Khadgar, review of 903: the walk-home bound is wall time, and 901 lets the
// tank lead by ~180 yd. A walk home still closing on the anchor restarts the
// clock; only a stalled one is canceled.
func TestLeaderPlanKeepsAWalkHomeThatCloses(t *testing.T) {
	source := strings.Replace(rangedRouteSource(t, ""), "end_home_ms=30000", "end_home_ms=1", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, source)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "party_pull", "id": "away", "targetGuid": fallbackGUID(fallbackNPC), "spellId": 3018, "settleMs": 10000, "markIcon": 0})
	o.Players["3"].X = 12
	settleSignal(t, p, p.decide(observeSparseEncounter(t, p, o)), behavior.ActionSettledUnverified)
	p.decide(observeSparseEncounter(t, p, o))
	o.Players["4"].X = 160
	walking := 0
	var plan map[string]any
	for i := 0; i < 60 && o.Players["4"].X > 20; i++ {
		time.Sleep(2 * time.Millisecond)
		d := p.decide(observeSparseEncounter(t, p, o))
		if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "instance_entry_status" {
			rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
		}
		if task := taskStatus(t, d.Output); task != nil && task["kind"] == "go_to" {
			walking++
			// The walk closes 3 yd on the anchor each tick.
			o.Players["4"].X -= 3
			o.Players["4"].PositionRevision++
		}
		plan = planOf(t, d.Output)
		if planHistoryHas(plan, "end_home_timed_out", "") {
			break
		}
	}
	if walking < 5 || planHistoryHas(plan, "end_home_timed_out", "") {
		t.Fatalf("a walk home still closing on the anchor was canceled (walked %d ticks): %+v", walking, plan)
	}
}

// Khadgar, review of 903: a target skipped after a timed-out pull is tried
// again after timeout_skip_ms, like bossTries.
func TestLeaderPlanTimeoutSkipDecays(t *testing.T) {
	src := strings.Replace(rangedRouteSource(t, ""), "pull_child_ms=45000", "pull_child_ms=0", 1)
	src = strings.Replace(src, "timeout_skip_ms=120000", "timeout_skip_ms=1", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "clear1", "spellId": 3018, "settleMs": 0})
	o.Players["3"].X = 12
	settleSignal(t, p, p.decide(observeSparseEncounter(t, p, o)), behavior.ActionSettledUnverified) // mark
	settleSignal(t, p, p.decide(observeSparseEncounter(t, p, o)), behavior.ActionSettledUnverified) // pull announcement
	p.decide(observeSparseEncounter(t, p, o))
	var plan map[string]any
	for i := 0; i < 80; i++ {
		time.Sleep(3 * time.Millisecond)
		d := p.decide(observeSparseEncounter(t, p, o))
		if a, _ := d.Output["action"].(map[string]any); a != nil && (a["capability"] == "send_party_message" || a["capability"] == "movement_owner") {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
		plan = planOf(t, d.Output)
		if planHistoryHas(plan, "timeout_skip_expired", "") {
			break
		}
	}
	if !planHistoryHas(plan, "target_skipped_after_timeout", "") || !planHistoryHas(plan, "timeout_skip_expired", "") {
		t.Fatalf("want the timed-out skip to expire: %+v", plan)
	}
}

// Khadgar, DMW 16 Dec 14:30-14:37: every timed skip expired before the last
// target was skipped, so the area never ran empty and the plan never
// advanced out of a pocket where no pull worked. A timed skip now lasts
// until an advance has been tried after it.
func TestLeaderPlanTimeoutSkipWaitsForAnAdvance(t *testing.T) {
	src := strings.Replace(rangedRouteSource(t, ""), "pull_child_ms=45000", "pull_child_ms=0", 1)
	src = strings.Replace(src, "timeout_skip_ms=120000", "timeout_skip_ms=1", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "clear1", "spellId": 3018, "settleMs": 0, "maxAdvances": 1})
	o.Players["3"].X = 12
	settleSignal(t, p, p.decide(observeSparseEncounter(t, p, o)), behavior.ActionSettledUnverified) // mark
	settleSignal(t, p, p.decide(observeSparseEncounter(t, p, o)), behavior.ActionSettledUnverified) // pull announcement
	p.decide(observeSparseEncounter(t, p, o))
	advanced, expiredFirst := false, false
	var plan map[string]any
	for i := 0; i < 80 && !advanced; i++ {
		time.Sleep(3 * time.Millisecond)
		d := p.decide(observeSparseEncounter(t, p, o))
		a, _ := d.Output["action"].(map[string]any)
		if a != nil && (a["capability"] == "send_party_message" || a["capability"] == "movement_owner") {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
		plan = planOf(t, d.Output)
		if a != nil && a["capability"] == "instance_entry_status" {
			advanced = true
		}
		if !advanced && planHistoryHas(plan, "timeout_skip_expired", "") {
			expiredFirst = true
			break
		}
	}
	if !planHistoryHas(plan, "target_skipped_after_timeout", "") || expiredFirst || !advanced {
		t.Fatalf("want the advance tried before the timed skip expires (expired first %v): %+v", expiredFirst, plan)
	}
}
