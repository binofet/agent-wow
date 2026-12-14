package behavior

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// A policy's top level runs once at load to build its tables. It gets
// SessionLoadLimit, not the per-callback execution limit, so a large bundle
// loads on a starved host. Callbacks keep the execution limit, and a top level
// that never returns still fails.
func TestSessionLoadHasItsOwnLimit(t *testing.T) {
	const slowTop = `local n = 0
for i = 1, 5000000 do n = n + i end
local function slow() local m = 0 for i = 1, 5000000 do m = m + i end return m end
return {
  decide = function(frame) if frame.input.slow then slow() end return {n = n} end,
  on_event = function(e) return true end,
  export_state = function() return {version = 1, data = {}} end,
  import_state = function(c) return true end,
}`
	options := SessionOptions{ExecutionLimit: 20 * time.Millisecond}
	started := time.Now()
	s, err := NewSessionWithOptions(context.Background(), "load-budget", slowTop, options)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if took := time.Since(started); took <= options.ExecutionLimit {
		t.Skipf("top level took %s, not longer than the %s execution limit", took, options.ExecutionLimit)
	}
	if _, err := s.Decide(context.Background(), map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Reload(context.Background(), slowTop+"\n-- edited", s.Status().Revision); err != nil {
		t.Fatal("reload of a slow top level:", err)
	}
	if _, err := s.Decide(context.Background(), map[string]any{"slow": true}); !errors.Is(err, ErrExecutionBudget) || !strings.Contains(err.Error(), "20ms configured") {
		t.Fatal("a slow callback must still hit the execution limit:", err)
	}

	defer func(limit time.Duration) { SessionLoadLimit = limit }(SessionLoadLimit)
	SessionLoadLimit = 50 * time.Millisecond
	_, err = NewSessionWithOptions(context.Background(), "load-forever", "while true do end", options)
	if !errors.Is(err, ErrExecutionBudget) || !strings.Contains(err.Error(), "load session policy") || !strings.Contains(err.Error(), "50ms configured") {
		t.Fatal("a top level that never returns must fail at the load limit:", err)
	}
}
