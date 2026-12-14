package behavior

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestSessionLargePolicyDoesNotSpendExecutionBudgetOnCompilation(t *testing.T) {
	// Compile the helper without running its body at initialization.
	source := "local function helper(n)\n" + strings.Repeat("n = n + 1\n", 7000) + "return n\nend\n" + `
return {
    decide = function(frame) return {cursor=frame.cursor} end,
    on_event = function() return true end,
    export_state = function() return {version=1, data={}} end,
    import_state = function() return true end,
}
`
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	session, err := NewSession(ctx, "compile-budget", source)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	decision, err := session.Decide(ctx, nil)
	if err != nil || decision.Output["cursor"] != "0" {
		t.Fatalf("first decision %+v: %v", decision.Output, err)
	}
}

func TestSessionInitializationHonorsParentAndExecutionDeadlines(t *testing.T) {
	t.Run("canceled parent", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		session, err := NewSession(ctx, "canceled", "this is invalid Lua")
		if session != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("session=%v error=%v", session, err)
		}
	})
	t.Run("nonterminating initialization", func(t *testing.T) {
		// The subject is the load limit stopping the loop before the
		// parent's 2 s. The top level runs under SessionLoadLimit, not the
		// per-callback default, so shorten it below the parent's deadline.
		t.Setenv(SessionExecutionEnv, "")
		defer func(limit time.Duration) { SessionLoadLimit = limit }(SessionLoadLimit)
		SessionLoadLimit = 200 * time.Millisecond
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		session, err := NewSession(ctx, "loop", "while true do end")
		if session != nil || !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			t.Fatalf("session=%v error=%v parent=%v", session, err, ctx.Err())
		}
	})
}

func TestRepeatedSessionSourceSharesOnlyCompiledCode(t *testing.T) {
	ctx := context.Background()
	start := func(id, source string) *Session {
		t.Helper()
		s, err := NewSession(ctx, id, source)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		return s
	}
	first := start("first", sessionPolicyV1)
	sessionReserve(t, first, sessionDecide(t, first))
	second := start("second", sessionPolicyV1)
	firstDecide, secondDecide := first.vm.callbacks["decide"], second.vm.callbacks["decide"]
	if firstDecide.Proto != secondDecide.Proto {
		t.Fatal("identical session source was recompiled")
	}
	decision := sessionDecide(t, second)
	if firstDecide == secondDecide || len(second.Outstanding()) != 0 ||
		decision.Output["session"] != "second" || decision.Output["decisions"] != float64(1) {
		t.Fatal("fresh session inherited closures, state or action custody", decision.Output)
	}
	if _, err := NewSessionWithOptions(ctx, "bounded", sessionPolicyV1, SessionOptions{SourceBytes: 1}); err == nil {
		t.Fatal("reused code bypassed the source size limit")
	}
	if _, err := NewSessionWithOptions(ctx, "bounded", sessionPolicyV1, SessionOptions{ExecutionLimit: time.Nanosecond}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("fresh initialization did not honor its deadline: %v", err)
	}
	if _, err := NewSession(ctx, "invalid", "return {}"); err == nil {
		t.Fatal("missing callbacks were accepted")
	}
	invalidExport := strings.Replace(sessionPolicyV1, "version=1", "version=0", 1)
	if _, err := NewSession(ctx, "bad-export", invalidExport); err == nil {
		t.Fatal("an invalid initial checkpoint was accepted")
	}
	if _, err := first.Reload(ctx, sessionPolicyV2, first.Status().Revision); err == nil {
		t.Fatal("a replacement that rejects this session's checkpoint was accepted")
	}
	if after := start("after", sessionPolicyV1); after.vm.callbacks["decide"].Proto != firstDecide.Proto {
		t.Fatal("a rejected source displaced the accepted code")
	}
	start("different", sessionPolicyV2)
	if again := start("again", sessionPolicyV1); again.vm.callbacks["decide"].Proto == firstDecide.Proto {
		t.Fatal("evicted session code was retained")
	}
}
