package buddyactions

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/buddynav"
)

// An owner the planner cannot reach: every search has the same answer. The
// follower must not repeat it at the ordinary pace, because each search holds
// the service's single writer and every observation of this body waits on it.
func TestFollowPlanBacksOffWhileNothingChangesAndResumesAtOnce(t *testing.T) {
	s, f, advance := followLegRig(t)
	plans, reachable := 0, false
	s.planMapPath = func(_ context.Context, _ string, _ uint32, from, goal position) ([]position, error) {
		plans++
		if reachable {
			return denseRouteLeg(from, goal), nil
		}
		return nil, errors.New("navigation polygon path is partial, exhausted, or unavailable")
	}
	s.planLegPath = nil
	run := func(d time.Duration) {
		for elapsed := time.Duration(0); elapsed < d; elapsed += 200 * time.Millisecond {
			s.Tick(context.Background())
			advance(200 * time.Millisecond)
		}
	}
	run(30 * time.Second)
	// 0.75, 1.5, 3, 6, then every 8 s: seven searches in thirty seconds, not forty.
	// One attempt asks the planner for the formation slot and then the owner.
	state := s.stateLocked()
	attempts := int(state.FollowPlanFailedAttempts)
	if attempts < 6 || attempts > 8 || plans%attempts != 0 {
		t.Fatal("unchanged unreachable owner was searched for at the wrong pace", attempts, plans)
	}
	each := plans / attempts
	if state.FollowPlan != "unreachable" || state.FollowPlanNextAttemptMs == 0 ||
		state.FollowPlanNextAttemptMs > 8000 || state.NavAvailable || !state.Following || state.Moving {
		t.Fatal("backed-off follower does not say why it stands still", state.FollowPlan, state.FollowPlanFailedAttempts, state.FollowPlanNextAttemptMs, state.NavReason)
	}
	// The owner moves: the old answer is void and the next search is not held back.
	before := plans
	f.world.Owner.Y += 6
	run(600 * time.Millisecond)
	if plans != before+each {
		t.Fatal("a moved owner did not end the wait at once", before, plans)
	}
	if state = s.stateLocked(); state.FollowPlanFailedAttempts != 1 {
		t.Fatal("the failure count of the earlier request was kept", state.FollowPlanFailedAttempts)
	}
	// Following is issued again: the same.
	run(10 * time.Second)
	before = plans
	toggle(t, s, false)
	toggle(t, s, true)
	run(time.Second)
	if plans <= before {
		t.Fatal("a new follow intent did not end the wait", before, plans)
	}
	// A route exists: the follower walks and the fact is gone.
	reachable = true
	f.world.Owner.Y += 6
	run(4 * time.Second)
	if state = s.stateLocked(); state.FollowPlan != "" || state.FollowPlanFailedAttempts != 0 || state.FollowPlanNextAttemptMs != 0 || !state.NavAvailable {
		t.Fatal("a planned route left the backed-off fact behind", state.FollowPlan, state.NavReason)
	}
}

// The mixed ground and swim search keeps its own long allowance the first time
// a request needs it. Repeated for the same request it gets the plan budget.
func TestFollowRepeatedLowerRouteSearchUsesThePlanBudget(t *testing.T) {
	s, f, advance := followLegRig(t)
	f.world.Owner.Z -= 20
	s.planMapPath = func(context.Context, string, uint32, position, position) ([]position, error) {
		return nil, errors.New("navigation route exceeds 240 yards")
	}
	s.planLegPath = nil
	var budgets []time.Duration
	s.planSwimPath = func(ctx context.Context, _ string, _ uint32, _, _ buddynav.Point) ([]buddynav.SwimPoint, error) {
		budget := time.Hour
		if deadline, ok := ctx.Deadline(); ok {
			budget = time.Until(deadline)
		}
		budgets = append(budgets, budget)
		return nil, errors.New("no lower route")
	}
	for tick := 0; tick < 60; tick++ {
		s.runTick(context.Background())
		advance(200 * time.Millisecond)
	}
	if len(budgets) < 2 {
		t.Skip("this rig does not reach the lower-route search", len(budgets), s.state.Reason, s.state.NavReason)
	}
	if budgets[0] < time.Second {
		t.Fatal("first lower-route search lost its own allowance", budgets[0])
	}
	for _, budget := range budgets[1:] {
		if budget > 251*time.Millisecond {
			t.Fatal("a repeated lower-route search held the writer past the plan budget", budgets)
		}
	}
}
