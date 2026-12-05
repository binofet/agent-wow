package buddynav

import (
	"context"
	"errors"
	"math"
	"testing"
)

func TestKnockbackGrazingOverheadFootprint(t *testing.T) {
	ctx := context.Background()
	start := Point{X: .3, Y: 2.2}
	const speed, upward = 14., 15.
	for _, tc := range []struct {
		name     string
		height   float32
		hitsHead bool
	}{
		{"clear_under_edge", 5, false},
		{"head_hits_edge", 3, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateMapCache(t)
			dir := regionAssetDirectories(t)
			mapFixture(t, dir, 1, start)
			w, err := newMapWindow(1, start, Point{X: start.X + speed, Y: start.Y})
			if err != nil {
				t.Fatal(err)
			}
			// The roof spans Y up to 2. The body's side passes beneath it,
			// while the centre ray sees only the flat terrain.
			<-currentMapPlanners.gate
			p, err := cachedMapPlanner(ctx, dir, w)
			if err == nil {
				roof := knockbackSurfaceReader(0, 1, tc.height, false)
				roof.window, roof.dir, roof.mapID = p.floors.window, p.floors.dir, p.floors.mapID
				p.floors = roof
			}
			currentMapPlanners.gate <- struct{}{}
			if err != nil {
				t.Fatal(err)
			}

			contact, err := PlanKnockbackContactContext(ctx, dir, 1, start, 0, speed, upward)
			if tc.hitsHead {
				if !errors.Is(err, errBodyCollision) || len(contact.Path) != 0 || KnockbackContactRefusal(err) != "static_body_obstruction" {
					t.Fatalf("head strike returned %d samples, error %v", len(contact.Path), err)
				}
				return
			}
			if err != nil || len(contact.Path) < 2 {
				t.Fatalf("open passage below the roof edge: %v", err)
			}
			last := contact.Path[len(contact.Path)-1]
			expected := 2 * upward / BodyGravity
			if contact.HorizontalStopped || last.Swimming || last.Point.Z != 0 ||
				math.Abs(last.At.Seconds()-expected) > .001 || math.Abs(float64(last.Point.X-start.X)-speed*expected) > .02 {
				t.Fatalf("ground contact %+v, horizontal stop %v", last, contact.HorizontalStopped)
			}
		})
	}
}

func TestKnockbackOverheadCannotHideTerrainAtAnotherFoot(t *testing.T) {
	// One side of the body is under a thin roof. At the same height on
	// the other side, a MAP ridge starts in the next horizontal chord.
	const height = float32(5)
	floor := func(p Point, above, below float32) (float32, bool, error) {
		ridge := p.Y > .2 && p.X >= 1
		if (p.Y < -.2 || ridge) && p.Z+above >= height && p.Z-below <= height {
			return height, true, nil
		}
		return 0, p.Z-below <= 0 && p.Z+above >= 0, nil
	}
	clear := func(a, b Point) (bool, error) {
		if a.Y < -.2 && (a.Z-height)*(b.Z-height) <= 0 {
			return false, nil
		}
		return !(a.Y > .2 && a.X < 1 && b.X >= 1 && b.Z < height), nil
	}
	water := func(Point, float32, float32) (float32, bool, error) { return 0, false, nil }
	path, err := traceBodyFall(context.Background(), []BodyMotionSample{{Point: Point{X: .3}}},
		0, 14, 15, 0, true, floor, clear, water)
	if err == nil || err.Error() != "body hits solid terrain during ascent" || len(path) != 0 {
		t.Fatalf("ridge hidden by overhang at opposite foot: path=%d err=%v", len(path), err)
	}
}
