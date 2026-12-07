package buddynav

import (
	"context"
	"errors"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/o0olele/detour-go/detour"
)

// Keep two connected ground polygons but remove the connection to the third.
// This gives an actual multi-polygon partial corridor, not a fabricated path.
func partialGuidanceMesh(t *testing.T) (*planner, Point, Point) {
	p := testMesh(t)
	tile := p.mesh.GetTile(0)
	base := p.mesh.GetPolyRefBase(tile)
	p.mesh.SetPolyFlags(base|1, 1)
	for i := 0; i < int(tile.Header.PolyCount); i++ {
		for index := tile.Polys[i].FirstLink; index != detour.DT_NULL_LINK; index = tile.Links[index].Next {
			if tile.Links[index].Ref == base|2 {
				tile.Links[index].Ref = 0
			}
		}
	}
	return p, Point{-8898, -98, 90}, Point{-8898, -87, 90}
}

func TestPartialGuidanceRequiresOptInAndSeparatelyVerifiedPhysicalLeg(t *testing.T) {
	p, a, b := partialGuidanceMesh(t)
	w, _ := newRecoveryWindow(0, a, b)
	calls := 0
	physical := func(goal Point) ([]Point, error) {
		calls++
		return planWithin(context.Background(), &hillBackend{planner: p}, w.contains, "test map", a, goal)
	}
	if points, err := recoveryLeg(context.Background(), p, w, a, b, physical); err == nil || len(points) != 0 || calls != 0 {
		t.Fatal("strict caller accepted partial", points, err, calls)
	}
	points, err := recoveryLegMode(context.Background(), p, w, a, b, physical, true)
	var incomplete *PartialGuidance
	if !errors.As(err, &incomplete) || len(points) < 2 || distance(points[len(points)-1], a) <= 1 || distance(points[len(points)-1], b) <= 2 {
		t.Fatal(points, err)
	}
	if !validRecoveryLeg(points, w, a, points[len(points)-1], b) || calls != 1 {
		t.Fatal("unverified prefix", points, calls)
	}
}

func TestPartialGuidanceCannotAuthorizeWallFloorWaterNoProgressOrCanceledLeg(t *testing.T) {
	for _, mode := range []string{"wall", "floor", "water", "no_progress", "canceled", "disconnected"} {
		t.Run(mode, func(t *testing.T) {
			p, a, b := partialGuidanceMesh(t)
			if mode == "disconnected" {
				p = surfaceRetryFixture(t, "wall")
				a, b = Point{-8898, -99, 90}, Point{-8898, -91, 90}
			}
			w, _ := newRecoveryWindow(0, a, b)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls := 0
			points, err := recoveryLegMode(ctx, p, w, a, b, func(goal Point) ([]Point, error) {
				calls++
				h := &hillBackend{planner: p}
				switch mode {
				case "wall":
					h.walkErr = errors.New("positive collision wall")
				case "floor":
					h.floorFn = func(_ Point, z float32) (float32, error) { return z + 3, nil }
				case "water":
					for _, s := range p.routeSurfaces {
						p.mesh.SetPolyFlags(s.ref, 8)
					}
					h.floorFn = func(_ Point, z float32) (float32, error) { return z - 1.9, nil }
				case "no_progress":
					return []Point{a, a}, nil
				case "canceled":
					cancel()
					return []Point{a, goal}, nil
				}
				return planWithin(ctx, h, w.contains, "test map", a, goal)
			}, true)
			var incomplete *PartialGuidance
			if err == nil || errors.As(err, &incomplete) || len(points) != 0 {
				t.Fatal("unsafe partial escaped", mode, points, err)
			}
			if mode == "disconnected" && calls != 0 {
				t.Fatal("no usable corridor reached physical planner")
			}
			if mode == "canceled" && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		})
	}
}

// Optional static-client-asset regression for the exact original 847yd query.
// It does not reconstruct historical creatures, body control or live arrival.
func TestPhysicalPartialGuidanceForRecordedLongEntryQuery(t *testing.T) {
	root := os.Getenv("BUDDY_NAV_ENTRY_TEST_DATA_DIR")
	if root == "" {
		t.Skip("set independent static navigation assets")
	}
	a, b := Point{-4590.41, 1632.08, 93.9738}, Point{-3837.79, 1250.23, 160.223}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	began := time.Now()
	if points, err := PlanLegContext(context.Background(), root, 1, a, b); err == nil || len(points) != 0 {
		t.Fatal("strict query falsely complete", len(points), err)
	}
	points, err := PlanLegProgressContext(context.Background(), root, 1, a, b)
	var incomplete *PartialGuidance
	if !errors.As(err, &incomplete) || len(points) < 2 {
		t.Fatal(len(points), err)
	}
	w, _ := newRecoveryWindow(1, a, b)
	end := points[len(points)-1]
	if !validRecoveryLeg(points, w, a, end, b) || distance(end, b) >= distance(a, b) {
		t.Fatal("no verified headway", points)
	}
	runtime.ReadMemStats(&after)
	t.Logf("static strict+progress queries: points=%d start=%+v endpoint=%+v remaining=%.3f original=%.3f elapsed=%s totalAllocatedBytes=%d", len(points), points[0], end, distance(end, b), distance(a, b), time.Since(began), after.TotalAlloc-before.TotalAlloc)
}
