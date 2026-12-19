package world

import (
	"context"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/behavior"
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

// A long stationary hunt can exhaust the first target's route cooldown
// before reaching another eligible target further down the regular queue.
func TestObjectiveExpiredRouteYieldsToFreshCandidate(t *testing.T) {
	for _, mode := range []string{"fresh", "protected", "all_tried", "active", "first_active", "older_retry"} {
		t.Run(mode, func(t *testing.T) {
			p, o := leadObjectiveFixture(t, fallbackSelf)
			o.MeleeKnown, o.Spells = true, nil
			first, second := fallbackGUID(fallbackNPC), fallbackGUID(fallbackNPC+1)
			o.Players[fallbackGUID(fallbackSelf)].Moving = true
			objectiveTick(t, p, o, "waiting_for_stopped_body")
			o.Players[fallbackGUID(fallbackSelf)].Moving = false

			// Restore a lead between picks. The first target's exclusion has
			// expired at the next observation. No approach or strike is in flight.
			ctx := context.Background()
			snapshot, err := p.host.State(ctx)
			if err != nil {
				t.Fatal(err)
			}
			lead := snapshot.Checkpoint["data"].(map[string]any)["commands"].(map[string]any)["data"].(map[string]any)["leadObjective"].(map[string]any)
			history := map[string]any{first: float64(1)}
			lead["unroutable"] = history
			want := second
			switch mode {
			case "protected":
				o.Targets[second].Protected = true
				want = first
			case "all_tried":
				history[second] = float64(1)
				want = first
			case "older_retry":
				history[first], history[second] = float64(2), float64(1)
			case "first_active":
				history[first], history[second] = float64(1200), float64(1)
			case "active":
				history[second] = float64(1200)
				want = first
			}
			restored, err := behavior.NewSessionWithOptions(ctx, fallbackSession, withClassModules(readEncounterBundle(t)),
				behavior.SessionOptions{Restore: &behavior.SessionRestore{Checkpoint: snapshot.Checkpoint, FromSessionID: fallbackSession}})
			if err != nil {
				t.Fatal(err)
			}
			defer restored.Close()
			p.host = restored
			observeSparseEncounter(t, p, o) // Advance past the original lead request sequence.
			out := objectiveTick(t, p, o, "guardian_selected").Output
			if got := out["leadObjective"].(map[string]any)["selectedGuid"]; got != want || out["action"] != nil {
				t.Fatalf("picked %v, want %s, action=%v", got, want, out["action"])
			}
		})
	}
}
