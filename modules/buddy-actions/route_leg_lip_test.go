package buddyactions

import (
	"context"
	"math"
	"testing"
)

// Lua's route_leg check (behaviors/instance-entry.lua) on every pair of
// returned points: 3D step <= 2 yd; a rise <= 1.2 yd, or <= 1.6 yd along a
// slope of at most 50 degrees; a drop <= 1.6 yd.
func checkLuaWalkable(t *testing.T, path []position) {
	t.Helper()
	for i := 1; i < len(path); i++ {
		a, b := path[i-1], path[i]
		rise := float64(b.z - a.z)
		run := math.Hypot(float64(b.x-a.x), float64(b.y-a.y))
		if distance(a, b) > 2.00001 || rise > 1.20001 && (rise > 1.60001 || rise > 1.19*run) || -rise > 1.60001 {
			t.Fatalf("segment %d (%v -> %v) breaks the walking contract: rise %.2f run %.2f", i, a, b, rise, run)
		}
	}
}

// DMW library approach, 15 Dec (deep dive #10): Go's relaxed leg stepped up
// 1.5 yd over 0.1 yd at (124.1,363.2,-3.48) -> (124.2,363.2,-1.98), and Lua
// refused all 63 such legs as route_waypoints_malformed.
var libraryLipBase, libraryLipTop = position{x: 124.1, y: 363.2, z: -3.48}, position{x: 124.2, y: 363.2, z: -1.98}

func libraryApproach(from position) []position {
	path := []position{from}
	for x := from.x + 1; x < libraryLipBase.x; x++ {
		path = append(path, position{x: x, y: from.y, z: from.z})
	}
	return append(path, libraryLipBase, libraryLipTop, position{x: 126.2, y: 363.2, z: -1.98}, position{x: 128.2, y: 363.2, z: -1.98})
}

func TestRouteLegNeverPresentsTheLibraryLipAsAWalk(t *testing.T) {
	path, edge, cut := walkableRoutePrefix(libraryApproach(position{x: 119.1, y: 363.2, z: -3.48}))
	if cut || edge == nil || edge.from != libraryLipBase || edge.to != libraryLipTop ||
		math.Abs(float64(edge.rise)-1.5) > 1e-4 || math.Abs(float64(edge.run)-0.1) > 1e-4 {
		t.Fatalf("lip not reported: %+v cut=%v", edge, cut)
	}
	if path[len(path)-1] != libraryLipBase {
		t.Fatal("leg does not end at the lip's base", path[len(path)-1])
	}
	checkLuaWalkable(t, path)
}

func TestRouteLegSplitsSlopesAndKeepsWalkOffDrops(t *testing.T) {
	start := position{x: 0, y: 0, z: 0}
	for _, tc := range []struct {
		name string
		path []position
		edge bool
	}{
		{"slope rise 1.5 over 2.5", []position{start, {x: 2.5, z: 1.5}}, false},
		{"long flat corridor", []position{start, {x: 9}}, false},
		{"walk-off drop 1.5 over 0.1", []position{start, {x: 1}, {x: 1.1, z: -1.5}}, false},
		{"steep downhill 4 over 4", []position{start, {x: 4, z: -4}}, false},
		{"rise 1.0 lip", []position{start, {x: 0.1, z: 1}}, false},
		{"vertical rise 1.2", []position{start, {x: 1}, {x: 1.1, z: 1.2}}, false},
		{"vertical rise 1.25", []position{start, {x: 1}, {x: 1.1, z: 1.25}}, true},
		{"vertical drop 3", []position{start, {x: 1}, {x: 1.1, z: -3}}, true},
	} {
		path, edge, cut := walkableRoutePrefix(tc.path)
		if cut || (edge != nil) != tc.edge {
			t.Fatalf("%s: edge %+v cut %v", tc.name, edge, cut)
		}
		if !tc.edge && path[len(path)-1] != tc.path[len(tc.path)-1] {
			t.Fatalf("%s: walkable leg shortened", tc.name)
		}
		checkLuaWalkable(t, path)
	}
}

// The live leg came from the planner's hop fallback (a lip within hop
// height), which is what relaxes the one-step rule.
func hopFallback(ctx context.Context) {
	if f, ok := ctx.Value(routeFactsKey{}).(*routeFacts); ok {
		f.mu.Lock()
		f.rows = append(f.rows, "hop: rise 1.50 yd is within hop height")
		f.mu.Unlock()
	}
}

func TestRouteLegEndsAtAnUnwalkableStepAndReportsIt(t *testing.T) {
	s, f, req := routeLegRig(t)
	from := playerPosition(f.world.Self)
	// Shift the live lip in front of the body: the same rise over the same run.
	dx, dy, dz := from.x-119.1, from.y-363.2, from.z-(-3.48)
	shift := func(p position) position { return position{x: p.x + dx, y: p.y + dy, z: p.z + dz} }
	var path []position
	for _, p := range libraryApproach(position{x: 119.1, y: 363.2, z: -3.48}) {
		path = append(path, shift(p))
	}
	end := path[len(path)-1]
	req.X, req.Y, req.Z = end.x, end.y, end.z
	s.planLegPath = func(ctx context.Context, _ string, _ uint32, _, _ position) ([]position, error) {
		hopFallback(ctx)
		return path, nil
	}
	out, err := s.PlanRouteLeg(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	e := out.UnwalkedEdge
	base, top := shift(libraryLipBase), shift(libraryLipTop)
	if e == nil || e.From.X != base.x || e.To.Z != top.z || math.Abs(float64(e.Rise)-1.5) > 1e-3 ||
		out.GuidanceStatus != "partial_corridor" || out.GoalReached || out.Endpoint.X != base.x {
		t.Fatal("unwalkable step not reported as a partial leg", out)
	}
	var got []position
	for _, p := range out.PlannedPoints {
		got = append(got, position{x: p.X, y: p.Y, z: p.Z})
	}
	checkLuaWalkable(t, got)

	// From the lip's base there is nothing walkable to offer: the start
	// alone, with the step as structured geometry, never a vertical segment.
	s.planLegPath = func(ctx context.Context, _ string, _ uint32, _, _ position) ([]position, error) {
		hopFallback(ctx)
		return []position{from, {x: from.x + .1, y: from.y, z: from.z + 1.5}, {x: from.x + 2, y: from.y, z: from.z + 1.5}}, nil
	}
	out, err = s.PlanRouteLeg(context.Background(), req)
	if err != nil || out.PointCount != 1 || len(out.PlannedPoints) != 1 || out.PlannedPoints[0].X != from.x || out.PathLength != 0 ||
		out.GoalReached || out.GuidanceStatus != "partial_corridor" || out.UnwalkedEdge == nil ||
		math.Abs(float64(out.UnwalkedEdge.Rise)-1.5) > 1e-3 || math.Abs(float64(out.UnwalkedEdge.Run)-.1) > 1e-3 {
		t.Fatal("leg starting at the step did not report it as a start-only leg", out, err)
	}
}

// DMW 16 Dec: the tank's own route crosses the hollow's rim, a 1.116 yd rise
// over 0.06 yd that its body walked (seq 16042). With a 1 yd lip the leg
// stopped at the rim, the next leg started on the edge
// (route_leg_starts_at_unwalked_edge) and every plan from the hollow ended
// there. The recorded points are one walk.
func TestRouteLegWalksTheHollowRimTheTankWalked(t *testing.T) {
	rim := []position{{x: -1.623, y: 783.513, z: -33.062}, {x: -1.507, y: 783.479, z: -33.062}, {x: -1.449, y: 783.462, z: -33.062},
		{x: -1.391, y: 783.445, z: -31.946}, {x: -0.928, y: 783.308, z: -31.849}, {x: 0, y: 783.034, z: -31.653}}
	path, edge, cut := walkableRoutePrefix(rim)
	if edge != nil || cut || path[len(path)-1] != rim[len(rim)-1] {
		t.Fatalf("rim cut as a lip: edge %+v cut %v", edge, cut)
	}
	checkLuaWalkable(t, path)
	// The planner reports this step as a hop fallback (its verification
	// calls it a vertical ledge), so the leg is checked relaxed.
	if _, ok := validRouteLeg(path, rim[0], rim[len(rim)-1], true); !ok {
		t.Fatal("relaxed leg check refused the rim")
	}
}

// One walking rule: the strict leg check and the walkable prefix agree on
// every segment within the 2 yd length (Grommash, follow-up to 916).
func TestStrictLegAndWalkablePrefixShareOneRule(t *testing.T) {
	start := position{x: 0, y: 0, z: 0}
	for _, run := range []float32{0.05, 0.1, 0.5, 1, 1.25, 1.5, 1.9} {
		for _, rise := range []float32{-1.7, -1.6, -1.2, -0.5, 0, 0.5, 1, 1.116, 1.2, 1.25, 1.5, 1.6} {
			b := position{x: run, z: rise}
			if distance(start, b) > routeWalkStep {
				continue
			}
			_, edge, _ := walkableRoutePrefix([]position{start, b})
			// A second flat point keeps the leg's end away from its start.
			goal := position{x: run + 1.5, z: rise}
			_, strict := validRouteLeg([]position{start, b, goal}, start, goal)
			if strict != (edge == nil) {
				t.Fatalf("run %.2f rise %.3f: strict %v, prefix edge %v", run, rise, strict, edge != nil)
			}
		}
	}
}
