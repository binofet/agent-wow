package world

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// The two waits cut just before the c1508 relog at 2372847 ms were still
// suppressing body pulls at 284114 ms of c1509, well past the 120 s limit.
func TestClearAreaPullCooldownAcrossRelog(t *testing.T) {
	ctx := context.Background()
	src := rangedRouteSource(t, "")
	old, err := behavior.NewSession(ctx, "before-relog", src)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	const last = 2372847
	for _, tc := range []struct {
		name                string
		at, cut, now, tries int
		wantPull            bool
	}{
		{"remaining millisecond", last, 2350359, 97511, 1, false},
		{"elapsed before relog counts", last, 2350359, 97512, 1, true},
		{"new cut still cooling", last, last, 119999, 1, false},
		{"captured age", last, last, 284114, 1, true},
		{"previously restored future stamp", 284114, last, 1, 1, true},
		{"same visit attempts spent", last, last, 284114, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := leaderPlanObservation()
			g := fallbackGUID(fallbackNPC)
			o.Players["3"].X = 12
			o.Targets[g].Entry = 4242
			o.Targets[g].X, o.Targets[g].Y = 55, 10
			saved, err := old.State(ctx)
			if err != nil {
				t.Fatal(err)
			}
			tasks := saved.Checkpoint["data"].(map[string]any)["tasks"].(map[string]any)["data"].(map[string]any)
			tasks["clockMs"] = float64(tc.at)
			tasks["bossIdleCut"] = map[string]any{g: float64(tc.cut)}
			tasks["bossTries"] = map[string]any{"mapId": float64(o.GetMapId()), "visitId": fallbackGUID(o.VisitId), "tries": map[string]any{g: float64(tc.tries)}}
			// Hold the first decision exactly at the boundary, including
			// across an ordinary policy reload in the restored session.
			const entry = "local function decide(frame)\n"
			fixed := strings.Replace(src, entry, entry+fmt.Sprintf("    frame.clock.monotonicMs=%d\n", tc.now), 1)
			host, err := behavior.NewSessionWithOptions(ctx, fallbackSession, fixed, behavior.SessionOptions{Restore: &behavior.SessionRestore{Checkpoint: saved.Checkpoint, FromSessionID: "before-relog"}})
			if err != nil {
				t.Fatal(err)
			}
			defer host.Close()
			p := &fallbackPolicyTest{t: t, host: host}
			p.decide(observeSparseEncounter(t, p, o))
			if _, err := host.Reload(ctx, fixed+"\n-- reload\n", host.Status().Revision); err != nil {
				t.Fatal(err)
			}
			waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "cut", "spellId": 3018, "settleMs": 0, "markIcon": 0})
			for range 2 {
				settleSurvey(t, p, p.decide(observeSparseEncounter(t, p, o)), anchorFloor)
				settleSight(t, p, p.decide(observeSparseEncounter(t, p, o)), func(int) bool { return true })
			}
			plan := planOf(t, decideSettling(t, p, o).Output)
			pull := planHistoryHas(plan, "boss_step_started", "no_sight_firing_point")
			skipped := planHistoryHas(plan, "target_skipped", "no_sight_firing_point")
			if pull != tc.wantPull || skipped == pull {
				t.Fatalf("pull=%t skipped=%t, want pull=%t (history %v)", pull, skipped, tc.wantPull, plan["history"])
			}
		})
	}
}

// Start with a policy that saved both a stale cut and valid recent retries.
// Replacing the Lua VM keeps this session's clock. A later relog resets it.
func TestClearAreaRetryClocksReloadThenRelog(t *testing.T) {
	ctx := context.Background()
	src := rangedRouteSource(t, "")
	o := leaderPlanObservation()
	legacy := strings.Replace(src, "tasks=transient_tasks and transient_tasks.export_state(),", fmt.Sprintf(`
        tasks={version=1,data={retired={},clockMs=284114,
            bossIdleCut={stale=2372847,recent=284100},interceptMiss={patrol=284001},
            evadeAt=284111,ladderRelogAt=77598,offMesh={at=284110,n=2},
            idle={mapId=%d,since=-2339447,at=284114,idleMs=2623561},
            ladder={since=-2339447,at=269363,exhaustedAt=236595,acts={retry=3}}}},`, o.GetMapId()), 1)
	host, err := behavior.NewSession(ctx, "legacy", legacy)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	if _, err := host.Reload(ctx, src, host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	check := func(host *behavior.Session, offset float64) map[string]any {
		t.Helper()
		saved, err := host.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		s := saved.Checkpoint["data"].(map[string]any)["tasks"].(map[string]any)["data"].(map[string]any)
		cuts, miss := s["bossIdleCut"].(map[string]any), s["interceptMiss"].(map[string]any)
		step, ladder := s["offMesh"].(map[string]any), s["ladder"].(map[string]any)
		if cuts["stale"] != -offset || cuts["recent"] != 284100-offset || miss["patrol"] != 284001-offset ||
			s["evadeAt"] != 284111-offset || s["ladderRelogAt"] != 77598-offset || step["at"] != 284110-offset ||
			ladder["at"] != 269363-offset || ladder["exhaustedAt"] != 236595-offset {
			t.Fatalf("retry times with origin offset %v: %+v", offset, s)
		}
		if step["n"] != float64(2) || ladder["acts"].(map[string]any)["retry"] != float64(3) ||
			ladder["since"] != s["idle"].(map[string]any)["since"] {
			t.Fatalf("lost recovery attempts or their idle period: %+v", s)
		}
		return saved.Checkpoint
	}
	next, err := behavior.NewSessionWithOptions(ctx, fallbackSession, src, behavior.SessionOptions{
		Restore: &behavior.SessionRestore{Checkpoint: check(host, 0), FromSessionID: "legacy"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	p := &fallbackPolicyTest{t: t, host: next}
	p.decide(observeSparseEncounter(t, p, o))
	check(next, 284114)
}
