package buddynav

import (
	"context"
	"errors"
	"math"
	"sort"

	"github.com/o0olele/detour-go/detour"
)

// The funnel can hit a physical ledge inside the very polygon supporting an
// endpoint. Midpoints of connected Detour portals give it other places to
// turn. Each section still needs a complete, ordinarily sampled ground route.
func (p *planner) turnAroundEndpointLedge(ctx context.Context, start, dest Point, lip *physicalDiscontinuity, contains func(Point) bool, plan func(Point, Point) ([]Point, error)) []Point {
	from, _, err := p.groundRef(start)
	if err != nil {
		return nil
	}
	to, _, err := p.groundRef(dest)
	if err != nil {
		return nil
	}
	blocked, _, err := p.groundRef(lip.from)
	if err != nil || blocked != from && blocked != to {
		return nil
	}
	var strip [512]detour.DtPolyRef
	n, err := p.groundStrip(start, dest, from, to, strip[:])
	if err != nil {
		return nil
	}
	firstTurns, secondTurns := p.corridorPortalTurns(ctx, strip[:n], blocked)
	clear := func(a, b Point) (bool, error) { return p.floors.lineOfSight(ctx, a, b) }
	check := func(a, b Point) error { return p.clearMeasuredGroundStep(ctx, a, b, clear) }
	sampled := func(a, b Point) ([]Point, *Point) {
		path, err := plan(a, b)
		if err != nil {
			var ledge *physicalDiscontinuity
			if errors.As(err, &ledge) {
				return nil, &ledge.from
			}
			return nil, nil
		}
		if len(path) < 2 {
			return nil, nil
		}
		return path, nil
	}
	// Collision detours are the expensive part. Test them only once all
	// sections have a continuous physical floor and a complete mesh path.
	type endpoints struct{ start, end Point }
	certified := make(map[endpoints][]Point)
	finish := func(legs ...[]Point) []Point {
		if joinGroundLegs(legs...) == nil {
			return nil
		}
		for i, leg := range legs {
			key := endpoints{leg[0], leg[len(leg)-1]}
			safe, known := certified[key]
			if !known {
				safe, _ = detourBodyCollision(ctx, leg, key.end, contains, plan, check)
				certified[key] = safe
			}
			if len(safe) < 2 {
				return nil
			}
			legs[i] = safe
		}
		return joinGroundLegs(legs...)
	}
	lastLegs := make(map[Point][]Point)
	for _, turn := range firstTurns {
		if ctx.Err() != nil {
			return nil
		}
		first, _ := sampled(start, turn)
		if len(first) < 2 {
			continue
		}
		at := first[len(first)-1]
		last, hit := sampled(at, dest)
		if len(last) > 0 {
			if route := finish(first, last); route != nil {
				return route
			}
			continue
		}
		if hit == nil {
			continue
		}
		nextRef, _, err := p.groundRef(*hit)
		if err != nil || nextRef == blocked {
			continue
		}
		sort.SliceStable(secondTurns, func(i, j int) bool { return distance(secondTurns[i], *hit) < distance(secondTurns[j], *hit) })
		firstLength := groundRouteLength(first)
		for _, second := range secondTurns {
			if ctx.Err() != nil {
				return nil
			}
			if firstLength+horizontalDistance(at, second)+horizontalDistance(second, dest) > MaxRouteLength {
				continue
			}
			last, known := lastLegs[second]
			if !known {
				last, _ = sampled(second, dest)
				lastLegs[second] = last
			}
			if len(last) < 2 {
				continue
			}
			middle, _ := sampled(at, last[0])
			if route := finish(first, middle, last); route != nil {
				return route
			}
		}
	}
	return nil
}

// The first turn uses an opening of the obstructed endpoint polygon itself.
// If a different ledge is encountered, also consider openings of the existing
// route and its directly connected neighbors. Solid polygon edges cannot
// introduce turns. The ordinary planner checks connectivity between turns.
func (p *planner) corridorPortalTurns(ctx context.Context, strip []detour.DtPolyRef, blocked detour.DtPolyRef) ([]Point, []Point) {
	refs := append([]detour.DtPolyRef(nil), strip...)
	seen := make(map[detour.DtPolyRef]bool, len(strip))
	for _, r := range refs {
		seen[r] = true
	}
	var first, all []Point
	for i := 0; i < len(refs); i++ {
		if ctx.Err() != nil {
			return nil, nil
		}
		ref := refs[i]
		var edges [MaxPoints * 6]float32
		var neighbors [MaxPoints]detour.DtPolyRef
		var count int
		if p.query.GetPolyWallSegments(ref, p.filter, edges[:], neighbors[:], &count, len(neighbors)) != detour.DT_SUCCESS {
			continue
		}
		for j, near := range neighbors[:count] {
			if near == 0 {
				continue
			}
			if i < len(strip) && !seen[near] {
				seen[near] = true
				refs = append(refs, near)
			}
			edge := edges[6*j:]
			v := [3]float32{(edge[0] + edge[3]) / 2, (edge[1] + edge[4]) / 2, (edge[2] + edge[5]) / 2}
			if err := p.insetRayPoint(ref, &v); err != nil {
				continue
			}
			q := Point{v[2], v[0], v[1]}
			h, err := p.groundHeightAt(ref, q)
			if err != nil {
				continue
			}
			q.Z = h
			if ref == blocked {
				first = append(first, q)
			}
			all = append(all, q)
		}
	}
	return first, all
}

// On a measured stair the ankle chord can meet the riser. Check the same
// lateral foot/torso/head rays while lifting to the higher verified floor,
// crossing it, and lowering onto the other floor. A side wall still blocks.
func (p *planner) clearMeasuredGroundStep(ctx context.Context, a, b Point, clear bodyClear) error {
	err := p.clearGroundSweep(ctx, groundSweep{a, b, true}, clear)
	if !errors.Is(err, errBodyCollision) || a.Z == b.Z || math.Abs(float64(a.Z-b.Z)) > bodyGroundStep {
		return err
	}
	bearing := math.Atan2(float64(b.Y-a.Y), float64(b.X-a.X))
	topA, topB := a, b
	topA.Z = max(a.Z, b.Z)
	topB.Z = topA.Z
	for _, s := range [][2]Point{{a, topA}, {topA, topB}, {topB, b}} {
		if s[0] != s[1] {
			if err := clearBodyAtHeights(s[0], s[1], bearing, true, clear); err != nil {
				return err
			}
		}
	}
	return nil
}

// The common endpoint must be the exact physical sample verified by both
// sections. No interpolation or untested splice is permitted at a turn.
func joinGroundLegs(legs ...[]Point) []Point {
	var n int
	var length float64
	var previous Point
	for i, leg := range legs {
		if len(leg) < 2 || i > 0 && leg[0] != previous {
			return nil
		}
		n += len(leg)
		if i > 0 {
			n--
		}
		length += groundRouteLength(leg)
		if n > MaxPoints || length > MaxRouteLength {
			return nil
		}
		previous = leg[len(leg)-1]
	}
	out := make([]Point, 0, n)
	for i, leg := range legs {
		if i > 0 {
			leg = leg[1:]
		}
		out = append(out, leg...)
	}
	return out
}
