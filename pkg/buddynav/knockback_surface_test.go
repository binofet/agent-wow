package buddynav

import (
	"container/list"
	"context"
	"testing"
)

// Retained from the independent review that rejected d4eb1d6e.
// Encode both planes into one actual VMAP model group. Its local origin is
// placed at the map centre so the face coordinates themselves retain precision.
func knockbackSurfaceReader(wallX, roofX, roofZ float32, wallFirst bool) *floorReader {
	f := newFloorReader("")
	f.window = &mapWindow{}
	f.globalLoaded = true
	f.lru = list.New()
	g := floorGeometry{}
	quad := func(a, b, c, d Point) {
		n := uint32(len(g.vertices))
		for _, p := range []Point{a, b, c, d} {
			g.vertices = append(g.vertices, Point{-p.X, -p.Y, p.Z})
		}
		g.triangles = append(g.triangles, [3]uint32{n, n + 1, n + 2}, [3]uint32{n, n + 2, n + 3})
	}
	wall := func() {
		if wallX > 0 {
			quad(Point{wallX, -2, 0}, Point{wallX, 2, 0}, Point{wallX, 2, 7}, Point{wallX, -2, 7})
		}
	}
	roof := func() {
		if roofZ > 0 {
			quad(Point{roofX, -2, roofZ}, Point{3, -2, roofZ}, Point{3, 2, roofZ}, Point{roofX, 2, roofZ})
		}
	}
	if wallFirst {
		wall()
		roof()
	} else {
		roof()
		wall()
	}
	m := &floorModel{groups: []floorGeometry{g}}
	m.elem = f.lru.PushFront(m)
	f.models["faces"] = m
	f.globalSpawns = []floorSpawn{{name: "faces", scale: 1, inv: [3][3]float32{{1, 0, 0}, {0, 1, 0}, {0, 0, 1}}, pos: Point{vmapMid, vmapMid, 0}, lo: Point{vmapMid - 4, vmapMid - 4, -1}, hi: Point{vmapMid + 4, vmapMid + 4, 8}}}
	return f
}

func TestKnockbackSameGroupMixedFirstFaces(t *testing.T) {
	for _, tc := range []struct {
		name            string
		wx, rz          float32
		wallFirst, want bool
	}{
		{"one_vertical", 1, 0, true, true},
		{"roof_only", 0, 2.45, true, false},
		{"exact_coincident_wall_first", 1, 2.45, true, false},
		{"exact_coincident_roof_first", 1, 2.45, false, false},
		{"wall_then_roof_by_one_mm", 1, 2.4505, true, false},
		{"wall_separated_before_roof", 1, 2.47, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := knockbackSurfaceReader(tc.wx, .1, tc.rz, tc.wallFirst)
			contact, hit, err := f.knockbackBodyContact(context.Background(), Point{}, Point{2, 0, 2})
			wall := hit && contact.wall
			if err != nil || wall != tc.want {
				t.Fatalf("wrong disposition for two planes in one real model group: wall=%v err=%v", wall, err)
			}
		})
	}
}

func TestKnockbackGravityArcRoofBeforeLaterWall(t *testing.T) {
	ctx := context.Background()
	const hit = .2507
	z := float32(2+bodyElevation(hit, 8)) + 1.7
	for _, tc := range []struct {
		name   string
		wx, rz float32
		want   bool
	}{
		{"wall_only", 1.266, 0, true},
		{"roof_only", 0, z, false},
		{"roof_touched_before_wall", 1.266, z, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := knockbackSurfaceReader(tc.wx, 1.001, tc.rz, true)
			stop := &knockbackHorizontalStop{sweep: func(a, b Point) (knockbackBodyContact, bool, error) { return f.knockbackBodyContact(ctx, a, b) }}
			floor := func(p Point, above, below float32) (float32, bool, error) {
				return 0, 0 >= p.Z-below && 0 <= p.Z+above, nil
			}
			water := func(Point, float32, float32) (float32, bool, error) { return 0, false, nil }
			clear := func(a, b Point) (bool, error) { return f.lineOfSightAtMinimum(ctx, a, b, 0) }
			path, err := traceBodyFallWithHorizontalStop(ctx, []BodyMotionSample{{Point: Point{Z: 2}}}, 0, 4, 8, 0, true, floor, clear, water, stop)
			if tc.want {
				if err != nil || stop.impact == nil || !stop.impact.RestartFall || len(path) < 2 || path[len(path)-1].Point.Z != 0 {
					t.Fatalf("genuine vertical wall did not fall: %v %v", err, stop)
				}
				return
			}
			if err == nil || len(path) != 0 {
				t.Fatalf("earlier ceiling at x=1.0028 was classified as a later wall x=%g: stop=%v last=%+v", tc.wx, stop.at, path[len(path)-1])
			}
		})
	}
}
