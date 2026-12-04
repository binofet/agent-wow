package buddynav

import (
	"container/list"
	"context"
	"testing"
)

func TestKnockbackFirstFaceRejectsRoofEvenWithNearbyLaterWall(t *testing.T) {
	for _, kind := range []string{"wall", "roof", "roof_then_wall"} {
		t.Run(kind, func(t *testing.T) {
			f := newFloorReader("")
			f.window = &mapWindow{}
			f.globalLoaded = true
			f.lru = list.New()
			g := floorGeometry{}
			vertex := func(x, y, z float32) uint32 {
				g.vertices = append(g.vertices, Point{vmapMid - x, vmapMid - y, z})
				return uint32(len(g.vertices) - 1)
			}
			quad := func(a, b, c, d Point) {
				i := vertex(a.X, a.Y, a.Z)
				j := vertex(b.X, b.Y, b.Z)
				k := vertex(c.X, c.Y, c.Z)
				l := vertex(d.X, d.Y, d.Z)
				g.triangles = append(g.triangles, [3]uint32{i, j, k}, [3]uint32{i, k, l})
			}
			if kind != "wall" {
				quad(Point{1.001, -2, 3.018}, Point{2, -2, 3.018}, Point{2, 2, 3.018}, Point{1.001, 2, 3.018})
			}
			if kind != "roof" {
				quad(Point{1.008, -2, 0}, Point{1.008, 2, 0}, Point{1.008, 2, 5}, Point{1.008, -2, 5})
			}
			m := &floorModel{groups: []floorGeometry{g}}
			m.elem = f.lru.PushFront(m)
			f.models["face"] = m
			f.globalSpawns = []floorSpawn{{name: "face", scale: 1, inv: [3][3]float32{{1, 0, 0}, {0, 1, 0}, {0, 0, 1}}, lo: Point{vmapMid - 3, vmapMid - 3, -1}, hi: Point{vmapMid + 3, vmapMid + 3, 6}}}
			// The head rises through the roof at x~=1.003 before the wall at1.008.
			wall, err := f.knockbackWall(context.Background(), Point{.96, 0, 1.27}, Point{1.04, 0, 1.36}, 0)
			if err != nil || wall != (kind == "wall") {
				t.Fatal("earliest surface was not classified", kind, wall, err)
			}
		})
	}
}
