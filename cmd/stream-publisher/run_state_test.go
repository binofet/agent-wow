package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A run that stops publishing must be visible from outside within a tick
// (14 Dec: a revoked run went unnoticed for 26 minutes). The run-state file
// holds one line naming the run, whether it is live, offline or ended, and why.
func TestRunStateFileSaysWhenARunEndsAndWhy(t *testing.T) {
	f := newFixture(t)
	state := filepath.Join(t.TempDir(), "run-state")
	f.publisher.cfg.RunStatePath = state
	read := func() string {
		t.Helper()
		data, err := os.ReadFile(state)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(string(data), "\n") != 1 {
			t.Fatalf("run state is not one line: %q", data)
		}
		return string(data)
	}
	f.media("Arlen", 1, 3, video, keyframe)
	f.tick()
	if line := read(); !strings.Contains(line, " run run-1 live: accepted by the relay with ") {
		t.Fatal("a live run is not reported", line)
	}
	f.publisher.mu.Lock()
	current := f.publisher.session
	f.publisher.mu.Unlock()
	f.publisher.revoke(current, relayError{status: http.StatusGone, text: `{"error":"generation_offline"}`})
	line := read()
	if !strings.Contains(line, " run run-1 ended: ") || !strings.Contains(line, "generation_offline") {
		t.Fatal("a revoked run is not reported as ended with its reason", line)
	}
	if _, err := time.Parse(time.RFC3339, strings.Fields(line)[0]); err != nil {
		t.Fatal("run state has no time", line)
	}
	// Later ticks keep saying it ended; they never report it live again.
	f.now = f.now.Add(4 * time.Second)
	f.tick()
	if line := read(); !strings.Contains(line, " run run-1 ended: ") {
		t.Fatal("the ended run was reported otherwise", line)
	}
}

// Without the option nothing is written.
func TestRunStateFileIsOptional(t *testing.T) {
	f := newFixture(t)
	f.media("Arlen", 1, 3, video, keyframe)
	f.tick()
	entries, _ := os.ReadDir(f.root)
	for _, entry := range entries {
		if strings.Contains(entry.Name(), "run-state") {
			t.Fatal("run state written without --run-state", entry.Name())
		}
	}
}
