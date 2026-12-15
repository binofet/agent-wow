package modrt

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// A fresh VM overruns on a "slow" event (a transient stall); the recovered VM
// has imported its committed checkpoint and applies it, unless "always".
const eventBudgetPolicy = `local n,applied,imported=0,'',false
return {on_event=function(e)
  if e.kind=='slow' and (not imported or e.value.always) then while true do end end
  if e.kind=='slow' or e.kind=='sample' then applied=applied..'/'..e.value.label end
  return true end,
 export_state=function()return {version=1,data={n=n,applied=applied}} end,
 import_state=function(s)n=s.data.n;applied=s.data.applied;imported=true;return true end,
 decide=function(f)n=n+1;local out={n=n,applied=applied};if f.input.action then out.action={probe=true} end;return out end}`

func eventBudgetHost(t *testing.T, always bool) (*Manager, *SessionPolicy, func(map[string]any) (PolicyDispatch, error), *int) {
	t.Helper()
	m := catalogManager(t, 4, "aw-4")
	p, err := m.StartPolicyWithOptions(context.Background(), eventBudgetPolicy, behavior.SessionOptions{ExecutionLimit: behavior.DefaultSessionExecutionLimit})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.close)
	writes := 0
	resolve := func(map[string]any) (PolicyDispatch, error) {
		return PolicyDispatch{Module: "fixture", Send: func(context.Context) (behavior.ActionOutcome, map[string]any) {
			writes++
			return behavior.ActionUnknown, nil
		}}, nil
	}
	if _, _, err = p.Step(context.Background(), map[string]any{"action": true}, resolve); err != nil {
		t.Fatal(err)
	}
	if _, _, err = p.Step(context.Background(), nil, resolve); err != nil {
		t.Fatal(err)
	}
	if pending := p.vm.Outstanding(); len(pending) != 1 || pending[0].Outcome != behavior.ActionUnknown {
		t.Fatal("fixture lacks UNKNOWN custody", pending)
	}
	for _, event := range []behavior.Event{
		{Kind: "sample", Value: map[string]any{"label": "before"}},
		{Kind: "slow", Value: map[string]any{"label": "slow", "always": always}},
		{Kind: "sample", Value: map[string]any{"label": "after"}},
	} {
		if _, err = p.Enqueue(event); err != nil {
			t.Fatal(err)
		}
	}
	_, _, err = p.Step(context.Background(), nil, resolve)
	if !errors.Is(err, behavior.ErrSessionFault) || !errors.Is(err, behavior.ErrExecutionBudget) || !strings.Contains(err.Error(), "on_event") {
		t.Fatal("fixture is not an on_event budget fault", err)
	}
	// A drain commits its applied prefix with one checkpoint export, so the
	// prefix ahead of the overrun ("before") stays queued with it and the
	// recovery replays all three from the last checkpoint, each exactly once.
	if !p.vm.RecoverableEventBudget() || p.vm.Status().Buffered != 3 {
		t.Fatal("failed event not retained for recovery", p.vm.Status())
	}
	return m, p, resolve, &writes
}

func policyStateView(t *testing.T, m *Manager) map[string]any {
	t.Helper()
	raw, err := m.InvokeJSON(context.Background(), "session.policy_state", json.RawMessage(`{"sessionId":"aw-4","characterGuid":"4"}`))
	if err != nil {
		t.Fatal(err)
	}
	var view map[string]any
	if err = json.Unmarshal(raw, &view); err != nil {
		t.Fatal(err)
	}
	return view
}

func TestPolicyEventBudgetFaultRecoversAutomatically(t *testing.T) {
	m, p, resolve, writes := eventBudgetHost(t, false)
	faulted := p.vm.Status()
	out, receipt, err := p.Step(context.Background(), nil, resolve)
	if err != nil || receipt != nil || out["applied"] != "/before/slow/after" || *writes != 1 {
		t.Fatal("event not applied exactly once or dispatch replayed", out, receipt, err, *writes)
	}
	after := p.vm.Status()
	if after.Fault != "" || after.Revision != faulted.Revision || after.Epoch != faulted.Epoch+1 || after.Buffered != 0 || after.Pending != 1 {
		t.Fatal("wrong recovered boundary", after)
	}
	if pending := p.vm.Outstanding(); len(pending) != 1 || pending[0].ActionID != 1 || pending[0].Outcome != behavior.ActionUnknown {
		t.Fatal("lost UNKNOWN custody", pending)
	}
	view := policyStateView(t, m)
	history, ok := view["lastExecutionFault"].(map[string]any)
	if view["fault"] != "" || !ok || history["generation"] != "1" || !strings.Contains(history["error"].(string), "on_event: Lua execution budget exhausted") {
		t.Fatal("policy_state does not report the recovered event fault", view)
	}
	if _, _, err = p.Step(context.Background(), nil, resolve); err != nil || p.vm.Status().Epoch != after.Epoch {
		t.Fatal("recovery loop", err, p.vm.Status())
	}
}

func TestPolicyEventBudgetRepeatedOverrunStaysFenced(t *testing.T) {
	m, p, resolve, writes := eventBudgetHost(t, true)
	_, _, err := p.Step(context.Background(), nil, resolve)
	if !errors.Is(err, behavior.ErrExecutionBudget) || !strings.Contains(err.Error(), "replay candidate policy: event") {
		t.Fatal("repeated overrun not reported", err)
	}
	failed := p.vm.Status()
	if !strings.Contains(failed.Fault, "event budget recovery:") || p.vm.RecoverableEventBudget() || failed.Buffered != 3 || failed.Pending != 1 {
		t.Fatal("repeated overrun not a closed fault retaining its event", failed)
	}
	for i := 0; i < 3; i++ {
		if _, _, err = p.Step(context.Background(), nil, resolve); !errors.Is(err, behavior.ErrSessionFault) || p.vm.Status().Epoch != failed.Epoch {
			t.Fatal("retried a failed recovery", err, p.vm.Status())
		}
	}
	if pending := p.vm.Outstanding(); len(pending) != 1 || pending[0].Outcome != behavior.ActionUnknown || *writes != 1 {
		t.Fatal("lost UNKNOWN custody or replayed dispatch", pending, *writes)
	}
	if view := policyStateView(t, m); !strings.Contains(view["fault"].(string), "event budget recovery:") || view["lastExecutionFault"] == nil {
		t.Fatal("policy_state hides the fenced event fault", view)
	}
}

// A latched policy is offered the same guarded reload again, but only after a
// growing interval; each attempt keeps the event, the UNKNOWN and one write.
func TestPolicyBudgetLatchRetriesRarelyWithoutReplayingDispatch(t *testing.T) {
	first, most := policyBudgetRetryFirst, policyBudgetRetryMost
	policyBudgetRetryFirst, policyBudgetRetryMost = 200*time.Millisecond, time.Hour
	t.Cleanup(func() { policyBudgetRetryFirst, policyBudgetRetryMost = first, most })
	m, p, resolve, writes := eventBudgetHost(t, true)
	if _, _, err := p.Step(context.Background(), nil, resolve); !errors.Is(err, behavior.ErrExecutionBudget) {
		t.Fatal("automatic recovery did not overrun", err)
	}
	latched := p.vm.Status()
	if !p.vm.BudgetLatched() {
		t.Fatal("failed recovery is not a budget latch", latched)
	}
	attempts := func() uint64 { return p.vm.Status().Epoch - latched.Epoch }
	step := func() {
		t.Helper()
		if _, _, err := p.Step(context.Background(), nil, resolve); !errors.Is(err, behavior.ErrSessionFault) {
			t.Fatal("always-overrunning policy stepped", err)
		}
	}
	for i := 0; i < 3; i++ {
		step()
	}
	if attempts() != 0 {
		t.Fatal("retried inside the first interval", attempts())
	}
	// The observation pump reads and queues nothing for the fenced policy.
	feeds := []policyFeed{{phase: "encounter", method: encounterObservationMethod}}
	for i := 0; i < 3; i++ {
		if err := p.stepObservation(context.Background(), "aw-4", feeds); !errors.Is(err, behavior.ErrSessionFault) || !strings.Contains(err.Error(), "event budget recovery:") {
			t.Fatal("observation step did not report the fenced policy", err)
		}
	}
	if now := p.vm.Status(); now.Buffered != latched.Buffered || attempts() != 0 {
		t.Fatal("observations queued into a fenced policy, or retried early", now)
	}
	time.Sleep(250 * time.Millisecond)
	for i := 0; i < 3; i++ {
		step() // one attempt; the next waits twice as long from its end
	}
	if attempts() != 1 {
		t.Fatal("not exactly one retry after the interval", attempts())
	}
	recovery, _ := policyStateView(t, m)["faultRecovery"].(map[string]any)
	if recovery["state"] != "retrying" || recovery["failedAttempts"] != float64(1) || !strings.Contains(recovery["lastError"].(string), "Lua execution budget exhausted") {
		t.Fatal("policy_state does not show the retry", recovery)
	}
	after := p.vm.Status()
	if !p.vm.BudgetLatched() || after.Buffered != latched.Buffered || after.Pending != 1 || after.Cursor != latched.Cursor || *writes != 1 {
		t.Fatal("retry changed custody, queue or replayed a dispatch", after, *writes)
	}
	if pending := p.vm.Outstanding(); len(pending) != 1 || pending[0].Outcome != behavior.ActionUnknown {
		t.Fatal("lost UNKNOWN custody", pending)
	}
}
