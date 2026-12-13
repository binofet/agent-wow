package behavior

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

// A fresh (never imported) VM overruns on a "slow" event, modelling a
// transient stall. A recovered VM has imported the committed checkpoint and
// applies the same event normally unless the event says it always overruns.
const eventBudgetSource = `local transcript, imported = "", false
return {
    decide = function(frame)
        return {action={target="wolf-a"}, transcript=transcript}
    end,
    on_event = function(event)
        if event.kind == "slow" and (not imported or event.value.always) then while true do end end
        if event.kind == "broken" then error("genuine on_event fault") end
        local receipt = event.receipt
        local label = receipt and (receipt.outcome .. ":" .. receipt.action_id) or event.value.label
        transcript = transcript .. "/" .. event.sequence .. ":" .. label
        return true
    end,
    export_state = function() return {version=1, data={transcript=transcript}} end,
    import_state = function(snapshot) transcript = snapshot.data.transcript; imported = true; return true end,
}`

func eventBudgetFaulted(t *testing.T, kind string, value map[string]any) (*Session, SessionState) {
	t.Helper()
	s := newTestSessionWithPolicy(t, eventBudgetSource)
	sessionEnqueue(t, s, 1, sessionObservation("before"))
	id := sessionReserve(t, s, sessionDecide(t, s))
	sessionEnqueue(t, s, 2, sessionReceipt(id, ActionUnknown))
	if _, err := s.Decide(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	before, err := s.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	sessionEnqueue(t, s, 3, Event{Kind: kind, Value: value})
	sessionEnqueue(t, s, 4, sessionObservation("after"))
	_, err = s.Decide(context.Background(), nil)
	if !errors.Is(err, ErrSessionFault) {
		t.Fatal("fixture did not fault", err)
	}
	if kind == "slow" && !errors.Is(err, ErrExecutionBudget) {
		t.Fatal("fixture fault is not the event execution budget", err)
	}
	failed := s.Status()
	if failed.Cursor != before.Status.Cursor || failed.Buffered != 2 || failed.Pending != 1 || !strings.Contains(failed.Fault, "event 3") {
		t.Fatal("event fault committed or dropped the failed event", failed)
	}
	if s.RecoverableDecision() || s.RecoverableWatchdog() {
		t.Fatal("event fault classified as a decision fault", failed)
	}
	return s, before
}

func TestSessionEventBudgetRecoveryAppliesEventOnceAndKeepsUnknown(t *testing.T) {
	s, before := eventBudgetFaulted(t, "slow", map[string]any{"label": "slow"})
	if !s.RecoverableEventBudget() {
		t.Fatal("event budget fault not recoverable", s.Status())
	}
	if _, err := s.RecoverEventBudget(context.Background(), eventBudgetSource+"\n-- unaccepted", before.Status.Revision, nil); !errors.Is(err, ErrRevisionConflict) || s.Status().Epoch != before.Status.Epoch {
		t.Fatal("adopted unaccepted source", err)
	}
	history := s.Status().LastExecutionFault
	rev, err := s.RecoverEventBudget(context.Background(), eventBudgetSource, before.Status.Revision, nil)
	if err != nil || rev != before.Status.Revision {
		t.Fatal("recovery failed", rev, err)
	}
	after := s.Status()
	if after.Fault != "" || after.Epoch != before.Status.Epoch+1 || after.Cursor != 4 || after.Buffered != 0 || after.Pending != 1 {
		t.Fatal("wrong recovered boundary", after)
	}
	if after.LastExecutionFault == nil || !reflect.DeepEqual(after.LastExecutionFault, history) || !strings.Contains(after.LastExecutionFault.Error, "on_event: Lua execution budget exhausted") {
		t.Fatal("recovery hid the original health record", after.LastExecutionFault)
	}
	if s.RecoverableEventBudget() {
		t.Fatal("recovered session still eligible")
	}
	if _, err = s.RecoverEventBudget(context.Background(), eventBudgetSource, after.Revision, nil); !errors.Is(err, ErrSessionFault) || s.Status().Epoch != after.Epoch {
		t.Fatal("healthy session reloaded again", err)
	}
	decision, err := s.Decide(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := decision.Output["transcript"]; got != "/1:before/2:unknown:1/3:slow/4:after" {
		t.Fatal("event not applied exactly once in order", got)
	}
	pending := s.Outstanding()
	if len(pending) != 1 || pending[0].ActionID != 1 || pending[0].Outcome != ActionUnknown {
		t.Fatal("lost UNKNOWN custody", pending)
	}
	if _, err = s.Enqueue(sessionReceipt(1, ActionUnknown)); !errors.Is(err, ErrInvalidReceipt) {
		t.Fatal("UNKNOWN receipt replayed", err)
	}
}

func TestSessionEventBudgetRecoveryRepeatedOverrunStaysFenced(t *testing.T) {
	s, before := eventBudgetFaulted(t, "slow", map[string]any{"label": "slow", "always": true})
	failed, _ := s.State(context.Background())
	_, err := s.RecoverEventBudget(context.Background(), eventBudgetSource, before.Status.Revision, nil)
	if !errors.Is(err, ErrExecutionBudget) {
		t.Fatal("repeated overrun not reported", err)
	}
	after, _ := s.State(context.Background())
	if !strings.Contains(after.Status.Fault, "event budget recovery:") || !strings.Contains(after.Status.Fault, "event 3") || s.RecoverableEventBudget() {
		t.Fatal("repeated overrun not a closed fault", after.Status)
	}
	if after.Status.Cursor != failed.Status.Cursor || after.Status.Buffered != 2 ||
		!reflect.DeepEqual(failed.Checkpoint, after.Checkpoint) || !reflect.DeepEqual(failed.Pending, after.Pending) ||
		!reflect.DeepEqual(failed.Status.LastExecutionFault, after.Status.LastExecutionFault) {
		t.Fatal("failed candidate changed custody, queue or history", failed.Status, after.Status)
	}
	if _, err = s.RecoverEventBudget(context.Background(), eventBudgetSource, after.Status.Revision, nil); !errors.Is(err, ErrSessionFault) || s.Status().Epoch != after.Status.Epoch {
		t.Fatal("retried a failed recovery", err)
	}
	if err = s.Drain(context.Background()); !errors.Is(err, ErrSessionFault) {
		t.Fatal("fenced session drained", err)
	}
	// An explicit reload remains the operator's path; it keeps the event.
	if _, err = s.Reload(context.Background(), eventBudgetSource, after.Status.Revision); !errors.Is(err, ErrExecutionBudget) || s.Status().Buffered != 2 {
		t.Fatal("explicit reload skipped the overrunning event", err, s.Status())
	}
}

func TestSessionEventBudgetRecoveryExcludesLuaErrorsAndClosedSessions(t *testing.T) {
	s, before := eventBudgetFaulted(t, "broken", map[string]any{"label": "broken"})
	if s.RecoverableEventBudget() {
		t.Fatal("genuine on_event error is auto-recoverable")
	}
	if _, err := s.RecoverEventBudget(context.Background(), eventBudgetSource, before.Status.Revision, nil); !errors.Is(err, ErrSessionFault) || s.Status().Epoch != before.Status.Epoch {
		t.Fatal("genuine on_event error recovered", err)
	}
	s, before = eventBudgetFaulted(t, "slow", map[string]any{"label": "slow"})
	s.Close()
	if s.RecoverableEventBudget() {
		t.Fatal("closed session eligible")
	}
	if _, err := s.RecoverEventBudget(context.Background(), eventBudgetSource, before.Status.Revision, nil); !errors.Is(err, ErrSessionFault) || !s.Status().Closed {
		t.Fatal("closed session reopened", err)
	}
}

// The budget is wall time: a starved machine overruns both the callback and
// the one automatic recovery. The latched session must still be recoverable
// by the same guarded reload once the callback fits, with nothing skipped.
func TestSessionBudgetLatchRecoversOnceTheCallbackFits(t *testing.T) {
	// Nothing here depends on how fast the machine is: the first VM never
	// returns from the heavy callback, and a starved recovery is one given no
	// time at all rather than one racing a long loop against the budget.
	const source = `local transcript, imported = "", false
return {
    decide = function(frame) return {action={target="wolf-a"}, transcript=transcript} end,
    on_event = function(event)
        if event.kind == "heavy" and not imported then while true do end end
        local receipt = event.receipt
        transcript = transcript .. "/" .. event.sequence .. ":" .. (receipt and (receipt.outcome .. ":" .. receipt.action_id) or event.value.label)
        return true
    end,
    export_state = function() return {version=1, data={transcript=transcript}} end,
    import_state = function(snapshot) transcript = snapshot.data.transcript; imported = true; return true end,
}`
	s := newTestSessionWithPolicy(t, source)
	sessionEnqueue(t, s, 1, sessionObservation("before"))
	id := sessionReserve(t, s, sessionDecide(t, s))
	sessionEnqueue(t, s, 2, sessionReceipt(id, ActionUnknown))
	if _, err := s.Decide(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	sessionEnqueue(t, s, 3, Event{Kind: "heavy", Value: map[string]any{"label": "heavy"}})
	sessionEnqueue(t, s, 4, sessionObservation("after"))
	if _, err := s.Decide(context.Background(), nil); !errors.Is(err, ErrExecutionBudget) {
		t.Fatal("fixture did not exhaust the event budget", err)
	}
	if s.BudgetLatched() {
		t.Fatal("first fault is latched before its automatic recovery")
	}
	rev := s.Status().Revision
	s.options.ExecutionLimit = time.Nanosecond // still starved
	if _, err := s.RecoverEventBudget(context.Background(), source, rev, nil); !errors.Is(err, ErrExecutionBudget) {
		t.Fatal("starved recovery did not overrun", err)
	}
	latched, _ := s.State(context.Background())
	if !s.BudgetLatched() || s.RecoverableEventBudget() || latched.Status.Buffered != 2 || latched.Status.Pending != 1 {
		t.Fatal("failed recovery is not a budget latch retaining its event", latched.Status)
	}
	if _, err := s.RecoverBudgetLatch(context.Background(), source+"\n-- edit", rev, nil); !errors.Is(err, ErrRevisionConflict) {
		t.Fatal("latch recovery accepted another source", err)
	}
	// Still starved: another attempt fails and changes nothing it holds.
	if _, err := s.RecoverBudgetLatch(context.Background(), source, rev, nil); !errors.Is(err, ErrExecutionBudget) {
		t.Fatal("starved retry did not overrun", err)
	}
	again, _ := s.State(context.Background())
	if !s.BudgetLatched() || again.Status.Cursor != latched.Status.Cursor || again.Status.Buffered != 2 ||
		!reflect.DeepEqual(latched.Checkpoint, again.Checkpoint) || !reflect.DeepEqual(latched.Pending, again.Pending) {
		t.Fatal("failed retry changed custody, queue or checkpoint", latched.Status, again.Status)
	}
	// CPU returns: the same callback now fits.
	s.options.ExecutionLimit = time.Minute
	if _, err := s.RecoverBudgetLatch(context.Background(), source, rev, nil); err != nil {
		t.Fatal(err)
	}
	decision, err := s.Decide(context.Background(), nil)
	if err != nil || decision.Output["transcript"] != "/1:before/2:unknown:1/3:heavy/4:after" {
		t.Fatal("events not applied exactly once in order", decision.Output, err)
	}
	after := s.Status()
	if after.Fault != "" || s.BudgetLatched() || after.Buffered != 0 || after.Pending != 1 || after.Revision != rev {
		t.Fatal("wrong recovered boundary", after)
	}
	if pending := s.Outstanding(); len(pending) != 1 || pending[0].ActionID != id || pending[0].Outcome != ActionUnknown {
		t.Fatal("lost UNKNOWN custody", pending)
	}
	if _, err := s.RecoverBudgetLatch(context.Background(), source, rev, nil); !errors.Is(err, ErrSessionFault) {
		t.Fatal("healthy session offered latch recovery", err)
	}
}

func TestSessionBudgetLatchExcludesLuaErrors(t *testing.T) {
	s, before := eventBudgetFaulted(t, "broken", nil)
	if s.BudgetLatched() {
		t.Fatal("genuine Lua error is a budget latch")
	}
	if _, err := s.RecoverBudgetLatch(context.Background(), eventBudgetSource, before.Status.Revision, nil); !errors.Is(err, ErrSessionFault) {
		t.Fatal("genuine Lua error recovered as a budget latch", err)
	}
}

// After a long latch the queue is full. Recovery replays it one callback at a
// time, each under its own budget, and publishes a prefix when the catch-up
// window closes instead of treating 256 events as one unit of work.
//
// Nothing here depends on how fast the machine is: the first VM never returns
// from the heavy callback, the first recovery is given no time at all, and the
// catch-up window is closed from the start so the yield is certain.
func TestSessionBudgetLatchRecoversAFullQueuePerCallback(t *testing.T) {
	const source = `local count, last, imported = 0, 0, false
return {
    decide = function(frame) return {count=count, last=last} end,
    on_event = function(event)
        if event.kind == "heavy" and not imported then while true do end end
        local sequence = tonumber(event.sequence)
        if last ~= 0 and sequence ~= last + 1 then error("event skipped or replayed: " .. last .. " then " .. sequence) end
        count, last = count + 1, sequence
        return true
    end,
    export_state = function() return {version=1, data={count=count, last=last}} end,
    import_state = function(snapshot) count, last, imported = snapshot.data.count, snapshot.data.last, true; return true end,
}`
	s := newTestSessionWithPolicy(t, source)
	if _, err := s.Enqueue(Event{Kind: "heavy", Value: map[string]any{}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Decide(context.Background(), nil); !errors.Is(err, ErrExecutionBudget) {
		t.Fatal("fixture did not exhaust the event budget", err)
	}
	rev := s.Status().Revision
	// Still starved: the replacement VM gets no time for anything.
	s.options.ExecutionLimit = time.Nanosecond
	if _, err := s.RecoverEventBudget(context.Background(), source, rev, nil); !errors.Is(err, ErrExecutionBudget) || !s.BudgetLatched() {
		t.Fatal("fixture did not latch", err, s.Status())
	}
	for {
		_, err := s.Enqueue(Event{Kind: "sample", Value: map[string]any{}})
		if errors.Is(err, ErrEventBackpressure) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if s.Status().Buffered != maxSessionEvents {
		t.Fatal("queue is not full", s.Status())
	}
	// CPU returns. One callback has ample time; the catch-up window has none.
	s.options.ExecutionLimit = time.Minute
	window := sessionCatchupLimit
	sessionCatchupLimit = time.Nanosecond
	defer func() { sessionCatchupLimit = window }()
	if _, err := s.RecoverBudgetLatch(context.Background(), source, rev, nil); err != nil {
		t.Fatal("full queue did not recover", err)
	}
	published := s.Status()
	if published.Fault != "" || published.Buffered == 0 || published.Buffered >= maxSessionEvents {
		t.Fatal("recovery did not publish a bounded prefix of the full queue", published)
	}
	// The queue has room again at once, before the backlog is finished.
	if _, err := s.Enqueue(Event{Kind: "sample", Value: map[string]any{}}); err != nil {
		t.Fatal("recovered session still refuses ingress", err)
	}
	sessionCatchupLimit = window
	if err := s.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	decision, err := s.Decide(context.Background(), nil)
	if err != nil || decision.Output["count"] != float64(maxSessionEvents+1) || decision.Output["last"] != float64(maxSessionEvents+1) || s.Status().Buffered != 0 {
		t.Fatal("retained events not each applied once in order", decision.Output, err, s.Status())
	}
}
