package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// The environment widens the standalone limit only when the caller names none.
func TestDefaultExecutionEnvironmentAppliesOnlyWithoutExplicitLimit(t *testing.T) {
	t.Setenv(defaultExecutionMSEnv, "") // Do not depend on the caller's environment.
	source := filepath.Join(t.TempDir(), "spin.lua")
	if err := os.WriteFile(source, []byte("return {decide=function() while true do end end}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	spin := func(extra ...string) string {
		var out bytes.Buffer
		err := run(append([]string{"-mode", "evaluate", "-source", source}, extra...), strings.NewReader("{}"), &out)
		if !errors.Is(err, behavior.ErrExecutionBudget) {
			t.Fatalf("spinning policy must exhaust its budget, got %v", err)
		}
		return err.Error()
	}
	if got := spin(); !strings.Contains(got, "(5ms configured)") {
		t.Fatalf("unset environment keeps the 5 ms default: %s", got)
	}
	t.Setenv(defaultExecutionMSEnv, "20")
	if got := spin(); !strings.Contains(got, "(20ms configured)") {
		t.Fatalf("environment default not applied: %s", got)
	}
	if got := spin("-execution-ms", "7"); !strings.Contains(got, "(7ms configured)") {
		t.Fatalf("explicit flag must win: %s", got)
	}
	if got := spin("-execution-profile", "standalone"); !strings.Contains(got, "(20ms configured)") {
		t.Fatalf("the named standalone profile is the same default and must widen: %s", got)
	}
	if got := spin("-execution-profile", "session"); !strings.Contains(got, "(50ms configured)") {
		t.Fatalf("explicit profile must win: %s", got)
	}
	t.Setenv(defaultExecutionMSEnv, "soon")
	var out bytes.Buffer
	if err := run([]string{"-mode", "evaluate", "-source", source}, strings.NewReader("{}"), &out); err == nil || !strings.Contains(err.Error(), defaultExecutionMSEnv) {
		t.Fatalf("malformed environment must be refused, got %v", err)
	}
}
