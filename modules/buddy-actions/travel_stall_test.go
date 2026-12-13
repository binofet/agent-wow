package buddyactions

import (
	"context"
	"strings"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
)

type stallRig struct {
	pos      position
	clock    time.Time
	combat   bool
	owned    bool
	attempts []*actionsv1.TravelToRequest
	reply    func(n int, r *actionsv1.TravelToRequest, rig *stallRig) string
}

func (rig *stallRig) host() travelStallHost {
	return travelStallHost{
		attempt: func(_ context.Context, r *actionsv1.TravelToRequest) (*actionsv1.State, error) {
			rig.attempts = append(rig.attempts, r)
			return &actionsv1.State{Reason: rig.reply(len(rig.attempts), r, rig)}, nil
		},
		position: func() (position, bool) { return rig.pos, rig.owned },
		inCombat: func() bool { return rig.combat },
		now:      func() time.Time { return rig.clock },
		wait: func(_ context.Context, d time.Duration) error {
			rig.clock = rig.clock.Add(d)
			return nil
		},
	}
}

// Live 2026-12-13 10:34-10:48, tank at (90,443) map 429, out of combat: every
// go_to was accepted and nothing moved for fourteen minutes; each attempt ended
// with "idle motion current prior report unavailable: body input report:
// own_movement_rate_ack_pending ...". The body-side latch now clears within
// seconds; the same TravelTo must still be trying when it does.
func TestStalledTravelReplansUntilTheBodyMovesAgain(t *testing.T) {
	goal := &actionsv1.TravelToRequest{Token: "t", MapId: 429, X: 82, Y: 436, Z: -32}
	rig := &stallRig{pos: position{x: 90, y: 443, z: -32}, clock: time.Unix(100, 0), owned: true}
	rig.reply = func(n int, r *actionsv1.TravelToRequest, rig *stallRig) string {
		if n < 3 {
			return "exploration_idle_scope_unavailable"
		}
		rig.pos = position{x: r.X, y: r.Y, z: r.Z}
		return "exploration_within_distance"
	}
	first := &actionsv1.State{Reason: "exploration_idle_scope_unavailable"}
	state, err, steps := recoverStalledTravel(context.Background(), rig.host(), goal, first, nil)
	if err != nil || state.Reason != "exploration_within_distance" || rig.pos.x != 82 {
		t.Fatal("travel did not recover by itself:", state, err, steps)
	}
	want := []string{
		"replan(after exploration_idle_scope_unavailable)=exploration_idle_scope_unavailable",
		"replan(after exploration_idle_scope_unavailable)=exploration_idle_scope_unavailable",
		"replan(after exploration_idle_scope_unavailable)=exploration_within_distance",
	}
	if strings.Join(steps, "|") != strings.Join(want, "|") {
		t.Fatal("each step must be reported:", steps)
	}
}

// With no observed progress for the stall window the ladder leaves the line:
// three yards left of the goal bearing, then right, each followed by a replan,
// and it ends by saying it is exhausted instead of going quiet.
func TestStalledTravelSidestepsAfterTheWindowAndReportsExhaustion(t *testing.T) {
	goal := &actionsv1.TravelToRequest{Token: "t", MapId: 429, X: 10, Y: 0, Z: 5, ArrivalDistance: 3}
	rig := &stallRig{pos: position{x: 0, y: 0, z: 5}, clock: time.Unix(100, 0), owned: true}
	rig.reply = func(int, *actionsv1.TravelToRequest, *stallRig) string { return "exploration_navigation_unavailable" }
	state, err, steps := recoverStalledTravel(context.Background(), rig.host(), goal,
		&actionsv1.State{Reason: "exploration_navigation_unavailable"}, nil)
	if err != nil || state.Reason != "exploration_navigation_unavailable" {
		t.Fatal(state, err)
	}
	var kinds []string
	for _, s := range steps {
		kind, _, _ := strings.Cut(s, "(")
		kinds = append(kinds, kind)
	}
	if got := strings.Join(kinds, ","); got != "replan,replan,replan,sidestep_left,replan,sidestep_right,replan,exhausted" {
		t.Fatal("ladder order:", got, steps)
	}
	if len(steps) > stallMaxSteps+2 || rig.clock.Sub(time.Unix(100, 0)) > stallBudget {
		t.Fatal("ladder is not bounded", steps, rig.clock)
	}
	var left, right *actionsv1.TravelToRequest
	for _, r := range rig.attempts {
		switch {
		case r.Y == stallSidestepYards:
			left = r
		case r.Y == -stallSidestepYards:
			right = r
		}
	}
	if left == nil || right == nil || left.X != 0 || left.ArrivalDistance != 1 || left.Token != "t" || left.MapId != 429 {
		t.Fatal("sidesteps are not three yards either side of the goal line", rig.attempts)
	}
	if goal.Y != 0 || goal.ArrivalDistance != 3 {
		t.Fatal("the caller's destination was changed")
	}
}

func TestStallRecoveryNeverOverridesAStopNewerInstructionOrCombat(t *testing.T) {
	goal := &actionsv1.TravelToRequest{Token: "t", MapId: 429, X: 10}
	for _, tc := range []struct {
		name  string
		first string
		setup func(*stallRig)
		steps string
	}{
		{"arrived", "exploration_within_distance", func(*stallRig) {}, ""},
		{"newer instruction", "exploration_interrupted_by_controller_change", func(*stallRig) {}, ""},
		{"cancelled", "exploration_canceled_or_time_limit", func(*stallRig) {}, ""},
		{"lease gone", "exploration_navigation_unavailable", func(r *stallRig) { r.owned = false }, ""},
		{"in combat", "exploration_navigation_unavailable", func(r *stallRig) { r.combat = true }, "held_in_combat"},
		{"other controller reason", "follow_navigation_replan_wait", func(*stallRig) {}, ""},
		// Custody: a refused or uncertain write is never replayed by this ladder.
		{"uncertain write", "exploration_motion_or_spell_unconfirmed", func(*stallRig) {}, ""},
		{"definite refusal", "exploration_movement_not_dispatched", func(*stallRig) {}, ""},
		{"speed check", "exploration_observed_run_speed_changed", func(*stallRig) {}, ""},
		{"precision", "exploration_navigation_endpoint_outside_arrival_distance", func(*stallRig) {}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := &stallRig{clock: time.Unix(100, 0), owned: true}
			rig.reply = func(int, *actionsv1.TravelToRequest, *stallRig) string { return "exploration_navigation_unavailable" }
			tc.setup(rig)
			state, err, steps := recoverStalledTravel(context.Background(), rig.host(), goal, &actionsv1.State{Reason: tc.first}, nil)
			if err != nil || state.Reason != tc.first || len(rig.attempts) != 0 || strings.Join(steps, ",") != tc.steps {
				t.Fatal("recovery acted where it must not:", state, steps, len(rig.attempts))
			}
		})
	}
	// A stop arriving mid-ladder ends it at once.
	rig := &stallRig{clock: time.Unix(100, 0), owned: true}
	rig.reply = func(n int, _ *actionsv1.TravelToRequest, rig *stallRig) string {
		rig.owned = false
		return "exploration_navigation_unavailable"
	}
	_, _, steps := recoverStalledTravel(context.Background(), rig.host(), goal, &actionsv1.State{Reason: "exploration_navigation_unavailable"}, nil)
	if len(rig.attempts) != 1 || len(steps) != 1 {
		t.Fatal("ladder continued after the lease was released", steps)
	}
	unconfirmed := &actionsv1.State{Reason: "exploration_navigation_unavailable", MotionUnconfirmed: true}
	rig = &stallRig{clock: time.Unix(100, 0), owned: true}
	if _, _, steps := recoverStalledTravel(context.Background(), rig.host(), goal, unconfirmed, nil); len(steps) != 0 || len(rig.attempts) != 0 {
		t.Fatal("ladder ran over an unconfirmed motion")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rig = &stallRig{clock: time.Unix(100, 0), owned: true}
	if _, _, steps := recoverStalledTravel(ctx, rig.host(), goal, &actionsv1.State{Reason: "exploration_navigation_unavailable"}, nil); len(steps) != 0 {
		t.Fatal("ladder ran on a cancelled call")
	}
}

// Progress resets the ladder: a long route that keeps advancing is never
// treated as stalled, however many legs it takes.
func TestObservedProgressResetsTheLadder(t *testing.T) {
	stall := &travelStall{}
	now := time.Unix(0, 0)
	stall.observe(now, position{})
	now = now.Add(4 * time.Second)
	if step := stall.next(now); step != "sidestep_left" {
		t.Fatal(step)
	}
	stall.observe(now, position{x: 1})
	if step := stall.next(now.Add(time.Second)); step != "replan" || stall.stage != 0 {
		t.Fatal("progress did not reset the ladder", step, stall.stage)
	}
}
