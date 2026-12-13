package modrt

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

var realBundleBudget struct {
	sync.Mutex
	users int
}

// realBundleExecutionLimit is for tests that run the complete encounter bundle
// to check what it decides. The pure-export read initializes all 1.3 MB of it
// in a fresh VM on every evaluation under one wall-clock budget, about 2 ms of
// work normally and 10 ms under the race detector. On a busy shared runner a
// single stall then fails a test that is not about the budget at all. Such
// tests state a generous limit for policies they start without options of
// their own. Tests of the budget itself pass explicit options or load no
// bundle, and keep the production default.
const realBundleExecutionLimit = 2 * time.Second

func allowRealBundleExecution(t testing.TB) {
	t.Helper()
	realBundleBudget.Lock()
	if realBundleBudget.users++; realBundleBudget.users == 1 {
		policyDefaultOptions.Store(&behavior.SessionOptions{ExecutionLimit: realBundleExecutionLimit})
	}
	realBundleBudget.Unlock()
	t.Cleanup(func() {
		realBundleBudget.Lock()
		if realBundleBudget.users--; realBundleBudget.users == 0 {
			policyDefaultOptions.Store(nil)
		}
		realBundleBudget.Unlock()
	})
}

// Outside a real-bundle test StartPolicy keeps the production budget, and a
// real-bundle test's allowance ends with it.
func TestStartPolicyDefaultBudgetIsProductionOutsideRealBundleTests(t *testing.T) {
	t.Setenv(behavior.SessionExecutionEnv, "") // this test is about the production default, not a CI-widened one
	const source = `return {on_event=function()return true end,decide=function()return {}end,export_state=function()return {version=1,data={}}end,import_state=function()return true end}`
	limit := func(t *testing.T) time.Duration {
		m := catalogManager(t, 4, "default-budget")
		t.Cleanup(m.cancel)
		host, err := m.StartPolicy(context.Background(), source)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(host.close)
		return host.vm.Options().ExecutionLimit
	}
	if got := limit(t); got != behavior.DefaultSessionExecutionLimit {
		t.Fatal("StartPolicy does not use the production budget by default", got)
	}
	t.Run("allowance", func(t *testing.T) {
		allowRealBundleExecution(t)
		if got := limit(t); got != realBundleExecutionLimit {
			t.Fatal("real-bundle allowance was not applied", got)
		}
	})
	if got := limit(t); got != behavior.DefaultSessionExecutionLimit {
		t.Fatal("a real-bundle test's allowance outlived it", got)
	}
}

// The budget that failed in CI is charged by the stateless evaluator behind a
// pure-export read, not by the persistent session. A read that takes longer
// than the production budget fails there without the allowance and is answered
// with it, so the allowance reaches that evaluator.
func TestRealBundleAllowanceReachesThePureExportEvaluator(t *testing.T) {
	t.Setenv(behavior.SessionExecutionEnv, "") // this test is about the production default, not a CI-widened one
	const source = `return {on_event=function()return true end,decide=function()return {}end,
 export_state=function()return {version=1,data={}}end,import_state=function()return true end,
 follow_formation=function(input)local n=0;for i=1,input.spin do n=n+1 end;return {spun=n}end}`
	start := func(t *testing.T) *SessionPolicy {
		m := catalogManager(t, 4, "pure-export-budget")
		t.Cleanup(m.cancel)
		host, err := m.StartPolicy(context.Background(), source)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(host.close)
		return host
	}
	read := func(host *SessionPolicy, spin float64) error {
		_, _, _, err := host.followDecision(context.Background(), map[string]any{"spin": spin})
		return err
	}
	// Find a read that outlasts the production budget on this machine.
	spin, stalled := float64(200_000), false
	for ; spin < 1e10 && !stalled; spin *= 2 {
		stalled = errors.Is(read(start(t), spin), behavior.ErrExecutionBudget)
	}
	if !stalled {
		t.Fatal("no read outlasted the production budget")
	}
	spin /= 2
	if got := start(t).followFallback.Load().options.ExecutionLimit; got != behavior.DefaultSessionExecutionLimit {
		t.Fatal("pure-export evaluator does not run at the production budget by default", got)
	}
	t.Run("allowance", func(t *testing.T) {
		allowRealBundleExecution(t)
		host := start(t)
		if got := host.followFallback.Load().options.ExecutionLimit; got != realBundleExecutionLimit {
			t.Fatal("allowance did not reach the pure-export evaluator", got)
		}
		if err := read(host, spin); err != nil {
			t.Fatal("a read that outlasts the production budget still failed under the allowance", err)
		}
	})
}
