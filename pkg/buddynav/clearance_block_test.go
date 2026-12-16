package buddynav

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// Dire Maul West, 16 Dec: the tank's two approach refusals, from the policy
// recordings (self, target and creature positions, Lua's clearance radii).
func TestClearanceBlockNamesTheRegionsThatRefusedTheRoute(t *testing.T) {
	dir := os.Getenv("BUDDY_NAV_DMW_TEST_DATA_DIR")
	if dir == "" {
		t.Skip("set BUDDY_NAV_DMW_TEST_DATA_DIR to navigation data with map 429")
	}
	if _, e := os.Stat(filepath.Join(dir, "mmaps", "429.mmap")); os.IsNotExist(e) {
		t.Skip("map 429 absent")
	} else if e != nil {
		t.Fatal(e)
	}
	melee := func(self, target Point) Point {
		h := math.Atan2(float64(self.Y-target.Y), float64(self.X-target.X))
		return Point{X: target.X + float32(3*math.Cos(h)), Y: target.Y + float32(3*math.Sin(h)), Z: target.Z}
	}
	for _, c := range []struct {
		name          string
		self, target  Point
		regions       []GroundClearance
		goalInside    bool
		wantInBlocked []int
	}{
		// 00:38:48: the target's own packmates, 12-20 yd from it, carry
		// 21-22 yd clearances: every melee point lies inside them.
		{"goal inside the target's pack", Point{11.140815, 503.911, -3.566011}, Point{-13.336998, 504.84256, -3.5663462}, []GroundClearance{
			{Point{-28.6, 511.1, -3.49}, 22}, {Point{-27.4, 507.0, -3.48}, 21}, {Point{-24.9, 509.2, -3.48}, 21}, {Point{-33.4, 505.2, -3.48}, 21},
		}, true, []int{0, 1, 2}},
		// 00:57:43: the only walkable way to the lower room passes 11 yd
		// from 11471 (-56.6,535.2) and the edge of 11472 (-82.3,508.5).
		{"route through a doorway", Point{7.312273, 499.6229, -3.5644693}, Point{-23.8289, 533.5071, -4.3955393}, []GroundClearance{
			{Point{-56.60083, 535.24786, -4.3955393}, 20}, {Point{-82.342766, 508.49548, -4.399741}, 20}, {Point{-60.4682, 544.4301, -4.3955393}, 20}, {Point{-49.8, 549.2, -4.4}, 21},
		}, false, []int{0}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			path, e := PlanMapContext(ctx, dir, 429, c.self, melee(c.self, c.target))
			if e != nil || len(path) < 2 {
				t.Fatal("ground route", e)
			}
			_, e = RouteWithClearances(ctx, dir, 429, path, c.regions, true)
			var block *ClearanceBlock
			if !errors.Is(e, ErrGroundClearance) || !errors.As(e, &block) || block.GoalInside != c.goalInside {
				t.Fatalf("refusal not described: %v", e)
			}
			for _, i := range c.wantInBlocked {
				if !slices.Contains(block.Regions, i) {
					t.Fatalf("region %d (%v) not named among %v", i, c.regions[i].Center, block.Regions)
				}
			}
			if c.goalInside && slices.Contains(block.Regions, 3) {
				t.Fatal("named a region whose radius does not reach the goal", block.Regions)
			}
			// Without the named regions the same route is accepted.
			var rest []GroundClearance
			for i, r := range c.regions {
				if !slices.Contains(block.Regions, i) {
					rest = append(rest, r)
				}
			}
			if _, e := RouteWithClearances(ctx, dir, 429, path, rest, true); e != nil {
				t.Fatal("route still refused without the named regions", e)
			}
		})
	}
}
