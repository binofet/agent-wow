package buddynav

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/o0olele/detour-go/detour"

	"github.com/azerothcore/AzerothGhost/pathfinding"
)

const (
	LegMaxTargetDistance      = 1200.0
	LegMaxLength              = 180.0
	RecoveryMaxTargetDistance = LegMaxTargetDistance
	RecoveryMaxLegLength      = LegMaxLength
	recoveryCorridorLength    = 2400.0
	reclaimDetourRadius       = 30.0
	reclaimDetourMaxDistance  = 32.0
)

// PartialGuidance accompanies a physically verified short leg when the loaded
// graph has no complete corridor to the requested goal. Callers must opt in to
// that distinction; this never means that the full goal was reached.
type PartialGuidance struct{}

func (*PartialGuidance) Error() string {
	return "full goal corridor incomplete; verified physical short leg only"
}

// PlanLegProgressContext can return points together with *PartialGuidance. Only
// those separately sampled points are usable; the full requested goal remains
// unverified. PlanLegContext and recovery callers retain complete-corridor rules.
func PlanLegProgressContext(ctx context.Context, dataDir string, mapID uint32, start, destination Point) ([]Point, error) {
	return planLegRangeModeContext(ctx, dataDir, mapID, start, destination, false, reclaimDetourMaxDistance, true)
}

// PlanRecoveryLegContext returns one physically verified short leg toward an
// observed corpse on the actual current map. A complete Detour corridor to the
// actual corpse supplies guidance only; no unsampled corridor is returned for
// movement. Every returned leg uses the unchanged normal floor/ray/water/step
// sampler, at most 256 points and 180yd. If a ledge blocks the guide, a complete
// physical path to a point inside reclaim range can end the approach.
// All attempts share one second and the same nine-tile/24MiB cache.
func PlanRecoveryLegContext(ctx context.Context, dataDir string, mapID uint32, start, corpse Point) ([]Point, error) {
	return planLegContext(ctx, dataDir, mapID, start, corpse, true)
}

// PlanLegContext returns one short, physically verified leg toward a finite
// same-map destination. The complete long corridor supplies guidance only;
// every returned segment still passes the normal floor, obstacle, water and
// step checks. It grants no movement or interaction authority.
func PlanLegContext(ctx context.Context, dataDir string, mapID uint32, start, destination Point) ([]Point, error) {
	return planLegContext(ctx, dataDir, mapID, start, destination, false)
}

// PlanRecoveryLegRangeContext applies the caller's requested arrival radius to
// the same measured floor/collision search; it never chooses a gameplay range.
func PlanRecoveryLegRangeContext(ctx context.Context, dataDir string, mapID uint32, start, destination Point, arrival float64) ([]Point, error) {
	if math.IsNaN(arrival) || math.IsInf(arrival, 0) || arrival <= 0 || arrival > RecoveryMaxTargetDistance {
		return nil, errors.New("finite physical arrival radius required")
	}
	return planLegRangeContext(ctx, dataDir, mapID, start, destination, true, arrival)
}

// PlanRecoveryLegProgressContext is the long-route fallback for a ghost whose
// complete corridor to the corpse or entrance cannot be found within the
// bounded search. It returns one physically verified short leg toward the
// closest reachable corridor polygon together with *PartialGuidance. Callers
// must require measurable progress toward the destination before moving.
func PlanRecoveryLegProgressContext(ctx context.Context, dataDir string, mapID uint32, start, destination Point, arrival float64) ([]Point, error) {
	if math.IsNaN(arrival) || math.IsInf(arrival, 0) || arrival <= 0 || arrival > RecoveryMaxTargetDistance {
		return nil, errors.New("finite physical arrival radius required")
	}
	return planLegRangeModeContext(ctx, dataDir, mapID, start, destination, true, arrival, true)
}

func planLegContext(ctx context.Context, dataDir string, mapID uint32, start, destination Point, reclaimDetour bool) ([]Point, error) {
	return planLegRangeContext(ctx, dataDir, mapID, start, destination, reclaimDetour, reclaimDetourMaxDistance)
}
func planLegRangeContext(ctx context.Context, dataDir string, mapID uint32, start, destination Point, reclaimDetour bool, arrival float64) ([]Point, error) {
	return planLegRangeModeContext(ctx, dataDir, mapID, start, destination, reclaimDetour, arrival, false)
}
func planLegRangeModeContext(ctx context.Context, dataDir string, mapID uint32, start, destination Point, reclaimDetour bool, arrival float64, allowPartial bool) (points []Point, err error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	defer func() {
		if recover() != nil {
			points, err = nil, errors.New("invalid recovery navigation data or query")
		}
	}()
	w, err := newRecoveryWindow(mapID, start, destination)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir, err := mapDataDirectory(dataDir)
	if err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-currentMapPlanners.gate:
	}
	defer func() { currentMapPlanners.gate <- struct{}{} }()
	p, err := cachedMapPlanner(ctx, dir, w)
	if err != nil {
		return nil, err
	}
	// A long complete corridor needs a larger bounded topology search than a
	// normal short route. Keep its query separate: every physical leg still uses
	// the cached normal 4096-node query, and the gate makes both exclusive.
	normal := p.query
	capacity, err := corridorNodeCapacity(ctx, p.mesh, p.filter)
	if err != nil {
		return nil, err
	}
	guide := detour.DtAllocNavMeshQuery()
	if st := guide.Init(p.mesh, capacity); detour.DtStatusFailed(st) {
		return nil, errors.New("initialize bounded recovery corridor query")
	}
	p.query = guide
	defer func() { p.query = normal }()
	// A leg that depends on a reported fallback is checked against the
	// fallback's own bounds instead of the one-step rule.
	adjusted := false
	ctx = context.WithValue(ctx, adjustedLegKey{}, &adjusted)
	legFrom := func(from Point) func(Point) ([]Point, error) {
		return func(goal Point) ([]Point, error) {
			p.query = normal
			defer func() { p.query = guide }()
			path, err := p.groundRoute(ctx, w.contains, fmt.Sprintf("map %d recovery tile window", mapID), from, goal)
			adjusted = adjusted || err == nil && p.adjusted
			return path, err
		}
	}
	physical := legFrom(start)
	points, err = recoveryLegMode(ctx, p, w, start, destination, physical, allowPartial)
	if startOffGround(err) && ctx.Value(strictRouteKey{}) == nil {
		refused := err.Error()
		if legs, aerr, ok := startAccessLeg(ctx, p, w, start, destination, allowPartial, legFrom); ok {
			points, err = legs, aerr
			if r := routeReport(ctx); r != nil && r.Refused == "" {
				r.Refused = refused
			}
		}
	}
	var ledge *physicalDiscontinuity
	if reclaimDetour && errors.As(err, &ledge) {
		if path := planRangeDetour(ctx, w, start, destination, arrival, physical); path != nil {
			return path, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return points, err
}

// The candidate height is a search seed. The normal planner must bind the
// endpoint to a real surface and prove the entire path before it can be used.
func planReclaimDetour(ctx context.Context, w mapWindow, start, corpse Point, physical func(Point) ([]Point, error)) []Point {
	return planRangeDetour(ctx, w, start, corpse, reclaimDetourMaxDistance, physical)
}
func planRangeDetour(ctx context.Context, w mapWindow, start, corpse Point, arrival float64, physical func(Point) ([]Point, error)) []Point {
	radius := arrival - EndpointTolerance
	if radius <= 0 {
		radius = arrival / 2
	}
	heading := math.Atan2(float64(start.Y-corpse.Y), float64(start.X-corpse.X))
	for _, turn := range [...]float64{0, -math.Pi / 3, math.Pi / 3} {
		if ctx.Err() != nil {
			return nil
		}
		angle := heading + turn
		goal := Point{
			X: corpse.X + float32(radius*math.Cos(angle)),
			Y: corpse.Y + float32(radius*math.Sin(angle)),
			Z: corpse.Z,
		}
		if !w.contains(goal) {
			continue
		}
		path, err := physical(goal)
		if ctx.Err() != nil {
			return nil
		}
		if err == nil && validRecoveryLeg(path, w, start, goal, corpse, legAdjusted(ctx)) &&
			distance(path[len(path)-1], corpse) <= arrival {
			return path
		}
	}
	return nil
}

func newRecoveryWindow(mapID uint32, start, corpse Point) (mapWindow, error) {
	if !clientMap(mapID) || !worldPoint(start) || !worldPoint(corpse) {
		return mapWindow{}, errors.New("recovery navigation requires a valid client map and finite world points")
	}
	if distance(start, corpse) > RecoveryMaxTargetDistance {
		return mapWindow{}, errors.New("observed corpse exceeds 1200yd recovery target budget")
	}
	x, y := mapGrid(Point{(start.X + corpse.X) / 2, (start.Y + corpse.Y) / 2, (start.Z + corpse.Z) / 2})
	w := mapWindow{mapID: mapID, x: x, y: y}
	if !w.contains(start) || !w.contains(corpse) {
		return mapWindow{}, errors.New("recovery endpoints exceed bounded nine-tile window")
	}
	return w, nil
}

// Physical is deliberately a separate step: the long corridor never becomes
// movement authority. Capture all guidance points before short-leg replanning
// replaces the planner's route-surface bindings.
func recoveryLeg(ctx context.Context, p *planner, w mapWindow, start, corpse Point, physical func(Point) ([]Point, error)) ([]Point, error) {
	return recoveryLegMode(ctx, p, w, start, corpse, physical, false)
}
func recoveryLegMode(ctx context.Context, p *planner, w mapWindow, start, corpse Point, physical func(Point) ([]Point, error), allowPartial bool) ([]Point, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var r *pathfinding.PathResult
	var err error
	if allowPartial {
		r, err = p.findGuidancePath(start, corpse)
	} else {
		r, err = p.findPath(start, corpse)
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, fmt.Errorf("complete recovery corridor: %w", err)
	}
	partial := r != nil && r.Type == pathfinding.PathfindIncomplete
	if r == nil || r.Type != pathfinding.PathfindNormal && !(allowPartial && partial) || len(r.Points) < 2 || len(r.Points) > MaxPoints {
		return nil, errors.New("recovery requires a complete normal bounded mesh corridor")
	}
	raw := make([]Point, len(r.Points))
	var length float64
	for i, v := range r.Points {
		raw[i] = Point{v.X, v.Y, v.Z}
		if !w.contains(raw[i]) {
			return nil, errors.New("recovery corridor leaves local tile window")
		}
		if i > 0 {
			length += distance(raw[i-1], raw[i])
		}
	}
	if distance(raw[0], start) > EndpointTolerance || !partial && distance(raw[len(raw)-1], corpse) > EndpointTolerance || length > recoveryCorridorLength {
		return nil, errors.New("recovery corridor endpoint or 2400yd length bound failed")
	}
	var candidates []Point
	// A valid long corridor can leave a building through a short physical
	// prefix even when its longer local shortcuts fail collision/floor proof.
	// Keep that progress available without returning any unverified segment.
	for _, budget := range []float64{150, 100, 50, 25} {
		var goal Point
		if length <= budget {
			goal = corpse
			if partial {
				goal = raw[len(raw)-1]
			}
		} else {
			goal, err = recoveryCorridorPoint(p, raw, budget)
			if err != nil {
				return nil, err
			}
		}
		duplicate := false
		for _, old := range candidates {
			if distance(old, goal) < .01 {
				duplicate = true
				break
			}
		}
		if !duplicate {
			candidates = append(candidates, goal)
		}
	}
	var last error
	for _, goal := range candidates {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		path, err := physical(goal)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err == nil && validRecoveryLeg(path, w, start, goal, corpse, legAdjusted(ctx)) {
			if partial {
				return path, &PartialGuidance{}
			}
			return path, nil
		}
		if err == nil {
			err = errors.New("physical recovery leg exceeded 180yd or endpoint bounds")
		}
		last = err
	}
	return nil, fmt.Errorf("no verified recovery leg: %w", last)
}

func recoveryCorridorPoint(p *planner, raw []Point, budget float64) (Point, error) {
	for i := 1; i < len(raw); i++ {
		a, b := raw[i-1], raw[i]
		d := distance(a, b)
		if d <= .001 {
			continue
		}
		if budget > d {
			budget -= d
			continue
		}
		f := float32(budget / d)
		q := Point{a.X + (b.X-a.X)*f, a.Y + (b.Y-a.Y)*f, a.Z + (b.Z-a.Z)*f}
		height, _, bound, err := p.groundOnRoute(q, a, b)
		if err != nil || !bound || !finite(height) {
			return Point{}, errors.New("recovery waypoint lacks exact corridor polygon height")
		}
		q.Z = height
		return q, nil
	}
	return Point{}, errors.New("recovery corridor has no progressing waypoint")
}

type adjustedLegKey struct{}

func legAdjusted(ctx context.Context) bool {
	adjusted, _ := ctx.Value(adjustedLegKey{}).(*bool)
	return adjusted != nil && *adjusted
}

func validRecoveryLeg(path []Point, w mapWindow, start, goal, corpse Point, adjusted ...bool) bool {
	relaxed := len(adjusted) != 0 && adjusted[0]
	if len(path) < 2 || len(path) > MaxPoints || distance(path[0], start) > EndpointTolerance || distance(path[len(path)-1], goal) > EndpointTolerance {
		return false
	}
	if distance(path[len(path)-1], start) <= 1 && distance(corpse, start) > 3 {
		return false
	}
	var length float64
	for i, q := range path {
		if !w.contains(q) {
			return false
		}
		if i > 0 {
			step := distance(path[i-1], q)
			// A step up of more than a yard is a ledge; a walk-off drop the
			// sampler already accepted is not.
			if relaxed {
				if path[i-1].Z-q.Z > MaxUnverifiedDrop {
					return false
				}
			} else if step > 2 || q.Z-path[i-1].Z > 1 || path[i-1].Z-q.Z > MaxWalkOffDrop {
				return false
			}
			length += step
		}
	}
	return length <= RecoveryMaxLegLength
}

// StartAccessMaxDistance bounds how far a body standing off the ground polygon
// may be from the polygon edge for a route to start with a connector onto it.
const StartAccessMaxDistance = 1.0

// startOffGround reports a corridor refused only because the body's own start
// sample lies outside (or without) a ground polygon, not its destination.
func startOffGround(err error) bool {
	var dest destinationGroundError
	return err != nil && !errors.As(err, &dest) && (errors.Is(err, errOutsideGroundPolygon) || errors.Is(err, errNoGroundPolygon))
}

// Live DMW 17 Dec 01:52-02:03: the tank stood at (90.4,432.4), 0.46 yd outside
// the ground polygon edge; every route read was refused at its start, so the
// party stalled at that anchor. A body can stand where the eroded mesh does
// not reach. Project the start onto the nearest dry polygon within
// StartAccessMaxDistance, prove the connector with the ordinary static body
// walk (floor, collision, step), plan the unchanged leg from its end, and
// report the fallback. Nothing is snapped silently or without a walked check.
func startAccessLeg(ctx context.Context, p *planner, w mapWindow, start, destination Point, allowPartial bool, legFrom func(Point) func(Point) ([]Point, error)) ([]Point, error, bool) {
	anchor, _, aerr := p.groundAccessPoint(start)
	if aerr != nil || horizontalDistance(start, anchor) > StartAccessMaxDistance || !w.contains(anchor) {
		return nil, nil, false
	}
	walk, werr := p.staticWalk(ctx, start, anchor)
	if werr != nil || len(walk) < 2 {
		return nil, nil, false
	}
	from := walk[len(walk)-1]
	legs, err := recoveryLegMode(ctx, p, w, from, destination, legFrom(from), allowPartial)
	var partial *PartialGuidance
	if len(legs) == 0 || err != nil && !errors.As(err, &partial) || distance(legs[0], from) > .025 {
		return nil, nil, false
	}
	routeReport(ctx).add(RouteFallback{Kind: FallbackStartAccess, At: from,
		Detail: fmt.Sprintf("body %.2f yd off the ground polygon; walked connector onto it", horizontalDistance(start, from))})
	return append(walk[:len(walk)-1:len(walk)-1], legs...), err, true
}
