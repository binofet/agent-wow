package buddynav

import (
	"context"
	"errors"
	"math"
	"testing"
)

// A flat floor at -27.8 south of y=619.28 and, north of it, a ramp that rises
// toward smaller x from its foot at x=113.5. This is the shape measured in
// Dire Maul west (map 429) where the route planner refused a 1.4 yd ledge.
// With foot beyond reach the ramp never comes down to the floor.
type rampBesideFloor struct{ foot float64 }

func (r rampBesideFloor) height(q Point) (float32, bool) {
	if q.X < 90 || q.X > 130 || q.Y < 600 || q.Y > 640 {
		return 0, false
	}
	if q.Y < 619.28 {
		return -27.8, true
	}
	return -27.8 + float32(math.Max(0, (r.foot-float64(q.X))*0.27)), true
}

// floor answers only for the layer near q.Z, as the real lookup does: asked
// at the lower floor's height it does not find the top of a tall ledge.
func (r rampBesideFloor) floor(q Point) (float32, bool) {
	h, ok := r.height(q)
	if !ok || math.Abs(float64(h-q.Z)) > 1.3 {
		return 0, false
	}
	return h, true
}

// plan walks the straight line and refuses, like the route sampler, any rise
// over a yard between fine samples.
func (r rampBesideFloor) plan(a, b Point) ([]Point, error) {
	steps := int(math.Ceil(distance(a, b) * 16))
	if steps == 0 {
		return nil, errors.New("no movement")
	}
	out := make([]Point, 0, steps/16+2)
	var previous Point
	for i := 0; i <= steps; i++ {
		t := float32(i) / float32(steps)
		q := Point{a.X + (b.X-a.X)*t, a.Y + (b.Y-a.Y)*t, 0}
		h, ok := r.height(q)
		if !ok {
			return nil, errNoPhysicalFloor
		}
		q.Z = h
		if i > 0 && math.Abs(float64(q.Z-previous.Z)) > 1 {
			return nil, &physicalDiscontinuity{from: previous, to: q, floorFrom: previous, floorTo: q}
		}
		if i%16 == 0 || i == steps {
			out = append(out, q)
		}
		previous = q
	}
	return out, nil
}

func TestRouteCrossesALedgeWhereItsRiseIsWalkable(t *testing.T) {
	world := rampBesideFloor{foot: 113.5}
	start, dest := Point{109.89, 614.72, -27.8}, Point{100, 625, 0}
	dest.Z, _ = world.height(dest)
	_, err := world.plan(start, dest)
	var lip *physicalDiscontinuity
	if !errors.As(err, &lip) || lip.floorTo.Z-lip.floorFrom.Z < 1 {
		t.Fatal("fixture's straight route does not meet the tall side of the ramp", err)
	}
	path := crossLedgeWhereWalkable(context.Background(), start, dest, lip, world.floor, world.plan)
	if len(path) < 3 || path[0] != start || distance(path[len(path)-1], dest) > 0.01 {
		t.Fatal("no route through a walkable part of the ledge", path)
	}
	crossed := false
	for i := 1; i < len(path); i++ {
		if rise := math.Abs(float64(path[i].Z - path[i-1].Z)); rise > 1 {
			t.Fatal("route still steps over the tall ledge", path[i-1], path[i])
		}
		if path[i-1].Y < 619.28 && path[i].Y >= 619.28 {
			crossed = true
			if path[i].X < 111 {
				t.Fatal("route crossed where the rise is not an ordinary step", path[i])
			}
		}
	}
	if !crossed {
		t.Fatal("route never reached the ramp", path)
	}
}

func TestLedgeWithNoWalkablePartStaysRefused(t *testing.T) {
	world := rampBesideFloor{foot: 200} // the ramp is a yard or more above the floor everywhere in reach
	start, dest := Point{109.89, 614.72, -27.8}, Point{100, 625, 0}
	dest.Z, _ = world.height(dest)
	_, err := world.plan(start, dest)
	var lip *physicalDiscontinuity
	if !errors.As(err, &lip) {
		t.Fatal("fixture has no ledge", err)
	}
	if path := crossLedgeWhereWalkable(context.Background(), start, dest, lip, world.floor, world.plan); path != nil {
		t.Fatal("a ledge that is tall everywhere was crossed", path)
	}
}
