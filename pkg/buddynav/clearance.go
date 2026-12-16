package buddynav

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/o0olele/detour-go/detour"
)

// GroundClearance is an observed region to avoid when there is static line of
// sight. The caller supplies its radius. It carries no target or combat policy.
type GroundClearance struct {
	Center Point
	Radius float32
}

var ErrGroundClearance = errors.New("ground route enters a visible clearance region")

// ClearanceBlock says which of the caller's regions refused a route. It is
// ErrGroundClearance (errors.Is) and carries any planner cause. GoalInside:
// the destination itself lies in sight inside Regions. Otherwise Regions are
// the regions the physically planned route enters in sight, and no corridor
// around them was found. Regions index the caller's slice.
type ClearanceBlock struct {
	GoalInside bool
	Regions    []int
	cause      error
}

func (b *ClearanceBlock) Error() string {
	kind := "route through"
	if b.GoalInside {
		kind = "goal inside"
	}
	message := fmt.Sprintf("%s: %s %d visible clearance region(s)", ErrGroundClearance, kind, len(b.Regions))
	if b.cause != nil {
		message += ": " + b.cause.Error()
	}
	return message
}

func (b *ClearanceBlock) Is(target error) bool { return target == ErrGroundClearance }
func (b *ClearanceBlock) Unwrap() error        { return b.cause }

// The regions a route enters in sight, as the per-leg check measures them.
func (p *planner) enteredClearances(ctx context.Context, path []Point, regions []GroundClearance) ([]int, error) {
	var entered []int
	for i, region := range regions {
		clear, err := p.pathClearances(ctx, path, []GroundClearance{region})
		if err != nil {
			return nil, err
		}
		if !clear {
			entered = append(entered, i)
		}
	}
	return entered, nil
}

func pointOnLeg(a, b Point, t float64) Point {
	return Point{
		float32(float64(a.X) + t*(float64(b.X)-float64(a.X))),
		float32(float64(a.Y) + t*(float64(b.Y)-float64(a.Y))),
		float32(float64(a.Z) + t*(float64(b.Z)-float64(a.Z))),
	}
}

func closestParameter(a, b, c Point) float64 {
	dx, dy, dz := float64(b.X-a.X), float64(b.Y-a.Y), float64(b.Z-a.Z)
	length := dx*dx + dy*dy + dz*dz
	if length == 0 {
		return 0
	}
	return max(0, min(1, (float64(c.X-a.X)*dx+float64(c.Y-a.Y)*dy+float64(c.Z-a.Z)*dz)/length))
}

// Each physical leg is already sampled by the ordinary ground motor. Check
// the exact closest point as well as its ends. A body already exposed may
// walk outward, but cannot use one overlapping region to enter a second.
func clearanceLeg(a, b Point, region GroundClearance, sight func(Point, Point) (bool, error)) (bool, error) {
	t := closestParameter(a, b, region.Center)
	if distance(pointOnLeg(a, b, t), region.Center) >= float64(region.Radius) {
		return true, nil
	}
	minimum := float64(region.Radius)
	if start := distance(a, region.Center); start < minimum {
		visible, err := sight(a, region.Center)
		if err != nil {
			return false, err
		}
		if visible {
			minimum = start
		}
	}
	for _, at := range [...]float64{t, .5, 1} {
		sample := pointOnLeg(a, b, at)
		if distance(sample, region.Center) >= minimum {
			continue
		}
		visible, err := sight(sample, region.Center)
		if err != nil || visible {
			return false, err
		}
	}
	return true, nil
}

func (p *planner) clearSight(ctx context.Context, a, b Point) (bool, error) {
	// The normal target sight query uses the same 1.5-yard eye-height ray.
	a.Z += 1.5
	b.Z += 1.5
	return p.floors.lineOfSight(ctx, a, b)
}

func (p *planner) pathClearances(ctx context.Context, path []Point, regions []GroundClearance) (bool, error) {
	sight := func(a, b Point) (bool, error) { return p.clearSight(ctx, a, b) }
	for i := 1; i < len(path); i++ {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		for _, r := range regions {
			clear, err := clearanceLeg(path[i-1], path[i], r, sight)
			if err != nil || !clear {
				return false, err
			}
		}
	}
	return true, nil
}

type clearancePolys []detour.DtPolyRef

func (refs *clearancePolys) Process(_ *detour.DtMeshTile, _ []*detour.DtPoly, found []detour.DtPolyRef, n int) {
	*refs = append(*refs, found[:n]...)
}

// Restrict just this search on the locked local mesh. Never delete supporting
// endpoints. Keep other floors and polygons behind obstacles when static sight
// to the creature at the nearest detailed surface is blocked.
func (p *planner) restrictClearances(ctx context.Context, w mapWindow, start, end Point, regions []GroundClearance, restore map[detour.DtPolyRef]uint16) error {
	_, startRef, err := p.groundAccessPoint(start)
	if err != nil {
		return err
	}
	_, endRef, err := p.groundAccessPoint(end)
	if err != nil {
		return err
	}
	for _, region := range regions {
		center := recast(region.Center)
		// Bound the broad-phase query to the actually loaded client tiles,
		// even for very large caller-supplied radii. Use the original sphere
		// for every subsequent distance and visibility measurement.
		low := recast(Point{float32(30-w.x) * mapGridSize, float32(30-w.y) * mapGridSize, -worldVerticalLimit})
		high := recast(Point{float32(33-w.x) * mapGridSize, float32(33-w.y) * mapGridSize, worldVerticalLimit})
		var at, extent [3]float32
		disjoint := false
		for i := range at {
			lo, hi := max(low[i], center[i]-region.Radius), min(high[i], center[i]+region.Radius)
			if hi < lo {
				disjoint = true
				break
			}
			at[i], extent[i] = (hi+lo)/2, (hi-lo)/2
		}
		if disjoint {
			continue
		}
		var refs clearancePolys
		if p.query.QueryPolygons2(at[:], extent[:], p.filter, &refs) != detour.DT_SUCCESS {
			return errors.New("could not query the ground clearance polygons")
		}
		radius := float64(region.Radius)
		if startDist := distance(start, region.Center); startDist < radius {
			visible, err := p.clearSight(ctx, start, region.Center)
			if err != nil {
				return err
			}
			if visible {
				radius = startDist
			}
		}
		for _, ref := range refs {
			if err := ctx.Err(); err != nil {
				return err
			}
			if ref == startRef || ref == endRef {
				continue
			}
			var near [3]float32
			if p.query.ClosestPointOnPoly(ref, center[:], near[:], nil) != detour.DT_SUCCESS {
				return errors.New("could not measure the ground clearance surface")
			}
			at := Point{near[2], near[0], near[1]}
			if distance(at, region.Center) >= radius {
				continue
			}
			visible, err := p.clearSight(ctx, at, region.Center)
			if err != nil {
				return err
			}
			if !visible {
				continue
			}
			var flags uint16
			if p.mesh.GetPolyFlags(ref, &flags) != detour.DT_SUCCESS || p.mesh.SetPolyFlags(ref, 0) != detour.DT_SUCCESS {
				return errors.New("could not apply a ground clearance to the corridor search")
			}
			restore[ref] = flags
		}
	}
	return nil
}

// RouteWithClearances verifies an already physically planned route. When
// replan is allowed, it can return a different complete Detour corridor to the
// same endpoint. A final writer passes false to check its actual segment only.
func RouteWithClearances(ctx context.Context, dir string, mapID uint32, path []Point, regions []GroundClearance, replan bool) ([]Point, error) {
	if len(regions) == 0 {
		return path, ctx.Err()
	}
	if len(path) < 2 {
		return nil, errors.New("ground clearance requires a physical leg")
	}
	close := false
	for _, r := range regions {
		if !worldPoint(r.Center) || !finite(r.Radius) || r.Radius <= 0 {
			return nil, errors.New("invalid ground clearance")
		}
		for i := 1; i < len(path) && !close; i++ {
			a, b := path[i-1], path[i]
			close = distance(pointOnLeg(a, b, closestParameter(a, b, r.Center)), r.Center) < float64(r.Radius)
		}
	}
	if !close {
		return path, ctx.Err()
	}
	start, end := path[0], path[len(path)-1]
	return withGroundPlanner(ctx, dir, mapID, start, end, func(ctx context.Context, p *planner, w mapWindow) ([]Point, error) {
		clear, err := p.pathClearances(ctx, path, regions)
		if err != nil {
			return nil, err
		}
		if clear {
			return path, nil
		}
		through := func(cause error) error {
			entered, err := p.enteredClearances(ctx, path, regions)
			if err != nil {
				return errors.Join(ErrGroundClearance, cause, err)
			}
			return &ClearanceBlock{Regions: entered, cause: cause}
		}
		if !replan {
			return nil, through(nil)
		}
		var inside []int
		for i, region := range regions {
			if distance(end, region.Center) < min(float64(region.Radius), distance(start, region.Center)) {
				visible, err := p.clearSight(ctx, end, region.Center)
				if err != nil {
					return nil, errors.Join(ErrGroundClearance, err)
				}
				if visible {
					inside = append(inside, i)
				}
			}
		}
		if len(inside) != 0 {
			return nil, &ClearanceBlock{GoalInside: true, Regions: inside}
		}
		// A wide polygon can contain both the hazard and a legal line around
		// it. First try physically planned turns inside that connected space.
		for _, region := range regions {
			visible, err := p.pathClearances(ctx, path, []GroundClearance{region})
			if err != nil {
				return nil, err
			}
			if visible {
				continue
			}
			if alternate := p.turnAroundClearance(ctx, w, start, end, region, regions); alternate != nil {
				return alternate, nil
			}
		}
		restore := make(map[detour.DtPolyRef]uint16)
		defer func() {
			for ref, flags := range restore {
				p.mesh.SetPolyFlags(ref, flags)
			}
		}()
		if err := p.restrictClearances(ctx, w, start, end, regions, restore); err != nil {
			return nil, through(err)
		}
		route, err := p.groundAccessRoute(ctx, w, "ground clearance", start, end)
		if err != nil {
			return nil, through(err)
		}
		if clear, err = p.pathClearances(ctx, route, regions); err != nil || !clear {
			return nil, through(err)
		}
		return route, nil
	})
}

// The intersection of two tangent lines lies outside the circle. Subdivide
// arcs at right angles so even opposite endpoints have finite turns. These
// are candidate steering points only: Detour, detailed ground and the complete
// three-dimensional visibility checks validate every leg and its joins.
func (p *planner) turnAroundClearance(ctx context.Context, w mapWindow, start, end Point, r GroundClearance, regions []GroundClearance) []Point {
	center := r.Center
	d1, d2 := horizontalDistance(start, center), horizontalDistance(end, center)
	// A complete Detour leg can normalize a candidate by EndpointTolerance.
	// Leave that available room around the candidate only; the checked
	// source radius and every original endpoint stay unchanged.
	scale := max(float32(1), float32(math.Abs(float64(center.X))), float32(math.Abs(float64(center.Y))))
	rounding := float64(math.Nextafter32(scale, float32(math.Inf(1))) - scale)
	radius := min(float64(r.Radius)+EndpointTolerance, min(d1, d2)-2*rounding)
	if radius <= float64(r.Radius) {
		return nil
	}
	a := math.Atan2(float64(start.Y-center.Y), float64(start.X-center.X))
	b := math.Atan2(float64(end.Y-center.Y), float64(end.X-center.X))
	short := math.Remainder(b-a, 2*math.Pi)
	for _, sign := range []float64{math.Copysign(1, short), -math.Copysign(1, short)} {
		begin := a + sign*math.Acos(radius/d1)
		finish := b - sign*math.Acos(radius/d2)
		sweep := math.Mod(sign*(finish-begin)+4*math.Pi, 2*math.Pi)
		n := max(1, int(math.Ceil(sweep/(math.Pi/2))))
		step := sweep / float64(n)
		outer := radius / math.Cos(step/2)
		at := start
		var route []Point
		for i := 0; i <= n; i++ {
			goal := end
			if i < n {
				angle := begin + sign*step*(float64(i)+.5)
				goal.X, goal.Y = center.X+float32(outer*math.Cos(angle)), center.Y+float32(outer*math.Sin(angle))
				// A detour changes XY only. Use the original end-to-end height
				// as a hint; the layer and actual floor must still match.
				fraction := horizontalDistance(start, goal) / (horizontalDistance(start, goal) + horizontalDistance(goal, end))
				goal.Z = pointOnLeg(start, end, fraction).Z
			}
			if ctx.Err() != nil || !w.contains(goal) || groundRouteLength(route)+distance(at, goal)+distance(goal, end) > MaxRouteLength {
				break
			}
			leg, err := p.groundAccessRoute(ctx, w, "ground clearance turn", at, goal)
			if err != nil || len(leg) < 2 {
				break
			}
			clear, err := p.pathClearances(ctx, leg, regions)
			if err != nil || !clear {
				break
			}
			if route == nil {
				route = leg
			} else {
				route = joinGroundLegs(route, leg)
			}
			if route == nil {
				break
			}
			at = route[len(route)-1]
			if i == n {
				return route
			}
		}
	}
	return nil
}
