package buddynav

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"testing"
)

func TestDestinationWithoutGroundKeepsMessageAndIgnoresStart(t *testing.T) {
	dest := destinationGroundError{"destination: ", errNoGroundPolygon}
	wrapped := fmt.Errorf("complete recovery corridor: %w", dest)
	if wrapped.Error() != "complete recovery corridor: destination: no nearby ground polygon" || !IsDestinationWithoutGround(wrapped) || !errors.Is(wrapped, errNoGroundPolygon) {
		t.Fatal(wrapped)
	}
	for _, err := range []error{
		fmt.Errorf("complete recovery corridor: %w", fmt.Errorf("start: %w", errNoGroundPolygon)),
		destinationGroundError{"destination: ", errOutsideGroundPolygon},
		errNoGroundPolygon,
		nil,
	} {
		if IsDestinationWithoutGround(err) {
			t.Fatal("not a destination ground failure", err)
		}
	}
}

// Dire Maul West courtyard: the sunken area west of the courtyard doorway has
// its floor about 20 yards below the doorway. A destination supplied at the
// doorway's height has no ground, and the reported layer is the actual floor.
func TestDireMaulWestSunkenFloorLayer(t *testing.T) {
	dir := os.Getenv("BUDDY_NAV_DIRE_MAUL_TEST_DATA_DIR")
	if dir == "" {
		t.Skip("set BUDDY_NAV_DIRE_MAUL_TEST_DATA_DIR to installed static navigation assets with map 429")
	}
	start := Point{44.5, 365.2, -3.55}
	wrong := Point{60, 430, -4}
	_, err := PlanLegProgressContext(context.Background(), dir, 429, start, wrong)
	if !IsDestinationWithoutGround(err) {
		t.Fatal("expected destination without ground", err)
	}
	layers, err := GroundLayersContext(context.Background(), dir, 429, start, wrong)
	if err != nil || len(layers) != 1 || math.Abs(float64(layers[0])+23.2) > 0.3 {
		t.Fatal(layers, err)
	}
	route, err := PlanLegProgressContext(context.Background(), dir, 429, start, Point{wrong.X, wrong.Y, layers[0]})
	if err != nil || len(route) < 2 {
		t.Fatal("reported floor is routable", len(route), err)
	}
}
