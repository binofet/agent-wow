package behavior

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// K15 (live 14 Dec): a healer policy faulted with a bare "context deadline
// exceeded" and stayed faulted for three hours. The host's own step deadline
// expired while an on_event callback was still running on a starved machine,
// before the callback's longer execution budget. That fault was not classified
// as an execution-budget fault, so no automatic recovery path applied.
func callerDeadlineFaulted(t *testing.T, parent func() (context.Context, context.CancelFunc)) (*Session, SessionState, error) {
	t.Helper()
	s, err := NewSessionWithOptions(context.Background(), "offline-session", eventBudgetSource, SessionOptions{ExecutionLimit: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	sessionEnqueue(t, s, 1, sessionObservation("before"))
	id := sessionReserve(t, s, sessionDecide(t, s))
	sessionEnqueue(t, s, 2, sessionReceipt(id, ActionUnknown))
	if _, err = s.Decide(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	before, err := s.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	sessionEnqueue(t, s, 3, Event{Kind: "slow", Value: map[string]any{"label": "slow"}})
	sessionEnqueue(t, s, 4, sessionObservation("after"))
	ctx, stop := parent()
	defer stop()
	_, err = s.Decide(ctx, nil)
	if !errors.Is(err, ErrSessionFault) {
		t.Fatal("fixture did not fault", err)
	}
	failed := s.Status()
	if failed.Cursor != before.Status.Cursor || failed.Buffered != 2 || failed.Pending != 1 || !strings.Contains(failed.Fault, "event 3") {
		t.Fatal("caller deadline committed or dropped the failed event", failed)
	}
	return s, before, err
}

func TestSessionCallerDeadlineDuringEventRecoversLikeItsBudget(t *testing.T) {
	s, before, err := callerDeadlineFaulted(t, func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.Background(), 50*time.Millisecond)
	})
	if !errors.Is(err, ErrExecutionBudget) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("caller deadline not reported as execution-budget exhaustion", err)
	}
	if !s.RecoverableEventBudget() {
		t.Fatal("caller-deadline event fault left the policy fenced", s.Status())
	}
	if h := s.Status().LastExecutionFault; h == nil || !strings.Contains(h.Error, "caller deadline") {
		t.Fatal("fault not reported in the health record", h)
	}
	if _, err = s.RecoverEventBudget(context.Background(), eventBudgetSource, before.Status.Revision, nil); err != nil {
		t.Fatal("recovery failed", err)
	}
	after := s.Status()
	if after.Fault != "" || after.Cursor != 4 || after.Buffered != 0 || after.Pending != 1 {
		t.Fatal("wrong recovered boundary", after)
	}
	decision, err := s.Decide(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := decision.Output["transcript"]; got != "/1:before/2:unknown:1/3:slow/4:after" {
		t.Fatal("event not applied exactly once in order", got)
	}
	if pending := s.Outstanding(); len(pending) != 1 || pending[0].ActionID != 1 || pending[0].Outcome != ActionUnknown {
		t.Fatal("lost UNKNOWN custody", pending)
	}
}

// An explicit cancellation (owner stop, logout, replacement) is not starvation
// and stays terminal.
func TestSessionCallerCancellationDuringEventStaysFenced(t *testing.T) {
	s, _, err := callerDeadlineFaulted(t, func() (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(50*time.Millisecond, cancel)
		return ctx, cancel
	})
	if errors.Is(err, ErrExecutionBudget) || !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation reclassified", err)
	}
	if s.RecoverableEventBudget() || s.BudgetLatched() {
		t.Fatal("cancelled policy offered automatic recovery", s.Status())
	}
}
