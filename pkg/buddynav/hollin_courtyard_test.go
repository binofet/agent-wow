package buddynav

import (
	"context"
	"os"
	"testing"
)

// Brann's K24 (15 Dec): Hollin's approach_target from inside the walled Abbey
// courtyard (-8854,-193) to (-8771,-186) failed with "navigation sampled path
// exceeds 256 points". The route is real: 83 yd straight, but the mesh leaves
// the courtyard through the west gate (about -8909,-140) for 235 yd, which
// samples to 268 points, within MaxRouteLength yet over the old 256 cap.
// Optional acceptance on extracted public client assets only.
func TestNorthshireCourtyardRouteWithinLengthIsNotRefusedForSampleCount(t *testing.T) {
	dir := os.Getenv("BUDDY_NAV_FLOOR_TEST_DATA_DIR")
	if dir == "" {
		t.Skip("set BUDDY_NAV_FLOOR_TEST_DATA_DIR to independent static Northshire assets")
	}
	start, dest := Point{-8854, -193, 82}, Point{-8771, -186, 82}
	route, err := PlanMapContext(context.Background(), dir, 0, start, dest)
	if err != nil {
		t.Fatal(err)
	}
	if len(route) <= MaxPoints || len(route) > MaxSampledPoints || distance(route[0], start) > EndpointTolerance || distance(route[len(route)-1], dest) > EndpointTolerance {
		t.Fatal("route did not exercise the sampled bound", len(route))
	}
	var length, gate float64
	for i := 1; i < len(route); i++ {
		step := distance(route[i-1], route[i])
		length += step
		if step > 2 {
			t.Fatal("sample spacing exceeds 2 yd", i, step)
		}
		if route[i].X < -8900 && route[i].Y > -150 {
			gate++
		}
	}
	if length < 200 || length > MaxRouteLength || gate == 0 {
		t.Fatal("not the courtyard-gate route", length, gate)
	}
	t.Logf("samples=%d length=%.1f", len(route), length)
}

func TestSampledRouteBoundCoversTheRouteLengthBudget(t *testing.T) {
	// One sample per yard over the whole budget plus every corridor corner.
	if MaxSampledPoints < int(MaxRouteLength)+MaxPoints+1 {
		t.Fatal("sampled bound cannot hold a route the planner accepts")
	}
}
