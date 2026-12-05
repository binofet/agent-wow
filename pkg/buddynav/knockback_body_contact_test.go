package buddynav

import (
	"context"
	"errors"
	"math"
	"testing"
)

func TestKnockbackRetainsTangentAndRestartsOnlyAtBodyCap(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		wallHeight, roofHeight float32
		rotate, reset          bool
	}{
		{"side_only", 3, 0, false, false},
		{"side_and_top", 6, 0, false, true},
		{"rotated_side_and_top", 6, 0, true, true},
		{"earlier_ceiling", 6, 2.2, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateMapCache(t)
			dir := regionAssetDirectories(t)
			start := Point{X: .1, Y: .1}
			mapFixture(t, dir, 1, start)
			bearing := math.Atan2(4, 3)
			if tc.rotate {
				bearing = math.Atan2(3, 4)
			}
			window, err := newMapWindow(1, start, Point{X: 5, Y: 5})
			if err != nil {
				t.Fatal(err)
			}
			f := knockbackSurfaceReader(1.1, 0, tc.roofHeight, true)
			for i := range f.models["faces"].groups[0].vertices[:4] {
				v := &f.models["faces"].groups[0].vertices[i]
				if v.Z > 0 {
					v.Z = tc.wallHeight
				}
				if tc.rotate {
					v.X, v.Y = v.Y, v.X
				}
			}
			ctx := context.Background()
			<-currentMapPlanners.gate
			planner, err := cachedMapPlanner(ctx, dir, window)
			if err == nil {
				f.window, f.dir, f.mapID = planner.floors.window, planner.floors.dir, planner.floors.mapID
				planner.floors = f
			}
			currentMapPlanners.gate <- struct{}{}
			if err != nil {
				t.Fatal(err)
			}
			contact, err := PlanKnockbackContactContext(ctx, dir, 1, start, bearing, 5, 9)
			if tc.roofHeight != 0 {
				if !errors.Is(err, errBodyCollision) || len(contact.Path) != 0 {
					t.Fatal("a different first ceiling became a measured wall/landing", contact, err)
				}
				return
			}
			if err != nil || len(contact.Path) < 2 {
				t.Fatal("missing measured trajectory", err)
			}
			last := contact.Path[len(contact.Path)-1]
			normal, tangent := last.Point.X, last.Point.Y
			if tc.rotate {
				normal, tangent = tangent, normal
			}
			if math.Abs(float64(normal)-.85) > .015 || math.Abs(float64(tangent-start.Y)-4*last.At.Seconds()) > .015 ||
				last.Point.Z != 0 || last.Swimming {
				t.Fatalf("ground position did not retain tangential travel: %+v", last)
			}
			if tc.reset {
				if last.FallTime <= 0 || last.FallTime >= last.At || math.Abs((last.At-last.FallTime).Seconds()-.75/3) > .003 {
					t.Fatal("the launch clock and the fall from the cap contact must be distinct", last)
				}
			} else if last.FallTime != last.At {
				t.Fatal("side-only collision reset the vertical clock", last)
			}
		})
	}
}

// A short triangular edge can strike the interior of the top face without
// crossing any translated corner or leading side of the body.
func TestKnockbackSweepsInteriorOfCapBeforeOrApartFromSide(t *testing.T) {
	a, b, c := Point{-.05, -.05, 2}, Point{.05, -.05, 2}, Point{0, .05, 2}
	side, cap := knockbackTriangleContact(a, b, c, Point{X: .1, Z: .6})
	if side <= 1 || math.Abs(float64(cap)-.5) > .0001 {
		t.Fatal("lost interior top feature", side, cap)
	}
	for _, p := range []*Point{&a, &b, &c} {
		p.Y += 1
	}
	side, cap = knockbackTriangleContact(a, b, c, Point{X: .1, Z: .6})
	if side <= 1 || cap <= 1 {
		t.Fatal("displaced triangle became body contact", side, cap)
	}
}

func TestKnockbackRefusesSecondPhysicalWallOnSlide(t *testing.T) {
	f := knockbackSurfaceReader(1.1, 0, 0, true)
	g := &f.models["faces"].groups[0]
	// A second actual vertical quad crosses the surviving Y velocity.
	g.vertices = append(g.vertices, Point{0, -2, 0}, Point{-2, -2, 0}, Point{-2, -2, 6}, Point{0, -2, 6})
	g.triangles = append(g.triangles, [3]uint32{4, 5, 6}, [3]uint32{4, 6, 7})
	ctx := context.Background()
	stop := &knockbackHorizontalStop{sweep: func(a, b Point) (knockbackBodyContact, bool, error) { return f.knockbackBodyContact(ctx, a, b) }}
	floor := func(p Point, above, below float32) (float32, bool, error) {
		return 0, p.Z-below <= 0 && p.Z+above >= 0, nil
	}
	water := func(Point, float32, float32) (float32, bool, error) { return 0, false, nil }
	clear := func(a, b Point) (bool, error) { return f.lineOfSightAtMinimum(ctx, a, b, 0) }
	path, err := traceBodyFallWithHorizontalStop(ctx, []BodyMotionSample{{Point: Point{X: .1, Y: .1}}}, math.Atan2(4, 3), 5, 9, 0, true, floor, clear, water, stop)
	if !errors.Is(err, errBodyCollision) || len(path) != 0 {
		t.Fatal("second wall produced a landing", path, err)
	}
}
