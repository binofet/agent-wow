package world

import (
	"context"
	"testing"
)

// Khadgar, DMW 17 Dec 03:54-04:12 (c1504, c1505): 17 min with no pull. Eldreth
// with no navmesh within 60 yd and no sight firing point were skipped, every
// never-stop retry cleared the skips, and the same survey skipped them again.
// From one anchor the retry rung clears a target at most retry_skip_limit (1)
// times; then the target stays skipped and the retry, with nothing else to
// clear, falls through (nil) to the next rung. A new anchor retries it again.
func TestRetryRungGivesUpATargetSkippedAgainFromTheSameAnchor(t *testing.T) {
	host := urgencyModule(t, "encounter-tasks.lua",
		`local r=module.ladder_rung(frame.input.plan,{},"retry",0);local n=0;for _ in pairs(frame.input.plan.skipped or {}) do n=n+1 end;return {rung=r or "none",skipped=n,plan=frame.input.plan}`)
	retry := func(plan map[string]any) (string, float64, map[string]any) {
		t.Helper()
		out, err := host.Decide(context.Background(), map[string]any{"plan": plan})
		if err != nil {
			t.Fatal(err)
		}
		next, _ := out.Output["plan"].(map[string]any)
		return out.Output["rung"].(string), out.Output["skipped"].(float64), next
	}
	anchor := map[string]any{"x": -6.5, "y": 535.4, "z": -4.4}
	plan := map[string]any{"anchor": anchor, "skipped": map[string]any{"e1": "no_sight_firing_point"}}
	rung, n, plan := retry(plan)
	if rung != "retry" || n != 0 {
		t.Fatalf("first retry: want the skip cleared, got rung %s, %v skipped", rung, n)
	}
	// The survey skips it again from the same anchor.
	plan["skipped"] = map[string]any{"e1": "no_sight_firing_point"}
	rung, n, plan = retry(plan)
	if rung != "none" || n != 1 {
		t.Fatalf("second skip from the same anchor: want no retry (next rung) and the target kept skipped, got rung %s, %v skipped", rung, n)
	}
	// Another target skipped alongside it is still retried once.
	plan["skipped"] = map[string]any{"e1": "no_sight_firing_point", "e2": "route_enters_avoid_zone"}
	rung, n, plan = retry(plan)
	if rung != "retry" || n != 1 {
		t.Fatalf("a new skip: want a retry that keeps only the given-up target, got rung %s, %v skipped", rung, n)
	}
	// From a new anchor the given-up target is retried again.
	plan["anchor"] = map[string]any{"x": 40.0, "y": 500.0, "z": -4.4}
	plan["skipped"] = map[string]any{"e1": "no_sight_firing_point"}
	if rung, n, _ = retry(plan); rung != "retry" || n != 0 {
		t.Fatalf("a new anchor: want the target retried, got rung %s, %v skipped", rung, n)
	}
}
