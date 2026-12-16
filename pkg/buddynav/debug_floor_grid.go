package buddynav

import (
	"context"
	"errors"
	"math"
)

// DebugFloorSample compares, at one XY on one navmesh layer, the Detour
// surface height with the physical floor the route sampler measures there
// (terrain or VMAP collision, as floorNear selects it).
type DebugFloorSample struct {
	X        float32 `json:"x"`
	Y        float32 `json:"y"`
	Mesh     float32 `json:"mesh"`
	Physical float32 `json:"physical"`
	// Known is false where the sampler finds no physical floor near the mesh.
	Known bool `json:"known"`
}

// DebugFloorGridContext samples every navmesh layer on a square grid around
// center (half-width radius, spacing step) within GroundLayerSearchYards of
// center.Z and reports the route sampler's physical floor for each. It only
// reads navigation and collision assets. Rows are planned in separate bounded
// planner visits so a large grid does not exhaust one query budget.
func DebugFloorGridContext(ctx context.Context, dataDir string, mapID uint32, center Point, radius, step float32) ([]DebugFloorSample, error) {
	if !finite(radius) || radius <= 0 || radius > 65 || !finite(step) || step < 0.25 || radius/step > 260 {
		return nil, errors.New("floor grid requires radius in (0,65] and at most 520 samples per row")
	}
	var out []DebugFloorSample
	n := int(math.Floor(float64(2 * radius / step)))
	for i := 0; i <= n; i++ {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		x := center.X - radius + float32(i)*step
		row := Point{x, center.Y, center.Z}
		_, err := withGroundPlanner(ctx, dataDir, mapID, row, row, func(ctx context.Context, p *planner, w mapWindow) ([]Point, error) {
			for j := 0; j <= n; j++ {
				q := Point{x, center.Y - radius + float32(j)*step, center.Z}
				if !w.contains(q) {
					continue
				}
				layers, err := p.groundLayers(q)
				if err != nil {
					continue
				}
				for _, h := range layers {
					s := DebugFloorSample{X: q.X, Y: q.Y, Mesh: h}
					s.Physical, s.Known = p.floorNear(ctx, Point{q.X, q.Y, h})
					out = append(out, s)
				}
			}
			return nil, ctx.Err()
		})
		if err != nil {
			return out, err
		}
	}
	return out, nil
}
