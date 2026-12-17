package buddynav

import (
	"context"
	"errors"
	"math"
	"math/rand"

	"github.com/o0olele/detour-go/detour"
)

// Bounds for WalkablePointsContext and NearestWalkableContext. Both are
// geometry observations for a caller that chooses where to go next; neither
// approves a route, a stand point or movement.
const (
	WalkablePointsMax       = 16
	WalkableRadiusMax       = 60
	WalkableFloorBandMax    = 10
	walkableSamplesPerPoint = 24
)

// WalkableOptions selects random walkable points around a start.
type WalkableOptions struct {
	// Horizontal distance band from start, in yards.
	MinRadius, MaxRadius float32
	// A point is on the start's floor when its height differs from the start
	// polygon's floor by at most FloorBand yards.
	FloorBand float32
	Count     int
	// Seed makes the sample reproducible; callers wanting new directions pass a
	// new seed.
	Seed int64
}

// WalkablePointsContext reports up to Count random walkable navmesh points
// that are polygon-connected to the start's own ground polygon, lie between
// MinRadius and MaxRadius yards (horizontally) from start, and stay within
// FloorBand yards of the start polygon's floor. Connection follows navmesh
// polygon adjacency, so a point on another floor level or across a gap the
// mesh does not join is never returned. Fewer points than requested, including
// none, is a valid observation.
func WalkablePointsContext(ctx context.Context, dataDir string, mapID uint32, start Point, o WalkableOptions) ([]Point, error) {
	if err := o.Validate(); err != nil {
		return nil, err
	}
	var out []Point
	_, err := withGroundPlanner(ctx, dataDir, mapID, start, start, func(ctx context.Context, p *planner, _ mapWindow) ([]Point, error) {
		var err error
		out, err = p.walkablePoints(ctx, start, o)
		return nil, err
	})
	return out, err
}

// Validate reports whether the options are within the documented bounds.
func (o WalkableOptions) Validate() error {
	if !(o.MinRadius >= 0 && o.MaxRadius > 0 && o.MinRadius <= o.MaxRadius && o.MaxRadius <= WalkableRadiusMax) {
		return errors.New("walkable radius band must satisfy 0 <= min <= max <= 60 yd with max > 0")
	}
	if !(o.FloorBand > 0 && o.FloorBand <= WalkableFloorBandMax) {
		return errors.New("walkable floor band must be in (0, 10] yd")
	}
	if o.Count < 1 || o.Count > WalkablePointsMax {
		return errors.New("walkable point count must be 1..16")
	}
	return nil
}

func (p *planner) walkablePoints(ctx context.Context, start Point, o WalkableOptions) ([]Point, error) {
	if p.query == nil {
		return nil, errors.New("walkable point query requires a navigation mesh")
	}
	startRef, floor, err := p.groundRef(start)
	if err != nil {
		return nil, err
	}
	rng := rand.New(rand.NewSource(o.Seed))
	frand := func() float32 { return rng.Float32() }
	center := recast(Point{start.X, start.Y, floor})
	var out []Point
	for attempt := 0; attempt < o.Count*walkableSamplesPerPoint && len(out) < o.Count; attempt++ {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		var ref detour.DtPolyRef
		var v [3]float32
		if st := p.query.FindRandomPointAroundCircle(startRef, center[:], o.MaxRadius, p.filter, frand, &ref, v[:]); detour.DtStatusFailed(st) || ref == 0 {
			continue
		}
		q := Point{X: v[2], Y: v[0], Z: v[1]}
		h, err := p.groundHeightAt(ref, q)
		if err != nil || !finite(h) {
			continue
		}
		q.Z = h
		d := math.Hypot(float64(q.X-start.X), float64(q.Y-start.Y))
		if d < float64(o.MinRadius) || d > float64(o.MaxRadius) || math.Abs(float64(h-floor)) > float64(o.FloorBand) {
			continue
		}
		duplicate := false
		for _, have := range out {
			if math.Hypot(float64(have.X-q.X), float64(have.Y-q.Y)) < 1 {
				duplicate = true
				break
			}
		}
		if !duplicate {
			out = append(out, q)
		}
	}
	return out, nil
}

// NearestWalkableContext reports the walkable navmesh point horizontally
// nearest to at whose floor lies within floorBand yards of at.Z, searching at
// most radius yards horizontally. It answers "where is the ground on this
// floor near the point I asked for" after a route refusal such as "no nearby
// ground polygon". ok is false when no such floor exists in the searched box.
// It never moves, approves or replans anything.
func NearestWalkableContext(ctx context.Context, dataDir string, mapID uint32, start, at Point, radius, floorBand float32) (point Point, ok, truncated bool, err error) {
	if !(radius > 0 && radius <= WalkableRadiusMax) || !(floorBand > 0 && floorBand <= WalkableFloorBandMax) {
		return Point{}, false, false, errors.New("nearest walkable needs radius in (0, 60] and floor band in (0, 10] yd")
	}
	_, err = withGroundPlanner(ctx, dataDir, mapID, start, at, func(_ context.Context, p *planner, w mapWindow) ([]Point, error) {
		if !w.contains(at) {
			return nil, errors.New("nearest walkable point is outside the navigation tile window")
		}
		var e error
		point, ok, truncated, e = p.nearestWalkable(at, radius, floorBand)
		return nil, e
	})
	return point, ok, truncated, err
}

const nearestWalkableCandidates = 512

func (p *planner) nearestWalkable(at Point, radius, floorBand float32) (Point, bool, bool, error) {
	if p.query == nil {
		return Point{}, false, false, errors.New("nearest walkable query requires a navigation mesh")
	}
	v := recast(at)
	ext := [3]float32{radius, floorBand, radius}
	var refs [nearestWalkableCandidates]detour.DtPolyRef
	var count int
	st := p.query.QueryPolygons(v[:], ext[:], p.filter, refs[:], &count, len(refs))
	if detour.DtStatusFailed(st) || count < 0 || count > len(refs) {
		return Point{}, false, false, errors.New("nearest walkable candidate query failed")
	}
	// A full buffer still yields a valid nearest among the candidates read,
	// but a nearer polygon may be unread: report that, never hide it.
	truncated := st&detour.DT_BUFFER_TOO_SMALL != 0 || count == len(refs)
	best, found := math.Inf(1), false
	var out Point
	for _, ref := range refs[:count] {
		var flags uint16
		if st := p.mesh.GetPolyFlags(ref, &flags); detour.DtStatusFailed(st) || !walkSurfaceFlags(flags) {
			continue
		}
		var c [3]float32
		var over bool
		if st := p.query.ClosestPointOnPoly(ref, v[:], c[:], &over); detour.DtStatusFailed(st) {
			continue
		}
		q := Point{X: c[2], Y: c[0], Z: c[1]}
		var h float32
		if st := p.query.GetPolyHeight(ref, c[:], &h); !detour.DtStatusFailed(st) && finite(h) {
			q.Z = h
		}
		if math.Abs(float64(q.Z-at.Z)) > float64(floorBand) {
			continue
		}
		d := math.Hypot(float64(q.X-at.X), float64(q.Y-at.Y))
		if d > float64(radius) {
			continue
		}
		if d < best || d == best && math.Abs(float64(q.Z-at.Z)) < math.Abs(float64(out.Z-at.Z)) {
			best, out, found = d, q, true
		}
	}
	return out, found, truncated, nil
}
