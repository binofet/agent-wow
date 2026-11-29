package buddynav

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestClearanceKeepsWallsAndOtherSupportedFloorsPassable(t *testing.T) {
	dir := os.Getenv("BUDDY_NAV_MAP_TEST_DATA_DIR")
	if dir == "" {
		t.Skip("set BUDDY_NAV_MAP_TEST_DATA_DIR to copied map 109")
	}
	if _, e := os.Stat(filepath.Join(dir, "mmaps", "109.mmap")); os.IsNotExist(e) {
		t.Skip("copied map 109 absent")
	} else if e != nil {
		t.Fatal(e)
	}
	for _, c := range []struct {
		name                 string
		start, end, creature Point
	}{
		{"wall", Point{-518.1412, -106.4368, -91.21468}, Point{-517.3412, -106.0368, -91.21352}, Point{-504.14117, -87.4368, -90.82755}},
		{"stacked floors", Point{-477.4, 48.2, -189.72966}, Point{-478, 48, -189.72966}, Point{-478, 45, -173.6697}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			path, e := PlanMapContext(ctx, dir, 109, c.start, c.end)
			if e != nil || len(path) < 2 {
				t.Fatal("ground route", e)
			}
			// Both endpoints enter the radius and move toward the creature.
			// Only a real obstruction can make this direction legal.
			if distance(c.end, c.creature) >= 24 || distance(c.end, c.creature) >= distance(c.start, c.creature) {
				t.Fatal("bad occlusion control")
			}
			for _, sample := range []Point{path[0], path[len(path)-1]} {
				a, b := sample, c.creature
				a.Z += 1.5
				b.Z += 1.5
				if clear, e := LineOfSightContext(ctx, dir, 109, a, b); e != nil || clear {
					t.Fatal("expected occluded client ray", a, b, e)
				}
			}
			checked, e := RouteWithClearances(ctx, dir, 109, path, []GroundClearance{{Center: c.creature, Radius: 24}}, false)
			if e != nil || &checked[0] != &path[0] {
				t.Fatal("changed an occluded ground route", e)
			}
		})
	}
}
func TestClearanceRetreatDoesNotCrossAnOverlappingRegion(t *testing.T) {
	yes := func(Point, Point) (bool, error) { return true, nil }
	a, b := Point{X: 1}, Point{X: 3}
	old := GroundClearance{Center: Point{}, Radius: 10}
	if clear, e := clearanceLeg(a, b, old, yes); e != nil || !clear {
		t.Fatal("outward leg denied", e)
	}
	neighbor := GroundClearance{Center: Point{X: 5}, Radius: 3}
	if clear, e := clearanceLeg(a, b, neighbor, yes); e != nil || clear {
		t.Fatal("outward leg entered the next pack", e)
	}
	missing := errors.New("missing collision")
	if clear, e := clearanceLeg(b, a, old, func(Point, Point) (bool, error) { return false, missing }); clear || !errors.Is(e, missing) {
		t.Fatal("missing collision became safe", e)
	}
}
