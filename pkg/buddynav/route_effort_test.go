package buddynav

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type effortBackend struct {
	*fakeBackend
	effort *routeEffort
}

func (b effortBackend) routeEffort() *routeEffort { return b.effort }

func anywhere(Point) bool { return true }

// The Dire Maul West courtyard step (map 429, 2026-12-13, releases a78378a7
// and b5aabd93): go_to refused with "no verified recovery leg: physical
// ground has an unsupported vertical ledge at 3.6052,834.3452 (floor -33.0618
// -> -31.9496)". A manual hop from a 3 yd run-up crossed it.
func courtyardStep(rise float32) (*fakeBackend, Point, Point) {
	const lower = float32(-33.0618)
	height := func(p Point) float32 {
		if p.X > 3.6052 {
			return lower + rise
		}
		return lower
	}
	start, goal := Point{0.6, 834.3452, lower}, Point{8, 834.3452, lower + rise}
	b := fakeRoute(start, goal)
	b.groundFn = func(p Point) (float32, error) { return height(p), nil }
	b.floorFn = func(p Point, _, _ float32) (float32, error) { return height(p), nil }
	return b, start, goal
}

func TestCourtyardStepIsRefusedByVerificationAndCrossedAsHop(t *testing.T) {
	b, start, goal := courtyardStep(-31.9496 + 33.0618)
	_, err := planWithin(context.Background(), b, anywhere, "test", start, goal)
	var lip *physicalDiscontinuity
	if !errors.As(err, &lip) || !strings.Contains(err.Error(), "physical ground has an unsupported vertical ledge at 3.") ||
		!strings.Contains(err.Error(), "(floor -33.0618 -> -31.9496)") {
		t.Fatal("fixture does not reproduce the live refusal:", err)
	}
	effort := &routeEffort{maxRise: HopClearRise}
	path, err := planWithin(context.Background(), effortBackend{b, effort}, anywhere, "test", start, goal)
	if err != nil || len(path) < 2 || distance(path[len(path)-1], goal) > EndpointTolerance {
		t.Fatal("a 1.11 yd rise within hop height was still refused:", err)
	}
	if len(effort.notes) != 1 || effort.notes[0].Kind != FallbackHop || !strings.Contains(effort.notes[0].Detail, "rise 1.11 yd") {
		t.Fatal("the hop was not reported as a fact:", effort.notes)
	}
	// The lip is 2.9 yd along the route: the run-up fact says so.
	if !strings.Contains(effort.notes[0].Detail, "before the lip 2.9 yd") {
		t.Fatal("run-up fact is wrong:", effort.notes[0].Detail)
	}
	for i := 1; i < len(path); i++ {
		if path[i].Z < path[i-1].Z {
			t.Fatal("route does not climb monotonically across the step", path)
		}
	}
}

func TestLedgeAboveHopHeightNeedsTheMeshCorridor(t *testing.T) {
	b, start, goal := courtyardStep(1.9)
	effort := &routeEffort{maxRise: HopClearRise}
	_, err := planWithin(context.Background(), effortBackend{b, effort}, anywhere, "test", start, goal)
	var lip *physicalDiscontinuity
	if !errors.As(err, &lip) {
		t.Fatal("a 1.9 yd rise was crossed as a hop:", err)
	}
	effort = &routeEffort{maxRise: HopClearRise, mesh: true}
	path, err := planWithin(context.Background(), effortBackend{b, effort}, anywhere, "test", start, goal)
	if err != nil || len(path) < 2 {
		t.Fatal("the navmesh corridor was refused:", err)
	}
	if len(effort.notes) != 1 || effort.notes[0].Kind != FallbackMeshHeight || !strings.Contains(effort.notes[0].Detail, "unsupported vertical ledge") {
		t.Fatal("mesh-corridor fallback not reported:", effort.notes)
	}
}

// Live refusals "navigation physical floor ...: no physical floor" (library
// bridge at (108,619,-27)) and "... is not ground-walkable".
func TestUnprovenSamplesFollowTheCorridorAtMeshHeight(t *testing.T) {
	start, goal := Point{108, 615, -27}, Point{108, 623, -27}
	for _, tc := range []struct {
		name, want string
		break_     func(*fakeBackend)
	}{
		{"no physical floor", "no measured physical floor", func(b *fakeBackend) {
			b.floorFn = func(p Point, h, _ float32) (float32, error) {
				if p.Y > 618 && p.Y < 620 {
					return 0, errNoPhysicalFloor
				}
				return h, nil
			}
		}},
		{"static collision", "segment not proven ground-walkable", func(b *fakeBackend) { b.walkErr = errBodyCollision }},
		{"terrain unavailable", "", func(b *fakeBackend) { b.terrainOK = false }},
		{"floor off the mesh layer", "physical floor differs from mesh layer", func(b *fakeBackend) {
			b.floorFn = func(p Point, h, _ float32) (float32, error) {
				if p.Y > 618 && p.Y < 620 {
					return h - 6, nil
				}
				return h, nil
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := fakeRoute(start, goal)
			tc.break_(b)
			if _, err := planWithin(context.Background(), b, anywhere, "test", start, goal); err == nil {
				t.Fatal("fixture is not refused by verification")
			}
			effort := &routeEffort{maxRise: HopClearRise, mesh: true}
			path, err := planWithin(context.Background(), effortBackend{b, effort}, anywhere, "test", start, goal)
			if err != nil || len(path) < 2 || distance(path[len(path)-1], goal) > EndpointTolerance {
				t.Fatal("corridor refused:", err)
			}
			for _, q := range path {
				if q.Z != -27 {
					t.Fatal("route left mesh height", path)
				}
			}
			if tc.want == "" {
				return
			}
			if len(effort.notes) == 0 || effort.notes[0].Kind != FallbackMeshHeight || !strings.Contains(effort.notes[0].Detail, tc.want) {
				t.Fatal("fallback not reported:", effort.notes)
			}
		})
	}
}

// The two refusals that stay hard.
func TestNoCorridorAndLethalFallStayRefused(t *testing.T) {
	start, goal := Point{0, 0, 40}, Point{8, 0, 40}
	none := fakeRoute(start, goal)
	none.findErr = errors.New("no polygon path")
	effort := &routeEffort{maxRise: HopClearRise, mesh: true}
	if _, err := planWithin(context.Background(), effortBackend{none, effort}, anywhere, "test", start, goal); err == nil {
		t.Fatal("a route was invented without a navmesh corridor")
	}
	// The corridor itself runs over a 20 yd cliff edge.
	bottom := float32(20)
	height := func(p Point) float32 {
		if p.X > 4 {
			return bottom
		}
		return 40
	}
	cliffAt := func() *fakeBackend {
		b := fakeRoute(start, Point{4, 0, 40}, Point{4.05, 0, bottom}, Point{8, 0, bottom})
		b.groundFn = func(p Point) (float32, error) { return height(p), nil }
		b.floorFn = func(p Point, _, _ float32) (float32, error) { return height(p), nil }
		return b
	}
	_, err := planWithin(context.Background(), effortBackend{cliffAt(), effort}, anywhere, "test", start, Point{8, 0, bottom})
	var fall *dangerousFall
	if !errors.As(err, &fall) || fall.drop != 20 {
		t.Fatal("a 20 yd fall was accepted:", err)
	}
	// A drop under the bound on the corridor is followed, and reported.
	bottom = 34
	path, err := planWithin(context.Background(), effortBackend{cliffAt(), effort}, anywhere, "test", start, Point{8, 0, bottom})
	if err != nil || len(path) < 2 || len(effort.notes) == 0 {
		t.Fatal("a 6 yd drop on the corridor was refused or unreported:", err, effort.notes)
	}
}

func TestRouteReportKeepsDistinctFacts(t *testing.T) {
	r := &RouteReport{}
	r.add(RouteFallback{Kind: FallbackHop, At: Point{1, 1, 1}})
	r.add(RouteFallback{Kind: FallbackHop, At: Point{1.1, 1, 1}})
	r.add(RouteFallback{Kind: FallbackMeshHeight, At: Point{1, 1, 1}})
	r.add(RouteFallback{Kind: FallbackHop, At: Point{9, 1, 1}})
	if len(r.Fallbacks) != 3 || strings.Join(r.Kinds(), ",") != "hop,mesh_height" {
		t.Fatal(r)
	}
	var none *RouteReport
	none.add(RouteFallback{})
	if none.Kinds() != nil {
		t.Fatal("nil report")
	}
}
