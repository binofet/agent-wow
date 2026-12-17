package buddynav

import (
	"context"
	"math"
	"os"
	"testing"
)

// The stacked hill fixture has a lower hill floor (z 90..94) and an
// unconnected upper floor at z 100 over the same 20x20 footprint.
func TestWalkablePointsStayOnTheStartFloorAndInsideTheBand(t *testing.T) {
	p := detailHillMesh(t, true)
	start := Point{-8899, -99, 90}
	o := WalkableOptions{MinRadius: 5, MaxRadius: 15, FloorBand: 5, Count: 8, Seed: 7}
	got, err := p.walkablePoints(context.Background(), start, o)
	if err != nil || len(got) == 0 {
		t.Fatal(got, err)
	}
	for _, q := range got {
		d := math.Hypot(float64(q.X-start.X), float64(q.Y-start.Y))
		if d < 5 || d > 15 {
			t.Fatalf("point %v is %.2f yd away", q, d)
		}
		if q.Z > 95 {
			t.Fatalf("point %v left the start floor for the unconnected upper floor", q)
		}
		if _, h, err := p.groundRef(q); err != nil || math.Abs(float64(h-q.Z)) > 0.05 {
			t.Fatalf("point %v is not on walkable ground: %v %v", q, h, err)
		}
	}
	again, _ := p.walkablePoints(context.Background(), start, o)
	if len(again) != len(got) || again[0] != got[0] {
		t.Fatal("same seed must give the same sample")
	}
	o.Seed = 8
	other, _ := p.walkablePoints(context.Background(), start, o)
	if len(other) > 0 && other[0] == got[0] {
		t.Fatal("a new seed should give new directions")
	}
}

func TestWalkablePointsFromTheUpperFloorStayUp(t *testing.T) {
	p := detailHillMesh(t, true)
	got, err := p.walkablePoints(context.Background(), Point{-8899, -99, 100}, WalkableOptions{MaxRadius: 20, FloorBand: 2, Count: 6, Seed: 1})
	if err != nil || len(got) == 0 {
		t.Fatal(got, err)
	}
	for _, q := range got {
		if math.Abs(float64(q.Z-100)) > 0.05 {
			t.Fatalf("upper-floor sample %v", q)
		}
	}
}

func TestNearestWalkableFindsTheFloorAtTheRequestedHeight(t *testing.T) {
	p := testMesh(t) // ground | water | ground strips at z 90
	// Inside the water strip: the nearest ground lies at the strip edge.
	at := Point{-8895, -92.5, 90.3}
	q, ok, _, err := p.nearestWalkable(at, 6, 2)
	if err != nil || !ok {
		t.Fatal(q, ok, err)
	}
	if math.Abs(float64(q.Z-90)) > 0.05 || math.Hypot(float64(q.X-at.X), float64(q.Y-at.Y)) > 2.6 {
		t.Fatalf("nearest ground %v for %v", q, at)
	}
	if _, ok, _, _ := p.nearestWalkable(Point{-8895, -92.5, 99}, 6, 2); ok {
		t.Fatal("no floor near z 99 should be reported")
	}
	s := detailHillMesh(t, true)
	up, ok, truncated, err := s.nearestWalkable(Point{-8890, -90, 99.5}, 4, 2)
	if err != nil || !ok || truncated || math.Abs(float64(up.Z-100)) > 0.05 {
		t.Fatal("upper floor at its own height", up, ok, err)
	}
}

func TestWalkableOptionsAreBounded(t *testing.T) {
	for _, o := range []WalkableOptions{
		{MaxRadius: 0, FloorBand: 1, Count: 1},
		{MinRadius: 9, MaxRadius: 5, FloorBand: 1, Count: 1},
		{MaxRadius: 61, FloorBand: 1, Count: 1},
		{MaxRadius: 5, FloorBand: 0, Count: 1},
		{MaxRadius: 5, FloorBand: 1, Count: 17},
	} {
		if o.Validate() == nil {
			t.Fatalf("accepted %+v", o)
		}
	}
}

// Live DMW floor: the tank stalled after Ironbark's Knock Away near
// (-64.5, 185.7, -3.47). Random steps from there must stay on that floor.
func TestDireMaulWestRandomStepAfterKnockAway(t *testing.T) {
	dir := os.Getenv("BUDDY_NAV_DIRE_MAUL_TEST_DATA_DIR")
	if dir == "" {
		t.Skip("set BUDDY_NAV_DIRE_MAUL_TEST_DATA_DIR to installed static navigation assets with map 429")
	}
	start := Point{-64.5, 185.7, -3.47}
	got, err := WalkablePointsContext(context.Background(), dir, 429, start, WalkableOptions{MinRadius: 5, MaxRadius: 15, FloorBand: 3, Count: 8, Seed: 1})
	if err != nil || len(got) == 0 {
		t.Fatal(got, err)
	}
	for _, q := range got {
		if math.Abs(float64(q.Z-start.Z)) > 3.5 {
			t.Fatalf("%v left the floor", q)
		}
		if route, err := PlanLegProgressContext(context.Background(), dir, 429, start, q); err != nil || len(route) < 2 {
			t.Fatalf("random step %v is not routable: %v", q, err)
		}
	}
}
