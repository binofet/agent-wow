package world

import (
	"testing"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// Live 5d608814 Dire Maul West: the objective selected a Crystal Totem that
// hovers about ten yards above the only walkable floor. Every approach was
// refused with follow_navigation_unavailable ("destination: no nearby ground
// polygon"), yet the objective stayed in waiting_for_stopped_body and selected
// the same target again for 45 minutes without telling the planner.
func TestOwnerGoalObjectiveNavmeshRefusalRequestsOnePlan(t *testing.T) {
	for _, phase := range []string{"follow_navigation_unavailable", "follow_navigation_invalid_target"} {
		t.Run(phase, func(t *testing.T) {
			p, o, _, _ := objectiveRouteRefusalFixture(t, false, false, func(r *behavior.ActionReceipt) {
				r.Payload["phase"], r.Payload["native_movement_phase"] = phase, phase
				r.Payload["detail"] = "client navmesh planner: find navigation path: destination: no nearby ground polygon"
			})
			o.TargetMovement.Phase = phase
			p.decide(observeRanged(t, p, o, true))
			out := p.decide(observeRanged(t, p, o, true)).Output
			obj := out["leadObjective"].(map[string]any)
			g := out["goalIntent"].(map[string]any)
			request, _ := g["plannerRequest"].(map[string]any)
			if obj["phase"] != "waiting_for_route_alternative" || obj["goalStatus"] != "blocked" || obj["reason"] != phase ||
				g["phase"] != "planning" || request["reason"] != "child_navigation_blocked" || out["action"] != nil || p.host.Status().Pending != 0 {
				t.Fatal("navmesh refusal was silently retried instead of reported", obj, g, out["action"])
			}
			receipt, _ := obj["movementReceipt"].(map[string]any)
			payload, _ := receipt["payload"].(map[string]any)
			if payload["detail"] == nil || payload["native_movement_phase"] != phase {
				t.Fatal("planner notice lost the refusal's own reason", obj)
			}
		})
	}
}

// A planner timeout measured no geometry. It is not reported as an
// unreachable target and does not block the objective on the planner.
func TestOwnerGoalObjectiveNavmeshTimeoutIsNotARouteRefusal(t *testing.T) {
	const phase = "follow_navigation_timeout"
	p, o, _, _ := objectiveRouteRefusalFixture(t, false, false, func(r *behavior.ActionReceipt) {
		r.Payload["phase"], r.Payload["native_movement_phase"] = phase, phase
	})
	o.TargetMovement.Phase = phase
	p.decide(observeRanged(t, p, o, true))
	out := p.decide(observeRanged(t, p, o, true)).Output
	obj := out["leadObjective"].(map[string]any)

	g := out["goalIntent"].(map[string]any)
	if obj["phase"] == "waiting_for_route_alternative" || obj["goalStatus"] == "blocked" || g["plannerRequest"] != nil {
		t.Fatal("planner timeout became a route refusal", obj, g)
	}
}
