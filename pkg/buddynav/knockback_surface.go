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
					wallDistance, otherDistance, err := model.groups[i].knockbackFaceDistances(ctx, local, direction, length/spawn.scale, spawn.inv)
					if err != nil {
						return 0, false, false, err
					}
					for _, face := range []struct {
						distance float32
						wall     bool
					}{{wallDistance, true}, {otherDistance, false}} {
						if face.distance == float32(math.MaxFloat32) {
							continue
						}
						d := face.distance * spawn.scale
						if !hit || d < best-.002 {
							best, hit, vertical = d, true, face.wall
						} else if d <= best+.002 {
							best = min(best, d)
							vertical = vertical && face.wall
						}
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

// Keep both classes of actual first face. Returning one nearest triangle can
// hide a co-located underside behind the same group's vertical triangle.
func (g *floorGeometry) knockbackFaceDistances(ctx context.Context, origin, direction Point, reach float32, inv [3][3]float32) (float32, float32, error) {
	wall, other := float32(math.MaxFloat32), float32(math.MaxFloat32)
	end := Point{origin.X + direction.X*reach, origin.Y + direction.Y*reach, origin.Z + direction.Z*reach}
	lo := Point{min(origin.X, end.X) - .01, min(origin.Y, end.Y) - .01, min(origin.Z, end.Z) - .01}
	hi := Point{max(origin.X, end.X) + .01, max(origin.Y, end.Y) + .01, max(origin.Z, end.Z) + .01}
	for i := 0; i < len(g.triangles); i += floorBlockSize {
		if i%1024 == 0 {
			if err := ctx.Err(); err != nil {
				return wall, other, err
			}
		}
		if g.blocks != nil {
			b := g.blocks[i/floorBlockSize]
			if hi.X < b.low.X || lo.X > b.high.X || hi.Y < b.low.Y || lo.Y > b.high.Y || hi.Z < b.low.Z || lo.Z > b.high.Z {
				continue
			}
		}
		for _, tri := range g.triangles[i:min(i+floorBlockSize, len(g.triangles))] {
			a, b, c := g.vertices[tri[0]], g.vertices[tri[1]], g.vertices[tri[2]]
			d, hit := floorTriangle(origin, direction, a, b, c, reach)
			if !hit {
				continue
			}
			normal := floorCross(floorSub(b, a), floorSub(c, a))
			norm := math.Sqrt(float64(normal.X*normal.X + normal.Y*normal.Y + normal.Z*normal.Z))
			nz := inv[0][2]*normal.X + inv[1][2]*normal.Y + inv[2][2]*normal.Z
			if norm > 0 && math.Abs(float64(nz))/norm <= .01 {
				wall = min(wall, d)
			} else {
				other = min(other, d)
			}
		}
	}
	return wall, other, ctx.Err()
}
