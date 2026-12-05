package buddyactions

import (
	"strings"
	"testing"
)

// Canonical dependencies have their own module returns. A fault injected into
// the follow policy must replace its final return, never a class dependency.
func replaceFinalFollowPolicyReturn(t *testing.T, source, old, replacement string, count int) string {
	t.Helper()
	if old != "return M" || count != 1 {
		t.Fatal("expected one final follow-module return")
	}
	at := strings.LastIndex(source, old)
	if at < 0 || strings.TrimSpace(source[at+len(old):]) != "" {
		t.Fatal("final follow policy return missing")
	}
	return source[:at] + replacement + source[at+len(old):]
}
