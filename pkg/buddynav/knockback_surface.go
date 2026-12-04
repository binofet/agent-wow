package buddynav

import (
	"context"
	"fmt"
	"math"
)

// Only a measured vertical first face can cancel horizontal momentum. A tied
// or earlier overhead/sloped face stays ambiguous, even if a wall is nearby.
func (f *floorReader) knockbackWall(ctx context.Context, from, to Point, bearing float64) (bool, error) {
	best := float32(math.MaxFloat32)
	wall := false
	for _, height := range []float32{.1, .9, 1.7} {
		for _, side := range []float64{-.25, 0, .25} {
			a, b := from, to
			dx, dy := float32(-math.Sin(bearing)*side), float32(math.Cos(bearing)*side)
			a.X, a.Y, a.Z = a.X+dx, a.Y+dy, a.Z+height
			b.X, b.Y, b.Z = b.X+dx, b.Y+dy, b.Z+height
			d, vertical, hit, err := f.knockbackFace(ctx, a, b)
			if err != nil {
				return false, err
			}
			if !hit {
				continue
			}
			if d < best-.002 {
				best, wall = d, vertical
			} else if d <= best+.002 {
				wall = wall && vertical
				best = min(best, d)
			}
		}
	}
	return best < float32(math.MaxFloat32) && wall, nil
}

func (f *floorReader) knockbackFace(ctx context.Context, from, to Point) (float32, bool, bool, error) {
	length := float32(distance(from, to))
	if length == 0 {
		return 0, false, false, ctx.Err()
	}
	origin := Point{vmapMid - from.X, vmapMid - from.Y, from.Z}
	end := Point{vmapMid - to.X, vmapMid - to.Y, to.Z}
	dir := Point{(from.X - to.X) / length, (from.Y - to.Y) / length, (to.Z - from.Z) / length}
	best, hit, vertical := length, false, false
	x1, y1 := mapGrid(from)
	x2, y2 := mapGrid(to)
	for x := min(x1, x2); x <= max(x1, x2); x++ {
		for y := min(y1, y2); y <= max(y1, y2); y++ {
			spawns, err := f.spawns(fmt.Sprintf("%03d_%02d_%02d.vmtile", f.mapID, y, x))
			if err != nil {
				return 0, false, false, err
			}
			for n, spawn := range spawns {
				if n%64 == 0 {
					if err := ctx.Err(); err != nil {
						return 0, false, false, err
					}
				}
				if max(origin.X, end.X) < spawn.lo.X || min(origin.X, end.X) > spawn.hi.X || max(origin.Y, end.Y) < spawn.lo.Y || min(origin.Y, end.Y) > spawn.hi.Y || max(origin.Z, end.Z) < spawn.lo.Z || min(origin.Z, end.Z) > spawn.hi.Z {
					continue
				}
				model, err := f.model(spawn.name)
				if err != nil {
					return 0, false, false, err
				}
				local := floorSub(origin, spawn.pos)
				local = floorMul(spawn.inv, Point{local.X / spawn.scale, local.Y / spawn.scale, local.Z / spawn.scale})
				direction := floorMul(spawn.inv, dir)
				for i := range model.groups {
					d, normal, found, err := model.groups[i].rayContact(ctx, local, direction, (best+.002)/spawn.scale, false)
					if err != nil {
						return 0, false, false, err
					}
					if !found {
						continue
					}
					d *= spawn.scale
					norm := math.Sqrt(float64(normal.X*normal.X + normal.Y*normal.Y + normal.Z*normal.Z))
					nz := spawn.inv[0][2]*normal.X + spawn.inv[1][2]*normal.Y + spawn.inv[2][2]*normal.Z
					isWall := norm > 0 && math.Abs(float64(nz))/norm <= .01
					if !hit || d < best-.002 {
						best, hit, vertical = d, true, isWall
					} else if d <= best+.002 {
						best = min(best, d)
						vertical = vertical && isWall
					}
				}
			}
			if !f.globalTiled {
				return best, vertical, hit, ctx.Err()
			}
		}
	}
	return best, vertical, hit, ctx.Err()
}
