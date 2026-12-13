package modrt

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

const watchdogPolicy = `local n,events=0,0
return {on_event=function(e)if e.kind=='sample' then events=events+1 end return true end,
 export_state=function()return {version=1,data={n=n,events=events}} end,
 import_state=function(s)n=s.data.n;events=s.data.events;return true end,
 decide=function(f)n=n+1;if f.input.expire then while true do end end
 if f.input.broken then error('ordinary Lua fault') end
 local out={n=n,events=events};if f.input.action then out.action={probe=true} end;return out end}`

func watchdogHost(t *testing.T) (*Manager, *SessionPolicy) {
	t.Helper()
	m := catalogManager(t, 4, "aw-4")
	p, err := m.StartPolicyWithOptions(context.Background(), watchdogPolicy, behavior.SessionOptions{ExecutionLimit: behavior.DefaultSessionExecutionLimit})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.close)
	return m, p
}

func TestPolicyWatchdogRecoveryRetainsFullQueueAndUnknown(t *testing.T) {
	m, p := watchdogHost(t)
	writes := 0
	p.movementPointsScope = map[string]any{"unchanged": true}
	resolve := func(map[string]any) (PolicyDispatch, error) {
		return PolicyDispatch{Module: "fixture", Send: func(context.Context) (behavior.ActionOutcome, map[string]any) {
			writes++
			return behavior.ActionUnknown, nil
		}}, nil
	}
	for i := 0; i < 2; i++ {
		if _, _, err := p.Step(context.Background(), map[string]any{"action": true}, resolve); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := p.Step(context.Background(), nil, resolve); err != nil {
		t.Fatal(err)
	}
	before, err := p.vm.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = p.Step(context.Background(), map[string]any{"expire": true}, resolve)
	if !errors.Is(err, behavior.ErrSessionFault) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("not a real child watchdog", err)
	}
	failed, _ := p.vm.State(context.Background())
	if !reflect.DeepEqual(before.Checkpoint, failed.Checkpoint) || !reflect.DeepEqual(before.Pending, failed.Pending) {
		t.Fatal("failed decide changed checkpoint/ledger")
	}
	for i := 0; i < 256; i++ {
		if _, err = p.vm.Enqueue(behavior.Event{Kind: "sample", Value: map[string]any{"i": i}}); err != nil {
			t.Fatal(err)
		}
	}
	// An already-popped native receipt stays queued in the host under full VM ingress.
	m.policySpells.pending = append(m.policySpells.pending, &behavior.ActionReceipt{SessionID: "aw-4", ActionID: 2, Outcome: behavior.ActionConfirmed})
	fresh, err := p.enqueueCapturedObservation(context.Background(), behavior.Event{Kind: "sample", Value: map[string]any{"fresh": true}})
	if err != nil {
		t.Fatal("full faulted queue prevented recovery", err)
	}
	out, receipt, err := p.Step(context.Background(), nil, resolve)
	if err != nil || receipt != nil || out["n"] != float64(4) || out["events"] != float64(257) || writes != 2 {
		t.Fatal("lost checkpoint/events or replayed dispatch", out, receipt, err, writes)
	}
	after := p.vm.Status()
	if after.Fault != "" || after.Revision != before.Status.Revision || after.Epoch != before.Status.Epoch+1 || after.Cursor != fresh || after.Pending != 1 || after.Buffered != 0 {
		t.Fatal("wrong recovered boundary", after)
	}
	pending := p.vm.Outstanding()
	if len(pending) != 1 || pending[0].ActionID != 1 || pending[0].Outcome != behavior.ActionUnknown {
		t.Fatal("lost UNKNOWN custody", pending)
	}
	if !reflect.DeepEqual(p.movementPointsScope, map[string]any{"unchanged": true}) {
		t.Fatal("same-source recovery cleared movement-point intent")
	}
	if len(m.policySpells.pending) != 0 {
		t.Fatal("receipt not consumed")
	}
	if _, err = p.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: "aw-4", ActionID: 2, Outcome: behavior.ActionConfirmed}}); !errors.Is(err, behavior.ErrInvalidReceipt) {
		t.Fatal("terminal receipt replayed", err)
	}
	raw, err := m.InvokeJSON(context.Background(), "session.policy_state", json.RawMessage(`{"sessionId":"aw-4","characterGuid":"4"}`))
	if err != nil {
		t.Fatal(err)
	}
	var view map[string]any
	if err = json.Unmarshal(raw, &view); err != nil {
		t.Fatal(err)
	}
	history, ok := view["lastExecutionFault"].(map[string]any)
	if !ok || history["revision"] != before.Status.Revision || history["generation"] != strconv.FormatUint(before.Status.Epoch, 10) || history["cursor"] != strconv.FormatUint(before.Status.Cursor, 10) || history["error"] == "" {
		t.Fatal("recovery hid original health error", string(raw))
	}
	// A healthy step does not repeatedly reload the accepted source.
	if _, _, err = p.Step(context.Background(), nil, resolve); err != nil || p.vm.Status().Epoch != after.Epoch {
		t.Fatal("recovery loop", err, p.vm.Status())
	}
}

func TestPolicyWatchdogRecoveryDoesNotReopenOtherFaultsOrStop(t *testing.T) {
	for _, mode := range []string{"canceled_parent", "replaced_policy", "stopped", "preparing", "prepared", "closing", "body_replaced", "session_replaced"} {
		t.Run(mode, func(t *testing.T) {
			m, p := watchdogHost(t)
			input := map[string]any{"expire": true}
			if mode == "lua" {
				input = map[string]any{"broken": true}
			}
			parent := context.Background()
			if mode == "canceled_parent" {
				var cancel context.CancelFunc
				parent, cancel = context.WithCancel(parent)
				cancel()
			}
			// Parent cancellation before execution must not create a recoverable child fault.
			if mode == "parent_deadline" {
				var cancel context.CancelFunc
				parent, cancel = context.WithTimeout(parent, time.Millisecond)
				defer cancel()
			}
			_, _, err := p.Step(parent, input, nil)
			if err == nil {
				t.Fatal("fixture did not stop", mode)
			}
			before := p.vm.Status()
			switch mode {
			case "replaced_policy":
				m.policy = nil
			case "stopped":
				m.cancel()
			case "preparing":
				m.preparing = true
			case "prepared":
				m.prepared = true
			case "closing":
				m.closing = true
			case "body_replaced":
				m.session.Identity.CharacterGUID = 5
			case "session_replaced":
				m.dir = "/private/aw-other"
			case "dispatch":
				p.dispatchDone = make(chan struct{})
				defer func() { close(p.dispatchDone); p.dispatchDone = nil }()
			}
			_, _, next := p.Step(context.Background(), nil, nil)
			if mode == "canceled_parent" || mode == "parent_deadline" && before.Fault == "" {
				if next != nil || p.vm.Status().Epoch != before.Epoch {
					t.Fatal("preexecution cancellation mutated VM", next)
				}
				return
			}
			if next == nil || p.vm.Status().Epoch != before.Epoch {
				t.Fatal("reopened forbidden state", mode, next, p.vm.Status())
			}
		})
	}
}

// Done is observed by WithCancel after the initial ownership check. This is a
// deterministic stop/identity transition during candidate preparation.
type watchdogBoundaryContext struct {
	context.Context
	once   sync.Once
	change func()
}

func (c *watchdogBoundaryContext) Done() <-chan struct{} { c.once.Do(c.change); return nil }
func TestPolicyWatchdogRecoveryRechecksPublicationOwnership(t *testing.T) {
	for _, mode := range []string{"logout", "body", "session", "policy", "module"} {
		t.Run(mode, func(t *testing.T) {
			m, p := watchdogHost(t)
			if _, _, err := p.Step(context.Background(), map[string]any{"expire": true}, nil); !errors.Is(err, behavior.ErrSessionFault) {
				t.Fatal(err)
			}
			before, _ := p.vm.State(context.Background())
			entered := false
			parent := &watchdogBoundaryContext{Context: context.Background(), change: func() {
				entered = true
				m.mu.Lock()
				defer m.mu.Unlock()
				switch mode {
				case "logout":
					m.preparing = true
				case "body":
					m.session.Identity.CharacterGUID = 5
				case "session":
					m.dir = "/private/aw-other"
				case "policy":
					m.policy = nil
				case "module":
					m.instances["fixture"].healthy = false
				}
			}}
			_, _, err := p.Step(parent, nil, nil)
			after, _ := p.vm.State(context.Background())
			if !entered || err == nil || after.Status.Fault == "" || p.vm.RecoverableWatchdog() || !reflect.DeepEqual(before.Checkpoint, after.Checkpoint) || !reflect.DeepEqual(before.Pending, after.Pending) || !reflect.DeepEqual(before.Status.LastExecutionFault, after.Status.LastExecutionFault) {
				t.Fatal("candidate reopened after ownership change", mode, err, after.Status)
			}
		})
	}
}
