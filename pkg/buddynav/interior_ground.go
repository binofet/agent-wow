package buddynav

import (
	"context"
	"errors"
	"fmt"
	"math"
)

func (p *planner) groundRoute(ctx context.Context, contains func(Point) bool, name string, start, dest Point) ([]Point, error) {
	if p.effort == nil {
		p.adjusted = false
	}
	path, err := p.verifiedGroundRoute(ctx, contains, name, start, dest)
	if err == nil || ctx.Value(strictRouteKey{}) != nil || p.effort != nil {
		return path, err
	}
	if errors.Is(err, context.Canceled) {
		return nil, err
	}
	// Verification refused a route. Adjust it instead; see route_effort.go.
	report := routeReport(ctx)
	budget, cancel := context.WithTimeout(context.WithoutCancel(ctx), fallbackBudget)
	defer cancel()
	attempt := func(effort *routeEffort, plan func() ([]Point, error)) ([]Point, error) {
		p.effort = effort
		defer func() { p.effort = nil }()
		return plan()
	}
	accept := func(effort *routeEffort, alternate []Point) []Point {
		p.adjusted = true
		if report != nil {
			report.Refused = err.Error()
			if len(report.Refused) > 240 {
				report.Refused = report.Refused[:240]
			}
			for _, n := range effort.notes {
				report.add(n)
			}
		}
		return alternate
	}
	var lip *physicalDiscontinuity
	if errors.As(err, &lip) && lip.floorTo.Z-lip.floorFrom.Z <= HopClearRise {
		effort := &routeEffort{maxRise: HopClearRise}
		alternate, hopErr := attempt(effort, func() ([]Point, error) { return p.ordinaryGroundRoute(budget, contains, name, start, dest) })
		if hopErr == nil && len(effort.notes) != 0 {
			return accept(effort, alternate), nil
		}
	}
	effort := &routeEffort{maxRise: HopClearRise, mesh: true}
	alternate, meshErr := attempt(effort, func() ([]Point, error) { return planWithin(budget, p, contains, name, start, dest) })
	if meshErr == nil {
		return accept(effort, alternate), nil
	}
	var fall *dangerousFall
	if errors.As(meshErr, &fall) {
		return nil, fmt.Errorf("%w (%w)", err, meshErr)
	}
	return nil, err
}

func (p *planner) verifiedGroundRoute(ctx context.Context, contains func(Point) bool, name string, start, dest Point) ([]Point, error) {
	ordinary := func(a, b Point) ([]Point, error) { return p.ordinaryGroundRoute(ctx, contains, name, a, b) }
	path, err := ordinary(start, dest)
	var lip *physicalDiscontinuity
	if !errors.As(err, &lip) || ctx.Err() != nil {
		return path, err
	}
	crossing := RouteFallback{Kind: FallbackNearbyCrossing, At: lip.floorFrom, Detail: lip.Error()}
	alternate := p.turnAroundEndpointLedge(ctx, start, dest, lip, contains, ordinary)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if alternate != nil {
		routeReport(ctx).add(crossing)
		return alternate, nil
	}
	alternate = crossLedgeWhereWalkable(ctx, start, dest, lip, func(q Point) (float32, bool) { return p.floorNear(ctx, q) }, ordinary)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if alternate != nil {
		routeReport(ctx).add(crossing)
		return alternate, nil
	}
	return nil, err
}

// At a MAP hole the actual floor belongs to collision geometry. The mesh
// can run directly over static furniture on that same layer. Check the full
// body along the path and try a short walk beside a measured obstruction.
func (p *planner) ordinaryGroundRoute(ctx context.Context, contains func(Point) bool, name string, start, dest Point) ([]Point, error) {
	plan := func(a, b Point) ([]Point, error) {
		return rerouteBounded(ctx, p, func() ([]Point, error) { return planWithin(ctx, p, contains, name, a, b) })
	}
	path, err := plan(start, dest)
	if err != nil {
		return nil, err
	}
	// Every sampled segment is at most two yards. Its four XY corners cover
	// all of the eight-yard hole cells a diagonal can cross.
	holes := make([]bool, len(path))
	visitsHole := false
	for i := 1; i < len(path); i++ {
		a, b := path[i-1], path[i]
		for _, q := range [...]Point{a, b, {a.X, b.Y, a.Z}, {b.X, a.Y, b.Z}} {
			tile := p.terrainTile(q)
			if tile.err != nil {
				return nil, tile.err
			}
			if tile.holeAt(q) {
				holes[i], visitsHole = true, true
				break
			}
		}
	}
	if !visitsHole {
		return path, nil
	}
	clear := func(a, b Point) (bool, error) { return p.floors.lineOfSight(ctx, a, b) }
	for i := 1; i < len(path); i++ {
		a, b := path[i-1], path[i]
		// A normal verified staircase can meet an ankle-height chord on a
		// riser. Retain that step proof on unchanged ground. On the newly
		// exposed layer, check the feet as well: either along the straight
		// chord or, at a measured step, by lifting over its riser.
		var err error
		if holes[i] {
			err = p.clearInteriorGroundStep(ctx, a, b, clear)
		} else {
			err = p.clearGroundSweep(ctx, groundSweep{a, b, false}, clear)
		}
		if errors.Is(err, errBodyCollision) {
			return p.clearInteriorGround(ctx, path, dest, contains, plan, clear)
		}
		if err != nil {
			return nil, err
		}
	}
	return path, nil
}

type groundSweep struct {
	from, to Point
	feet     bool
}

// Repeated ordinary requests share static geometry under this planner's gate.
// The endpoint pair and the tested body heights identify an exact result.
func (p *planner) clearGroundSweep(ctx context.Context, s groundSweep, clearRay bodyClear) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if visible, ok := p.groundSweeps[s]; ok {
		if visible {
			return nil
		}
		return errBodyCollision
	}
	bearing := math.Atan2(float64(s.to.Y-s.from.Y), float64(s.to.X-s.from.X))
	err := clearBodyAtHeights(s.from, s.to, bearing, s.feet, clearRay)
	if err != nil && !errors.Is(err, errBodyCollision) {
		return err
	}
	if p.groundSweeps == nil {
		p.groundSweeps = make(map[groundSweep]bool)
	}
	if len(p.groundSweeps) >= 2*MaxPoints {
		clear(p.groundSweeps)
	}
	p.groundSweeps[s] = err == nil
	return err
}

// The exposed layer's own floor can meet the ankle chord: a threshold riser
// between two samples, or a low dais rising under one side of the body. Only
// a measured step or measured relief within the body step height lets the
// feet lift over it. Everything else at ankle height remains an obstruction.
func (p *planner) clearInteriorGroundStep(ctx context.Context, a, b Point, clear bodyClear) error {
	err := p.clearMeasuredGroundStep(ctx, a, b, clear)
	if !errors.Is(err, errBodyCollision) || p.floors == nil {
		return err
	}
	return clearMeasuredGroundRelief(ctx, a, b, func(q Point) (float32, bool, error) {
		return p.floors.heightContext(ctx, q, q.Z, bodyGroundStep, 2*bodyGroundStep)
	}, clear)
}

// Measure the physical floor under the three foot lines once per foot radius.
// Each line must stay supported within one body step of the sampled route and
// of the lower endpoint. Torso and head then lift to the highest measured
// floor, cross and lower around the route samples, while each foot ray does
// the same from and onto its own measured floor. A wall, post or ceiling still
// meets one of those rays.
func clearMeasuredGroundRelief(ctx context.Context, a, b Point, floor func(Point) (float32, bool, error), clear bodyClear) error {
	horizontal := horizontalDistance(a, b)
	if horizontal < .01 || horizontal > 2 || math.Abs(float64(a.Z-b.Z)) > bodyGroundStep {
		return errBodyCollision
	}
	bearing := math.Atan2(float64(b.Y-a.Y), float64(b.X-a.X))
	n := int(math.Ceil(horizontal / .25))
	low, top := min(a.Z, b.Z), max(a.Z, b.Z)
	var feet [3][2]Point
	for i, side := range [...]float64{-.25, 0, .25} {
		dx, dy := float32(-math.Sin(bearing)*side), float32(math.Cos(bearing)*side)
		var previous float32
		for j := 0; j <= n; j++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			f := float32(j) / float32(n)
			q := Point{a.X + (b.X-a.X)*f + dx, a.Y + (b.Y-a.Y)*f + dy, a.Z + (b.Z-a.Z)*f}
			h, known, err := floor(q)
			if err != nil {
				return err
			}
			if !known || !finite(h) || math.Abs(float64(h-q.Z)) > bodyGroundStep || j > 0 && math.Abs(float64(h-previous)) > bodyGroundStep {
				return errBodyCollision
			}
			previous, top = h, max(top, h)
			q.Z = h
			if j == 0 {
				feet[i][0] = q
			}
			feet[i][1] = q
		}
	}
	if top-low > bodyGroundStep {
		return errBodyCollision
	}
	topA, topB := a, b
	topA.Z, topB.Z = top, top
	for _, s := range [][2]Point{{a, topA}, {topA, topB}, {topB, b}} {
		if s[0] != s[1] {
			if err := clearBodyAtHeights(s[0], s[1], bearing, false, clear); err != nil {
				return err
			}
		}
	}
	for _, foot := range feet {
		from, to := foot[0], foot[1]
		from.Z += .1
		to.Z += .1
		liftedFrom, liftedTo := from, to
		liftedFrom.Z, liftedTo.Z = top+.1, top+.1
		for _, s := range [][2]Point{{from, liftedFrom}, {liftedFrom, liftedTo}, {liftedTo, to}} {
			if s[0] == s[1] {
				continue
			}
			visible, err := clear(s[0], s[1])
			if err != nil {
				return err
			}
			if !visible {
				return errBodyCollision
			}
		}
	}
	return nil
}

func (p *planner) clearInteriorGround(ctx context.Context, path []Point, dest Point, contains func(Point) bool,
	plan func(Point, Point) ([]Point, error), clear bodyClear) ([]Point, error) {
	return detourBodyCollision(ctx, path, dest, contains, plan, func(a, b Point) error {
		return p.clearInteriorGroundStep(ctx, a, b, clear)
	})
}

func detourBodyCollision(ctx context.Context, path []Point, dest Point, contains func(Point) bool,
	plan func(Point, Point) ([]Point, error), check func(Point, Point) error) ([]Point, error) {
	firstBlocked := func(route []Point) (int, error) {
		for i := 1; i < len(route); i++ {
			err := check(route[i-1], route[i])
			if errors.Is(err, errBodyCollision) {
				return i, nil
			}
			if err != nil {
				return 0, err
			}
		}
		return 0, nil
	}
	hit, err := firstBlocked(path)
	if err != nil {
		return nil, err
	}
	var walked []Point
	var walkedLength float64
	for turns := 0; hit != 0 && turns < 4; turns++ {
		a, b := path[hit-1], path[hit]
		remaining := groundRouteLength(path[hit-1:])
		bearing := math.Atan2(float64(b.Y-a.Y), float64(b.X-a.X))
		found := false
		for _, radius := range [...]float64{3, 1} {
			for _, turn := range [...]float64{math.Pi / 2, -math.Pi / 2, math.Pi / 4, -math.Pi / 4, 3 * math.Pi / 8, -3 * math.Pi / 8} {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				q := Point{a.X + float32(radius*math.Cos(bearing+turn)), a.Y + float32(radius*math.Sin(bearing+turn)), a.Z}
				if !contains(q) {
					continue
				}
				leg, e := plan(path[0], q)
				if e != nil || len(leg) < 2 || leg[0] != path[0] {
					continue
				}
				n, e := firstBlocked(leg)
				if e != nil {
					return nil, e
				}
				if n != 0 {
					continue
				}
				end := leg[len(leg)-1]
				onward, e := plan(end, dest)
				if e != nil || len(onward) < 2 || end != onward[0] {
					continue
				}
				legLength := groundRouteLength(leg)
				if len(walked)+len(leg)-1+len(onward) > MaxPoints ||
					walkedLength+legLength+groundRouteLength(onward) > MaxRouteLength {
					continue
				}
				n, e = firstBlocked(onward)
				if e != nil {
					return nil, e
				}
				if n != 0 && groundRouteLength(onward[n-1:])+1 >= remaining {
					continue
				}
				walked = append(walked, leg[:len(leg)-1]...)
				walkedLength += legLength
				path, hit, found = onward, n, true
				break
			}
			if found {
				break
			}
		}
		if !found {
			break
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if hit != 0 {
		return nil, errBodyCollision
	}
	return append(walked, path...), nil
}

func groundRouteLength(path []Point) float64 {
	var length float64
	for i := 1; i < len(path); i++ {
		length += distance(path[i-1], path[i])
	}
	return length
}
