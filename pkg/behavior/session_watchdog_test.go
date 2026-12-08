package behavior

import (
	"context"
	"errors"
	lua "github.com/yuin/gopher-lua"
	"reflect"
	"strings"
	"sync"
	"testing"
)

const watchdogSource = `local n=0;local phase=''
return {on_event=function(e)if e.kind=='expire' then while true do end end return true end,
 decide=function(f)n=n+1;phase=f.input.phase or '';if phase=='decide' then while true do end end;if phase=='parent' then cancel_parent();while true do end end;if phase=='lua' then error('ordinary') end;local out={n=n};if f.input.action then out.action={probe=true} end;return out end,
 export_state=function()if phase=='export' then while true do end end;return {version=1,data={n=n}} end,
 import_state=function(s)n=s.data.n;return true end}`

func TestSessionWatchdogEligibilityIsChildDecideOnly(t *testing.T) {
	for _, phase := range []string{"decide", "event", "export", "lua", "parent"} {
		t.Run(phase, func(t *testing.T) {
			s, err := NewSession(context.Background(), "watchdog", watchdogSource)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			parent := context.Background()
			if phase == "parent" {
				var stop context.CancelFunc
				parent, stop = context.WithCancel(parent)
				defer stop()
				s.vm.state.SetGlobal("cancel_parent", s.vm.state.NewFunction(func(*lua.LState) int { stop(); return 0 }))
			}
			if phase == "event" {
				_, err = s.Enqueue(Event{Kind: "expire"})
				if err == nil {
					err = s.Drain(parent)
				}
			} else {
				input := phase
				_, err = s.Decide(parent, map[string]any{"phase": input})
			}
			if !errors.Is(err, ErrSessionFault) {
				t.Fatal("fixture not faulted", phase, err)
			}
			if s.RecoverableWatchdog() != (phase == "decide") {
				t.Fatal("incorrect eligibility", phase, err, s.Status())
			}
			if s.RecoverableEventBudget() != (phase == "event") {
				t.Fatal("event budget eligibility", phase, s.Status())
			}
			if s.RecoverableDecision() != (phase != "event") {
				t.Fatal("decision rollback eligibility", phase, s.Status())
			}
			isBudget := phase == "decide" || phase == "event" || phase == "export"
			if errors.Is(err, ErrExecutionBudget) != isBudget {
				t.Fatal("lost child/parent classification", phase, err)
			}
			view := s.Status()
			if view.LastExecutionFault == nil {
				t.Fatal("wrong health record", phase, view)
			}
			{
				view.LastExecutionFault.Error = "mutated"
				if s.Status().LastExecutionFault.Error == "mutated" {
					t.Fatal("health record alias")
				}
			}
		})
	}
}

func TestSessionWatchdogRecoveryFailureLatchesWithoutLosingIngress(t *testing.T) {
	for _, mode := range []string{"import", "export", "event"} {
		t.Run(mode, func(t *testing.T) {
			source := `local n=0;local imported=false
 return {decide=function(f)n=n+1;if f.input.expire then while true do end end;return {n=n} end,
 on_event=function(e)if e.kind=='poison' then error('replay failure') end return true end,
 export_state=function()if imported and MODE=='export' then error('export failure') end return {version=1,data={n=n}} end,
 import_state=function(s)if MODE=='import' then error('import failure') end;n=s.data.n;imported=true;return true end}`
			source = "local MODE='" + mode + "'\n" + source
			s, err := NewSession(context.Background(), "watchdog", source)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if _, err = s.Decide(context.Background(), nil); err != nil {
				t.Fatal(err)
			}
			if _, err = s.Decide(context.Background(), map[string]any{"expire": true}); !errors.Is(err, ErrExecutionBudget) {
				t.Fatal(err)
			}
			if mode == "event" {
				if _, err = s.Enqueue(Event{Kind: "poison"}); err != nil {
					t.Fatal(err)
				}
			}
			before, _ := s.State(context.Background())
			_, err = s.RecoverWatchdog(context.Background(), source, before.Status.Revision, nil)
			if err == nil || s.RecoverableWatchdog() {
				t.Fatal("failed candidate still auto-retryable", err, s.Status())
			}
			after, _ := s.State(context.Background())
			if !reflect.DeepEqual(before.Checkpoint, after.Checkpoint) || !reflect.DeepEqual(before.Pending, after.Pending) || before.Status.Buffered != after.Status.Buffered || !reflect.DeepEqual(before.Status.LastExecutionFault, after.Status.LastExecutionFault) {
				t.Fatal("failed recovery lost custody/history", before.Status, after.Status)
			}
			epoch := after.Status.Epoch
			if _, err = s.RecoverWatchdog(context.Background(), source, after.Status.Revision, nil); !errors.Is(err, ErrSessionFault) || s.Status().Epoch != epoch {
				t.Fatal("retried nonrecoverable candidate failure", err, s.Status())
			}
			if !strings.Contains(after.Status.Fault, "decision recovery:") {
				t.Fatal("new failure hidden", after.Status)
			}
		})
	}
}

func TestSessionWatchdogRecoveryRequiresAcceptedSource(t *testing.T) {
	s, err := NewSession(context.Background(), "watchdog", watchdogSource)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.Decide(context.Background(), map[string]any{"phase": "decide"}); !errors.Is(err, ErrExecutionBudget) {
		t.Fatal(err)
	}
	before := s.Status()
	if _, err = s.RecoverWatchdog(context.Background(), watchdogSource+"\n-- unsent edit", before.Revision, nil); !errors.Is(err, ErrRevisionConflict) || s.Status().Epoch != before.Epoch {
		t.Fatal("adopted unaccepted source", err)
	}
}

func TestSessionWatchdogRecoveryFencesOldProposalWithoutChangingClock(t *testing.T) {
	s, err := NewSession(context.Background(), "watchdog", watchdogSource)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	old, err := s.Decide(context.Background(), map[string]any{"action": true})
	if err != nil {
		t.Fatal(err)
	}
	before, _ := s.State(context.Background())
	origin := s.clockStart
	if _, err = s.Decide(context.Background(), map[string]any{"phase": "decide"}); !errors.Is(err, ErrExecutionBudget) {
		t.Fatal(err)
	}
	if _, err = s.RecoverWatchdog(context.Background(), watchdogSource, before.Status.Revision, nil); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReserveAction(old); !errors.Is(err, ErrFenced) {
		t.Fatal("stale proposal admitted", err)
	}
	after, _ := s.State(context.Background())
	if !reflect.DeepEqual(before.Checkpoint, after.Checkpoint) || s.clockStart != origin || s.nextAction != 0 || after.LatestDecision != nil {
		t.Fatal("recovery replayed failed state/input/action or clock", after.Status)
	}
	if _, err = s.Decide(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
}

func TestSessionWatchdogPublicationLockCoversOnlySwap(t *testing.T) {
	s, err := NewSession(context.Background(), "watchdog", watchdogSource)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.Decide(context.Background(), map[string]any{"phase": "decide"}); !errors.Is(err, ErrExecutionBudget) {
		t.Fatal(err)
	}
	var owner sync.Mutex
	calls, releases := 0, 0
	guard := func() (func(), error) {
		owner.Lock()
		calls++
		if calls == 1 {
			if _, err = s.Enqueue(Event{Kind: "arrived_at_publication"}); err != nil {
				owner.Unlock()
				return nil, err
			}
		}
		return func() { releases++; owner.Unlock() }, nil
	}
	if _, err = s.RecoverWatchdog(context.Background(), watchdogSource, s.Status().Revision, guard); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || releases != 2 || s.Status().Buffered != 0 || s.Status().Fault != "" {
		t.Fatal("lifecycle lock held across replay or lost at publication", calls, releases, s.Status())
	}
}
