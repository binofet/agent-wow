package buddynav

import (
	"context"
	"fmt"
	"math"
)

// Distances along a collision ray this close describe coincident contacts.
const knockbackContactTolerance = .002

// Different normals at a corner have no unique slide direction. A nearby
// overhead face also prevents using the wall as the first contact.
type knockbackFaces struct {
	wall, other, cap float32
	normal           Point
	leaving          []knockbackSupportFace
}

func newKnockbackFaces() knockbackFaces {
	return knockbackFaces{wall: math.MaxFloat32, other: math.MaxFloat32, cap: math.MaxFloat32}
}

func (h knockbackFaces) oneWall() bool {
	return h.wall < math.MaxFloat32 && h.other > h.wall+knockbackContactTolerance
}

func (h *knockbackFaces) considerWall(d float32, normal Point) {
	if h.wall != math.MaxFloat32 && (math.Abs(float64(h.normal.X-normal.X)) > .0001 || math.Abs(float64(h.normal.Y-normal.Y)) > .0001) {
		h.other = min(h.other, max(d, h.wall))
	}
	if d < h.wall {
		h.wall, h.normal = d, normal
	}
}

// A VMAP group may be instanced more than once. The nine body rays must
// exclude only the exact supporting triangle exited by this chord.
type knockbackSupportFace struct {
	spawn    floorSpawn
	group    *floorGeometry
	triangle [3]uint32
}

type knockbackBodyContact struct {
	leaving   []knockbackSupportFace
	fraction  float64
	normal    Point
	wall, top bool
}

func (f *floorReader) knockbackBodyContact(ctx context.Context, from, to Point) (knockbackBodyContact, bool, error) {
	faces := newKnockbackFaces()
	if err := f.knockbackFacesInChord(ctx, from, to, &faces); err != nil {
		return knockbackBodyContact{}, false, err
	}
	first := min(faces.wall, faces.other)
	if first == math.MaxFloat32 {
		return knockbackBodyContact{leaving: faces.leaving}, false, nil
	}
	// Retain the cap only when the swept face actually joins the first
	// contact. A triangle hitting the side below head height cannot qualify.
	return knockbackBodyContact{leaving: faces.leaving, fraction: float64(first) / distance(from, to), normal: faces.normal,
		wall: faces.oneWall(), top: faces.cap <= first+1.0/720}, true, nil
}

func (f *floorReader) knockbackFacesInChord(ctx context.Context, from, to Point, faces *knockbackFaces) error {
	length := float32(distance(from, to))
	if length == 0 {
		return ctx.Err()
	}
	origin := Point{vmapMid - from.X, vmapMid - from.Y, from.Z}
	end := Point{vmapMid - to.X, vmapMid - to.Y, to.Z}
	dir := Point{(from.X - to.X) / length, (from.Y - to.Y) / length, (to.Z - from.Z) / length}
	const radius, height = knockbackBodyRadius, knockbackBodyHeight
	low := Point{min(origin.X, end.X) - radius, min(origin.Y, end.Y) - radius, min(origin.Z, end.Z)}
	high := Point{max(origin.X, end.X) + radius, max(origin.Y, end.Y) + radius, max(origin.Z, end.Z) + height}
	x1, y1 := mapGrid(Point{X: min(from.X, to.X) - radius, Y: min(from.Y, to.Y) - radius})
	x2, y2 := mapGrid(Point{X: max(from.X, to.X) + radius, Y: max(from.Y, to.Y) + radius})
	for x := min(x1, x2); x <= max(x1, x2); x++ {
		for y := min(y1, y2); y <= max(y1, y2); y++ {
			spawns, err := f.spawns(fmt.Sprintf("%03d_%02d_%02d.vmtile", f.mapID, y, x))
			if err != nil {
				return err
			}
			for n, spawn := range spawns {
				if n%64 == 0 {
					if err := ctx.Err(); err != nil {
						return err
					}
				}
				if high.X < spawn.lo.X || low.X > spawn.hi.X || high.Y < spawn.lo.Y || low.Y > spawn.hi.Y || high.Z < spawn.lo.Z || low.Z > spawn.hi.Z {
					continue
				}
				model, err := f.model(spawn.name)
				if err != nil {
					return err
				}
				local := floorSub(origin, spawn.pos)
				local = floorMul(spawn.inv, Point{local.X / spawn.scale, local.Y / spawn.scale, local.Z / spawn.scale})
				direction := floorMul(spawn.inv, dir)
				for i := range model.groups {
					if err := model.groups[i].measureKnockbackFaces(ctx, local, direction, length/spawn.scale, spawn, floorSub(to, from), faces); err != nil {
						return err
					}
				}
			}
			if !f.globalTiled {
				return ctx.Err()
			}
		}
	}
	return ctx.Err()
}

func (g *floorGeometry) measureKnockbackFaces(ctx context.Context, origin, direction Point, reach float32, spawn floorSpawn, step Point, faces *knockbackFaces) error {
	end := Point{origin.X + direction.X*reach, origin.Y + direction.Y*reach, origin.Z + direction.Z*reach}
	padding := .01 + (knockbackBodyHeight+2*knockbackBodyRadius)/spawn.scale
	lo := Point{min(origin.X, end.X) - padding, min(origin.Y, end.Y) - padding, min(origin.Z, end.Z) - padding}
	hi := Point{max(origin.X, end.X) + padding, max(origin.Y, end.Y) + padding, max(origin.Z, end.Z) + padding}
	for i := 0; i < len(g.triangles); i += floorBlockSize {
		if i%1024 == 0 {
			if err := ctx.Err(); err != nil {
				return err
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
			if max(a.X, b.X, c.X) < lo.X || min(a.X, b.X, c.X) > hi.X || max(a.Y, b.Y, c.Y) < lo.Y || min(a.Y, b.Y, c.Y) > hi.Y ||
				max(a.Z, b.Z, c.Z) < lo.Z || min(a.Z, b.Z, c.Z) > hi.Z {
				continue
			}
			world := func(p Point) Point {
				v := floorSub(p, origin)
				inv := spawn.inv
				return Point{-(inv[0][0]*v.X + inv[1][0]*v.Y + inv[2][0]*v.Z) * spawn.scale,
					-(inv[0][1]*v.X + inv[1][1]*v.Y + inv[2][1]*v.Z) * spawn.scale,
					(inv[0][2]*v.X + inv[1][2]*v.Y + inv[2][2]*v.Z) * spawn.scale}
			}
			pa, pb, pc := world(a), world(b), world(c)
			side, cap := knockbackTriangleContact(pa, pb, pc, step)
			fraction := min(side, cap)
			if fraction > 1 {
				continue
			}
			d := fraction * reach * spawn.scale
			if cap <= 1 {
				faces.cap = min(faces.cap, cap*reach*spawn.scale)
			}
			normal := floorCross(floorSub(b, a), floorSub(c, a))
			// Choose the orientation opposite the incident ray before applying
			// the inverse transpose and the VMAP-to-world XY sign change.
			if floorDot(normal, direction) > 0 {
				normal = Point{-normal.X, -normal.Y, -normal.Z}
			}
			norm := math.Sqrt(float64(normal.X*normal.X + normal.Y*normal.Y + normal.Z*normal.Z))
			inv := spawn.inv
			nz := inv[0][2]*normal.X + inv[1][2]*normal.Y + inv[2][2]*normal.Z
			if norm > 0 && math.Abs(float64(nz))/norm <= .01 {
				nx := -(inv[0][0]*normal.X + inv[1][0]*normal.Y + inv[2][0]*normal.Z)
				ny := -(inv[0][1]*normal.X + inv[1][1]*normal.Y + inv[2][1]*normal.Z)
				xy := float32(math.Hypot(float64(nx), float64(ny)))
				faces.considerWall(d, Point{X: nx / xy, Y: ny / xy})
			} else {
				// An upslope corner of the footprint can already overlap the floor
				// under the launch point. Moving strictly away is not a new impact.
				if side == 0 && cap > 1 && step.Z > 0 && leavingKnockbackFloor(pa, pb, pc, step) {
					faces.leaving = append(faces.leaving, knockbackSupportFace{spawn: spawn, group: g, triangle: tri})
					continue
				}
				faces.other = min(faces.other, d)
			}
		}
	}
	return ctx.Err()
}

// The vertices are relative to the center of the feet. Verify support on
// this triangle itself using the ground-contact band. A floor just above
// the reported feet can still coincide with them. A deeper penetration,
// an overhead plane and motion into or along the plane cannot qualify.
func leavingKnockbackFloor(a, b, c, step Point) bool {
	n := floorCross(floorSub(b, a), floorSub(c, a))
	if n.Z*floorDot(n, step) <= 0 {
		return false
	}
	const contactBand = .025
	depth, supported := floorTriangle(Point{Z: contactBand}, Point{Z: -1}, a, b, c, 2*contactBand)
	return supported && depth >= contactBand-knockbackContactTolerance
}
