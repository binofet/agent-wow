package behavior

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// expiringContext reports no error for its first checks, then a deadline:
// the caller's deadline expiring part way through converting an input.
type expiringContext struct {
	context.Context
	checks, after int64
}

func (c *expiringContext) Err() error {
	if atomic.AddInt64(&c.checks, 1) > c.after {
		return context.DeadlineExceeded
	}
	return nil
}

// Joel's tank, 15 Dec on release c4d62360: the host step's deadline expired
// while event 391 was being converted for on_event. The bare deadline faulted
// the VM as an ordinary Lua error, which nothing recovers, so the body
// stopped deciding until its client restarted. A caller deadline is
// starvation, the same as an overrun inside the callback, and must take the
// recoverable event-budget path.
func TestCallerDeadlineDuringEventInputIsARecoverableBudgetFault(t *testing.T) {
	big := map[string]any{}
	for i := 0; i < 400; i++ {
		big[time.Duration(i).String()] = map[string]any{"x": float64(i), "y": "row"}
	}
	for after := int64(1); after < 40; after++ {
		s := newTestSession(t)
		if _, err := s.Enqueue(Event{Kind: "observation", Value: map[string]any{"label": "slow", "rows": big}}); err != nil {
			t.Fatal(err)
		}
		ctx := &expiringContext{Context: context.Background(), after: after}
		err := s.Drain(ctx)
		if err == nil || !errors.Is(err, ErrSessionFault) {
			continue // the deadline fell outside the VM call on this count
		}
		if !errors.Is(err, ErrExecutionBudget) || !s.RecoverableEventBudget() {
			t.Fatalf("after %d checks: %v (recoverable %v), want a recoverable budget fault", after, err, s.RecoverableEventBudget())
		}
		return
	}
	t.Fatal("no check count faulted the VM inside on_event input conversion")
}
