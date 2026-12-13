package behavior

import (
	"context"
	"strings"
	"testing"
	"time"
)

// The environment widens only the default; explicit options and an unset
// variable behave as before, and a malformed value is refused.
func TestSessionDefaultExecutionLimitEnvironment(t *testing.T) {
	const source = "return {on_event=function(event) end, decide=function() return {} end, export_state=function() return {version=1, data={}} end, import_state=function(state) end}"
	limit := func(options SessionOptions) time.Duration {
		t.Helper()
		session, err := NewSessionWithOptions(context.Background(), "limit-env", source, options)
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		return session.Options().ExecutionLimit
	}
	t.Setenv(SessionExecutionEnv, "")
	if got := limit(SessionOptions{}); got != DefaultSessionExecutionLimit {
		t.Fatalf("unset environment changed the default: %s", got)
	}
	t.Setenv(SessionExecutionEnv, "2000")
	if got := limit(SessionOptions{}); got != 2*time.Second {
		t.Fatalf("environment default not applied: %s", got)
	}
	if got := limit(SessionOptions{ExecutionLimit: 7 * time.Millisecond}); got != 7*time.Millisecond {
		t.Fatalf("explicit limit must win: %s", got)
	}
	for _, bad := range []string{"soon", "0", "-5"} {
		t.Setenv(SessionExecutionEnv, bad)
		if _, err := NewSessionWithOptions(context.Background(), "limit-env", source, SessionOptions{}); err == nil || !strings.Contains(err.Error(), SessionExecutionEnv) {
			t.Fatalf("malformed value %q must be refused, got %v", bad, err)
		}
	}
}
