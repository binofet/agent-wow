package buddynav

import (
	"context"
	"math"
	"testing"
)

// One small sloped triangle sits above the rest of the map. A stationary
// body's uphill foot is inside the slope while its center rests on top.
func knockbackLaunchSlope(start Point, floorOffset float32) *floorReader {
	f := knockbackSurfaceReader(0, 0, 0, true)
	g := &f.models["faces"].groups[0]
	for _, v := range []Point{{X: -1, Y: -1}, {X: 1, Y: -1}, {Y: 1}} {
		g.vertices = append(g.vertices, Point{-(start.X + v.X), -(start.Y + v.Y), start.Z + floorOffset - .7*v.Y})
	}
	g.triangles = append(g.triangles, [3]uint32{0, 1, 2})
	return f
}

func TestKnockbackLeavesItsSupportingSlope(t *testing.T) {
	for _, tc := range []struct {
		name        string
		floorOffset float32
	}{
		{"slightly_below_feet", -.0003},
		{"on_foot_plane", 0},
		{"slightly_above_feet", .00036},
		{"below_within_ground_contact_band", -.024},
		{"above_within_contact_coincidence", .0019},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkKnockbackLeavesSlope(t, tc.floorOffset)
		})
	}
}

func checkKnockbackLeavesSlope(t *testing.T, floorOffset float32) {
	t.Helper()
	isolateMapCache(t)
	ctx := context.Background()
	dir := regionAssetDirectories(t)
	start := Point{X: 1, Y: 1, Z: 1}
	mapFixture(t, dir, 1, Point{X: start.X, Y: start.Y}) // Flat landing at z=0 beyond the triangle.
	window, err := newMapWindow(1, start, Point{X: 6, Y: 6})
	if err != nil {
		t.Fatal(err)
	}
	<-currentMapPlanners.gate
	p, err := cachedMapPlanner(ctx, dir, window)
	if err == nil {
		f := knockbackLaunchSlope(start, floorOffset)
		f.window, f.dir, f.mapID = p.floors.window, p.floors.dir, p.floors.mapID
		p.floors = f
	}
	currentMapPlanners.gate <- struct{}{}
	if err != nil {
		t.Fatal(err)
	}
	const speed = 5
	contact, err := PlanKnockbackContactContext(ctx, dir, 1, start, math.Pi/4, speed, 8)
	if err != nil || len(contact.Path) < 2 {
		t.Fatalf("failed to leave sloped support for open air: %v", err)
	}
	last := contact.Path[len(contact.Path)-1]
	wantDelta := speed * last.At.Seconds() / math.Sqrt2
	if contact.Impact != nil || last.Swimming || last.Point.Z != 0 || last.At != last.FallTime ||
		wantDelta < 2 || math.Abs(float64(last.Point.X-start.X)-wantDelta) > .01 ||
		math.Abs(float64(last.Point.Y-start.Y)-wantDelta) > .01 {
		t.Fatalf("lost launch momentum or measured ground contact: %+v impact=%+v", last, contact.Impact)
	}
}

func TestKnockbackRejectsOtherInitialSlopeIntersections(t *testing.T) {
	ctx := context.Background()
	foot := Point{X: 1, Y: 1, Z: 1}
	for _, tc := range []struct {
		name       string
		feetOffset float32
		step       Point
	}{
		{"moving_into_slope", 0, Point{Y: -.4, Z: .05}},
		{"moving_into_coincident_floor", -.00065, Point{Y: -.4, Z: .05}},
		{"penetrating_at_center", -.02, Point{X: .2, Y: .2, Z: .35}},
		{"past_contact_coincidence", -.003, Point{X: .2, Y: .2, Z: .35}},
		{"past_upper_ground_band", -.03, Point{X: .2, Y: .2, Z: .35}},
		{"no_support_at_center", .04, Point{X: .2, Y: .2, Z: .35}},
		{"descending", 0, Point{X: .2, Y: .4, Z: -.02}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := knockbackLaunchSlope(foot, -.0003)
			from := foot
			from.Z += tc.feetOffset
			to := Point{from.X + tc.step.X, from.Y + tc.step.Y, from.Z + tc.step.Z}
			contact, hit, err := f.knockbackBodyContact(ctx, from, to)
			if err != nil || !hit || contact.wall {
				t.Fatalf("lost a physical intersection: hit=%t contact=%+v err=%v", hit, contact, err)
			}
		})
	}
}

func TestKnockbackClearanceLeavesOnlyItsExactSupportingFace(t *testing.T) {
	t.Run("floor_below_feet", func(t *testing.T) { checkKnockbackClearanceLeavesExactFace(t, -.0003) })
	t.Run("floor_above_feet", func(t *testing.T) { checkKnockbackClearanceLeavesExactFace(t, .00036) })
}

func checkKnockbackClearanceLeavesExactFace(t *testing.T, floorOffset float32) {
	t.Helper()
	ctx := context.Background()
	for _, obstruction := range []string{"none", "same_group_other_triangle", "same_model_other_spawn"} {
		t.Run(obstruction, func(t *testing.T) {
			from := Point{1, 1, 1}
			to := Point{1.15, 1.15, 1.35}
			f := knockbackLaunchSlope(from, floorOffset)
			contact, hit, err := f.knockbackBodyContact(ctx, from, to)
			if err != nil || hit || len(contact.leaving) != 1 {
				t.Fatalf("wrong initial support: hit=%t contact=%+v err=%v", hit, contact, err)
			}
			// This foot ray crosses the supporting plane from below.
			a, b := Point{1.1768, .8232, 1.1}, Point{1.3268, .9732, 1.45}
			if clear, err := f.lineOfSightAtMinimum(ctx, a, b, 0); err != nil || clear {
				t.Fatalf("ordinary ray did not measure the floor: clear=%t err=%v", clear, err)
			}
			switch obstruction {
			case "same_group_other_triangle":
				g := &f.models["faces"].groups[0]
				for _, p := range g.vertices[:3] {
					p.Z += .01
					g.vertices = append(g.vertices, p)
				}
				g.triangles = append(g.triangles, [3]uint32{3, 4, 5})
			case "same_model_other_spawn":
				other := f.globalSpawns[0]
				other.pos.Z += .01
				f.globalSpawns = append(f.globalSpawns, other)
			}
			clear, err := f.lineOfSightExcept(ctx, a, b, 0, contact.leaving)
			if err != nil || clear != (obstruction == "none") {
				t.Fatalf("wrong clearance past the supporting face: clear=%t err=%v", clear, err)
			}
		})
	}
}
