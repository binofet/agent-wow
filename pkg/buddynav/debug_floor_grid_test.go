package buddynav

import (
	"context"
	"math"
	"os"
	"testing"
)

func TestDebugFloorGridRejectsOversizedGrid(t *testing.T) {
	if _, err := DebugFloorGridContext(context.Background(), t.TempDir(), 429, Point{}, 80, 1); err == nil {
		t.Fatal("radius over 65 yards was accepted")
	}
	if _, err := DebugFloorGridContext(context.Background(), t.TempDir(), 429, Point{}, 10, 0.1); err == nil {
		t.Fatal("step under 0.25 yards was accepted")
	}
}

// The Dire Maul West courtyard step: Detour draws a smooth ramp where the
// physical floor rises about 1.1 yd at once (the recorded "unsupported vertical
// ledge" at 3.6,834.3). Local check:
//
//	BUDDY_NAV_DATA_DIR=/abs/dir/with/maps+mmaps+vmaps go test ./pkg/buddynav -run DebugFloorGridCourtyard -v
func TestDebugFloorGridCourtyardLedge(t *testing.T) {
	dir := os.Getenv("BUDDY_NAV_DATA_DIR")
	if dir == "" {
		t.Skip("BUDDY_NAV_DATA_DIR is not set: the Dire Maul West floor grid is a local check")
	}
	grid, err := DebugFloorGridContext(context.Background(), dir, 429, Point{3.75, 834.25, -33}, 1.25, 0.5)
	if err != nil {
		t.Fatal(err)
	}
	low, high := float32(math.Inf(1)), float32(math.Inf(-1))
	for _, s := range grid {
		if !s.Known || math.Abs(float64(s.Mesh+32.5)) > 1.5 {
			continue
		}
		low, high = min(low, s.Physical), max(high, s.Physical)
	}
	if high-low < 1 {
		t.Fatalf("physical floor range %.2f..%.2f does not show the ~1.1 yd courtyard step", low, high)
	}
}
