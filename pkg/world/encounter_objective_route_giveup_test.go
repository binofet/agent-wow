package world

import (
	"context"
	"testing"
)

// K24 (15 Dec 2026): Hollin's lead held waiting_for_route_alternative on one
// unroutable target for 15+ minutes. A standing definite route refusal must be
// bounded: the lead sets the target aside and, with no other survivor left to
// choose, ends with that fact instead of waiting forever. Nothing is pressed or
// replayed on the way, and the decision survives a policy reload.
func TestObjectiveRouteRefusalIsBoundedAndSetsTheTargetAside(t *testing.T) {
	p, o, source, _ := objectiveRouteRefusalFixture(t, false, false)
	var out map[string]any
	waited := 0
	for i := 0; i < 60; i++ {
		out = p.decide(observeRanged(t, p, o, true)).Output
		obj := out["leadObjective"].(map[string]any)
		if out["action"] != nil || p.host.Status().Pending != 0 {
			t.Fatal("route refusal pressed or replayed an action", i, out)
		}
		if obj["phase"] == "waiting_for_route_alternative" {
			waited++
			continue
		}
		if waited > 0 && obj["phase"] != "route_unavailable_target_set_aside" {
			break
		}
	}
	obj := out["leadObjective"].(map[string]any)
	if waited == 0 || waited > 45 || obj["phase"] != "remaining_targets_route_unavailable" {
		t.Fatalf("route refusal not bounded: waited %d decisions, last %v", waited, obj)
	}
	give, _ := obj["routeGiveUp"].(map[string]any)
	if give["target"] != fallbackGUID(fallbackNPC) || give["phase"] != "creature_clearance_route_unavailable" || obj["selectedGuid"] != nil {
		t.Fatal("give-up did not name the refused target and route", obj)
	}
	if _, err := p.host.Reload(context.Background(), source, p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	out = p.decide(observeRanged(t, p, o, true)).Output
	obj = out["leadObjective"].(map[string]any)
	if obj["phase"] != "remaining_targets_route_unavailable" || obj["selectedGuid"] != nil || out["action"] != nil {
		t.Fatal("reload re-selected the set-aside target", out)
	}
}
