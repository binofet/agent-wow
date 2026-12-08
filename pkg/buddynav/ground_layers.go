package buddynav

import (
	"context"
	"errors"
	"math"
	"slices"

	"github.com/o0olele/detour-go/detour"
)

// GroundLayerSearchYards bounds the vertical span reported by GroundLayersContext.
const GroundLayerSearchYards = 60

// destinationGroundError marks a ground-selection failure at the requested
// destination, as opposed to the start, without changing its message text.
type destinationGroundError struct {
	prefix string
	err    error
}

func (e destinationGroundError) Error() string { return e.prefix + e.err.Error() }
func (e destinationGroundError) Unwrap() error { return e.err }

// IsDestinationWithoutGround reports whether a planner error means no walkable
// ground polygon was found near the destination at its supplied height.
func IsDestinationWithoutGround(err error) bool {
	var d destinationGroundError
	return errors.As(err, &d) && errors.Is(d.err, errNoGroundPolygon)
}

// GroundLayersContext reports the walkable navmesh floor heights whose
// polygons contain at's exact XY within ±GroundLayerSearchYards of at.Z, using
// the same map window, mesh and ground/shallow-wading filter as a route from
// start. It is observation only: it never chooses, snaps or approves a
// destination, and an empty result means no such floor was found.
func GroundLayersContext(ctx context.Context, dataDir string, mapID uint32, start, at Point) ([]float32, error) {
	var layers []float32
	_, err := withGroundPlanner(ctx, dataDir, mapID, start, at, func(_ context.Context, p *planner, w mapWindow) ([]Point, error) {
		if !w.contains(at) {
			return nil, errors.New("ground layer point is outside the navigation tile window")
		}
		var err error
		layers, err = p.groundLayers(at)
		return nil, err
	})
	return layers, err
}

func (p *planner) groundLayers(q Point) ([]float32, error) {
	if p.query == nil {
		return nil, errors.New("ground layer query requires a navigation mesh")
	}
	v := recast(q)
	ext := [3]float32{0.5, GroundLayerSearchYards, 0.5}
	var refs [maxGroundCandidates]detour.DtPolyRef
	var count int
	st := p.query.QueryPolygons(v[:], ext[:], p.filter, refs[:], &count, len(refs))
	if detour.DtStatusFailed(st) || st&detour.DT_BUFFER_TOO_SMALL != 0 || count < 0 || count > len(refs) {
		return nil, errors.New("ground layer candidate query is incomplete")
	}
	var layers []float32
	for _, candidate := range refs[:count] {
		if h, err := p.groundHeightAt(candidate, q); err == nil && math.Abs(float64(h-q.Z)) <= GroundLayerSearchYards {
			layers = append(layers, h)
		}
	}
	slices.Sort(layers)
	// Adjacent polygons sharing an edge report the same floor once.
	out := layers[:0]
	for _, h := range layers {
		if len(out) == 0 || h-out[len(out)-1] > 0.1 {
			out = append(out, h)
		}
	}
	return out, nil
}
