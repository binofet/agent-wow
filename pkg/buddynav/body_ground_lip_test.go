package buddynav

import (
	"context"
	"testing"
	"time"
)

// Live 13 Dec, Dire Maul West: a 0.8 yd courtyard lip (z -3.6 to -4.4) that
// the navmesh routes across refused every forward step from the tank.
func TestForwardInputWalksDownAOneYardLipButNotUpIt(t *testing.T) {
	clear := func(Point, Point) (bool, error) { return true, nil }
	lip := func(high, low float32) func(Point, float32, float32) (float32, bool, error) {
		return func(p Point, _, _ float32) (float32, bool, error) {
			if p.X < 1 {
				return high, true, nil
			}
			return low, true, nil
		}
	}
	points, err := planBodyMotion(context.Background(), Point{Z: -3.6}, 0, 7, 500*time.Millisecond, false, lip(-3.6, -4.4), clear)
	if err != nil || len(points) == 0 || points[len(points)-1].Point.Z != -4.4 {
		t.Fatal("a 0.8 yd step down must be walkable", points, err)
	}
	if _, err := planBodyMotion(context.Background(), Point{Z: -4.4}, 0, 7, 500*time.Millisecond, false, lip(-4.4, -3.6), clear); err == nil {
		t.Fatal("a 0.8 yd step up stays refused to forward input")
	}
	if _, err := planBodyMotion(context.Background(), Point{Z: 0}, 0, 7, 500*time.Millisecond, false, lip(0, -1.5), clear); err == nil {
		t.Fatal("a drop beyond one yard stays refused to forward input")
	}
}
