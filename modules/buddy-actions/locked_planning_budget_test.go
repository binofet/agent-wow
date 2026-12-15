package buddyactions

import (
	"context"
	"testing"
	"time"
)

// Destination planning in the periodic tick holds the service lock, which
// every packet for this body waits on. It must stop well inside the host's
// 5 s packet report, not run for 10 s (the 14 Dec client exits), and a plan
// cut short must leave the follower in its normal "route unavailable" state.
func TestPeriodicDestinationPlanningIsBoundedUnderTheLock(t *testing.T) {
	s, _, advance := mountedLastSeenFixture(t)
	var allowed time.Duration
	s.planMapPath = func(ctx context.Context, _ string, _ uint32, _, _ position) ([]position, error) {
		deadline, ok := ctx.Deadline()
		if !ok {
			t.Fatal("lock-held destination planning has no deadline")
		}
		allowed = time.Until(deadline)
		return nil, context.DeadlineExceeded // as if the search ran out of time
	}
	advance(200 * time.Millisecond)
	s.runTick(context.Background())
	if allowed <= 0 || allowed > lockedPlanningBudget || lockedPlanningBudget > 2*time.Second {
		t.Fatal("lock-held planning budget", allowed, lockedPlanningBudget)
	}
	if s.state.Reason != "last_seen_follow_route_unavailable" || s.state.Moving {
		t.Fatal("a plan cut short did not take the normal unavailable path", s.state.Reason, s.state.Moving)
	}
}
