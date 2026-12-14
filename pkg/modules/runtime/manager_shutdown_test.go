package modrt

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	modrunner "github.com/agent-wow/agent-wow/pkg/modules/runner"
)

type slowDownRunner struct {
	mu      sync.Mutex
	delay   time.Duration
	fail    map[string]bool
	removes map[string]bool
	downs   []string
	active  int
	peak    int
}

func (r *slowDownRunner) Up(context.Context, modrunner.Launch) error { return nil }

func (r *slowDownRunner) Down(ctx context.Context, l modrunner.Launch) error {
	r.mu.Lock()
	r.downs = append(r.downs, l.Project)
	r.active++
	r.peak = max(r.peak, r.active)
	r.mu.Unlock()
	defer func() { r.mu.Lock(); r.active--; r.mu.Unlock() }()
	select {
	case <-time.After(r.delay):
	case <-ctx.Done():
		return ctx.Err()
	}
	if r.fail[l.Project] {
		return errors.New("compose down failed")
	}
	return nil
}

func (r *slowDownRunner) ForceRemove(_ context.Context, l modrunner.Launch) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.removes[l.Project] = true
	if l.Project == "aw-test-unremovable" {
		return 0, errors.New("docker unavailable")
	}
	return 2, nil
}

func shutdownManager(runner modrunner.Runner, projects []string) *Manager {
	m := New(nil, runner, nil)
	m.order = nil
	for _, project := range projects {
		m.order = append(m.order, project)
		m.instances[project] = &instance{attempted: true, launch: modrunner.Launch{Project: project}}
	}
	return m
}

// Every started module is brought down even when each down is slow: downs
// run side by side within their own limit instead of one shared budget.
func TestCloseBringsEveryModuleDownInParallel(t *testing.T) {
	defer func(limit time.Duration, parallel int) { moduleDownLimit, moduleDownParallel = limit, parallel }(moduleDownLimit, moduleDownParallel)
	moduleDownLimit, moduleDownParallel = 2*time.Second, 8
	runner := &slowDownRunner{delay: 300 * time.Millisecond, removes: map[string]bool{}}
	var projects []string
	for i := range 15 {
		projects = append(projects, fmt.Sprintf("aw-test-%d", i))
	}
	m := shutdownManager(runner, projects)
	m.instances["aw-test-never-started"] = &instance{launch: modrunner.Launch{Project: "aw-test-never-started"}}
	m.order = append(m.order, "aw-test-never-started")
	started := time.Now()
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if len(runner.downs) != 15 {
		t.Fatalf("downs %v", runner.downs)
	}
	if runner.peak < 2 || runner.peak > 8 {
		t.Fatalf("parallel downs peaked at %d, want 2..8", runner.peak)
	}
	// 15 downs of 300 ms in sequence take 4.5 s; eight at a time about 0.6 s.
	if took := time.Since(started); took > 3*time.Second {
		t.Fatalf("close took %s", took)
	}
}

// A module still comes down only after every module that requires it.
func TestCloseBringsDependentsDownFirst(t *testing.T) {
	runner := &slowDownRunner{delay: 50 * time.Millisecond, removes: map[string]bool{}}
	m := shutdownManager(runner, []string{"base", "middle", "top", "other"})
	m.instances["middle"].launch.Manifest.Requires = []string{"base"}
	m.instances["top"].launch.Manifest.Requires = []string{"middle", "base"}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	at := map[string]int{}
	for i, project := range runner.downs {
		at[project] = i
	}
	if len(runner.downs) != 4 || at["top"] > at["middle"] || at["middle"] > at["base"] {
		t.Fatalf("down order %v", runner.downs)
	}
}

// A module whose down fails has its containers force-removed; only one that
// may still be running is an error.
func TestCloseForceRemovesWhatDownLeft(t *testing.T) {
	runner := &slowDownRunner{removes: map[string]bool{},
		fail: map[string]bool{"aw-test-stuck": true, "aw-test-unremovable": true}}
	m := shutdownManager(runner, []string{"aw-test-ok", "aw-test-stuck", "aw-test-unremovable"})
	err := m.Close()
	if !runner.removes["aw-test-stuck"] || !runner.removes["aw-test-unremovable"] || runner.removes["aw-test-ok"] {
		t.Fatalf("force removals %v", runner.removes)
	}
	if err == nil || !strings.Contains(err.Error(), "compose down failed") || !strings.Contains(err.Error(), "docker unavailable") {
		t.Fatalf("close error %v", err)
	}
}
