package buddynav

import (
	"context"
	"math"
)

// How far along a ledge a route may look for a place to cross it, how often it
// measures, and how many measured crossings it will try to route through.
const (
	ledgeSlideYards    = 16.0
	ledgeSlideStep     = 0.5
	ledgeCrossingTries = 3
	ledgeEdgeRise      = 0.2 // between samples an eighth of a yard apart
)

// floorNear is the physical floor under q on the mesh layer nearest q.Z, as
// the route sampler measures it.
func (p *planner) floorNear(ctx context.Context, q Point) (float32, bool) {
	h, err := p.ground(q)
	if err != nil || !finite(h) || math.Abs(float64(h-q.Z)) > 2 {
		return 0, false
	}
	terrain, ok, err := p.terrain(q)
	if err != nil {
		return 0, false
	}
	if !ok || !finite(terrain) || terrain <= -10000 {
		if !p.allowsCollisionOnlyFloor(q) {
			return 0, false
		}
		terrain = float32(math.NaN())
	}
	floor, err := p.floor(ctx, q, h, terrain)
	if err != nil || !finite(floor) || floor < h-2 || floor > h+floorMeshAbove {
		return 0, false
	}
	return floor, true
}

// The navmesh joins two surfaces along a whole shared edge when their height
// difference is within its generator's climb limit somewhere along it. Where a
// ramp runs beside a floor that difference grows from nothing at the ramp's
// foot to more than a body can step, and the shortest corridor cuts across the
// tall part. The ledge is real there and stays refused. This looks along the
// same ledge for a place where the two floors are within one ordinary ground
// step and routes through it. It measures; every section returned is still a
// complete route from plan, sampled and checked like any other.
func crossLedgeWhereWalkable(ctx context.Context, start, dest Point, lip *physicalDiscontinuity,
	floor func(Point) (float32, bool), plan func(Point, Point) ([]Point, error)) []Point {
	dx, dy := float64(lip.to.X-lip.from.X), float64(lip.to.Y-lip.from.Y)
	n := math.Hypot(dx, dy)
	if n < 1e-4 {
		return nil
	}
	dx, dy = dx/n, dy/n // direction of travel across the ledge
	at := Point{(lip.from.X + lip.to.X) / 2, (lip.from.Y + lip.to.Y) / 2, lip.floorFrom.Z}
	offset := func(q Point, x, y, d float64, z float32) Point {
		return Point{q.X + float32(x*d), q.Y + float32(y*d), z}
	}
	// Where does the same ledge lie a little to either side? That gives its
	// direction without assuming the route met it square on.
	second := func(side float64) (Point, bool) {
		base := offset(at, -dy, dx, side, lip.floorFrom.Z)
		var previous float32
		known := false
		for t := -3.0; t <= 3.0; t += 0.125 {
			q := offset(base, dx, dy, t, lip.floorFrom.Z)
			if known {
				q.Z = previous
			}
			h, ok := floor(q)
			// The near floor ends where the next fine sample is missing on
			// its layer or stands apart from it by more than a slope could.
			if known && (!ok || math.Abs(float64(h-previous)) > ledgeEdgeRise) {
				return offset(base, dx, dy, t-0.0625, lip.floorFrom.Z), true
			}
			if !ok {
				continue
			}
			previous, known = h, true
		}
		return Point{}, false
	}
	tried := 0
	for _, side := range [...]float64{1.5, -1.5} {
		beside, ok := second(side)
		if !ok {
			continue
		}
		ex, ey := float64(beside.X-at.X), float64(beside.Y-at.Y)
		length := math.Hypot(ex, ey)
		if length < 0.5 {
			continue
		}
		ex, ey = ex/length, ey/length // along the ledge, away from the refused crossing
		mx, my := -ey, ex             // across it, from the near floor to the far one
		if mx*dx+my*dy < 0 {
			mx, my = -mx, -my
		}
		near, far := lip.floorFrom.Z, lip.floorTo.Z
		for d := ledgeSlideStep; d <= ledgeSlideYards && tried < ledgeCrossingTries; d += ledgeSlideStep {
			if ctx.Err() != nil {
				return nil
			}
			centre := offset(at, ex, ey, d, near)
			low := offset(centre, mx, my, -0.75, near)
			high := offset(centre, mx, my, 0.75, far)
			var okLow, okHigh bool
			if low.Z, okLow = floor(low); !okLow {
				break // the near floor ends here; the ledge is not followed past it
			}
			if high.Z, okHigh = floor(high); !okHigh {
				break
			}
			near, far = low.Z, high.Z
			if math.Abs(float64(far-near)) > bodyGroundStep {
				continue
			}
			tried++
			first, err := plan(start, low)
			if err != nil || len(first) < 2 {
				continue
			}
			across, err := plan(first[len(first)-1], high)
			if err != nil || len(across) < 2 {
				continue
			}
			rest, err := plan(across[len(across)-1], dest)
			if err != nil || len(rest) < 2 {
				continue
			}
			if path := joinGroundLegs(first, across, rest); path != nil {
				return path
			}
		}
	}
	return nil
}
