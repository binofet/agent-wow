package buddynav

import (
	"context"
	"errors"
	"math"
	"os"
	"testing"
	"time"
)

func TestKnockbackWallStopsHorizontalButRequiresMeasuredFloor(t *testing.T) {
	for _, mode := range []string{"wall", "floor_only", "ceiling", "unknown_wall"} {
		t.Run(mode, func(t *testing.T) {
			stop := &knockbackHorizontalStop{sweep: func(a, b Point) (knockbackBodyContact, bool, error) {
				if mode != "wall" || a.X >= 1 || b.X < 1 {
					return knockbackBodyContact{}, false, nil
				}
				return knockbackBodyContact{wall: true, normal: Point{X: -1}, fraction: float64((1 - a.X) / (b.X - a.X))}, true, nil
			}}
			floor := func(p Point, above, below float32) (float32, bool, error) {
				return 0, 0 >= p.Z-below && 0 <= p.Z+above, nil
			}
			clear := func(a, b Point) (bool, error) {
				if mode == "unknown_wall" && max(a.X, b.X) >= 1 {
					return false, errors.New("missing collision data")
				}
				if mode == "ceiling" && a.Z < 4 && b.Z >= 4 {
					return false, nil
				}
				if mode != "floor_only" && a.X < 1 && b.X >= 1 {
					return false, nil
				}
				return true, nil
			}
			water := func(Point, float32, float32) (float32, bool, error) { return 0, false, nil }
			path, err := traceBodyFallWithHorizontalStop(context.Background(), []BodyMotionSample{{Point: Point{Z: 2}}}, 0, 4, 8, 0, true, floor, clear, water, stop)
			if mode == "unknown_wall" {
				if err == nil || len(path) != 0 {
					t.Fatal("unknown geometry invented contact", path, err)
				}
				return
			}
			// A vertical ceiling remains unverified after XY stops and is never ground.
			if mode == "ceiling" {
				if err == nil || len(path) != 0 {
					t.Fatal("ceiling became landing", path, err)
				}
				return
			}
			if err != nil || len(path) < 2 {
				t.Fatal(path, err)
			}
			last := path[len(path)-1]
			if math.Abs(float64(last.Point.Z)) > .001 || last.At < time.Second || last.Swimming {
				t.Fatal("wall was reported as ground", last)
			}
			if mode == "floor_only" {
				if stop.stopped || last.Point.X <= 1 {
					t.Fatal("free flight was clipped", stop, last)
				}
				return
			}
			if !stop.stopped || stop.at > 250*time.Millisecond || last.Point.X >= 1 || last.Point.X < .98 {
				t.Fatal("unmeasured wall stop", stop, last)
			}
			var prev BodyMotionSample
			for _, p := range path {
				if p.At < prev.At || p.At > stop.at && p.Point.X != last.Point.X {
					t.Fatal("nonmonotonic flight or XY resumed", path)
				}
				if math.Abs(float64(p.Point.Z)-(2+bodyElevation(p.At.Seconds(), 8))) > .05 {
					t.Fatal("wall changed vertical gravity clock", p)
				}
				prev = p
			}
		})
	}
}

func TestCopiedWestKnockbackWallFindsRealFloor(t *testing.T) {
	dir := os.Getenv("BUDDY_NAV_POOL_TEST_DATA_DIR")
	if dir == "" {
		t.Skip("set BUDDY_NAV_POOL_TEST_DATA_DIR to copied client geometry")
	}
	start := Point{37.30794906616211, 194.79364013671875, -3.474928855895996}
	bearing := math.Atan2(float64(float32(-.8769416213035583)), float64(float32(-.4805968403816223)))
	contact, err := PlanKnockbackContactContext(context.Background(), dir, 429, start, bearing, 12.5, -float64(float32(-20.399999618530273)))
	path := contact.Path
	if err != nil || len(path) < 2 {
		t.Fatal("actual impulse did not reach a physical floor", err, path)
	}
	last := path[len(path)-1]
	impact := contact.Impact
	if impact == nil || impact.RestartFall || impact.AtMs < 900 || impact.AtMs > 1100 {
		t.Fatal("original rising side contact lost its vertical flight", impact)
	}
	at := time.Duration(impact.AtMs) * time.Millisecond
	vx, vy := 12.5*math.Cos(bearing), 12.5*math.Sin(bearing)
	tx, ty := impact.Tangent(vx, vy)
	wantX := float64(start.X) + vx*at.Seconds() + tx*(last.At-at).Seconds()
	wantY := float64(start.Y) + vy*at.Seconds() + ty*(last.At-at).Seconds()
	if last.Swimming || math.Abs(float64(last.Point.Z)-float64(start.Z)) > .05 || last.At < 2*time.Second || last.At > 2200*time.Millisecond || last.FallTime != last.At ||
		math.Hypot(tx, ty) < 1 || math.Hypot(float64(last.Point.X)-wantX, float64(last.Point.Y)-wantY) > .01 {
		t.Fatal("wrong floor, slide or elapsed fall at wall", last, impact)
	}
}
