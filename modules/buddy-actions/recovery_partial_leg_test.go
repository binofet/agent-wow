package buddyactions

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/buddynav"
)

func TestRecoveryLegFallsBackToProgressingPartialLeg(t *testing.T) {
	from, goal := position{x: 0}, position{x: 900}
	exhausted := func(context.Context, string, uint32, buddynav.Point, buddynav.Point, float64) ([]buddynav.Point, error) {
		return nil, errors.New("complete recovery corridor: navigation path unavailable (nodes=138/512)")
	}
	leg := func(endX float32) recoveryLegPlanner {
		return func(_ context.Context, _ string, _ uint32, a, _ buddynav.Point, _ float64) ([]buddynav.Point, error) {
			return []buddynav.Point{a, {X: endX}}, &buddynav.PartialGuidance{}
		}
	}
	path, err := recoveryLegWithProgress(context.Background(), exhausted, leg(150), "", 1, from, goal, 35)
	if err != nil || len(path) != 2 || path[1].x != 150 {
		t.Fatal("progressing partial leg not used", path, err)
	}
	// A dead end that does not get meaningfully closer keeps the original
	// refusal, so Lua sees route_unavailable instead of an endless loop.
	for _, end := range []float32{3, -40} {
		if path, err = recoveryLegWithProgress(context.Background(), exhausted, leg(end), "", 1, from, goal, 35); err == nil || path != nil ||
			!strings.Contains(err.Error(), "complete recovery corridor") || !strings.Contains(err.Error(), "no progress") {
			t.Fatal("non-progressing partial leg accepted", end, path, err)
		}
	}
	failed := func(context.Context, string, uint32, buddynav.Point, buddynav.Point, float64) ([]buddynav.Point, error) {
		return nil, errors.New("no verified recovery leg")
	}
	if _, err = recoveryLegWithProgress(context.Background(), exhausted, failed, "", 1, from, goal, 35); err == nil || !strings.Contains(err.Error(), "partial leg: no verified recovery leg") {
		t.Fatal("partial failure lost", err)
	}
	// A complete corridor is used as before without consulting the fallback.
	complete := func(_ context.Context, _ string, _ uint32, a, _ buddynav.Point, _ float64) ([]buddynav.Point, error) {
		return []buddynav.Point{a, {X: 10}}, nil
	}
	if path, err = recoveryLegWithProgress(context.Background(), complete, nil, "", 1, from, goal, 35); err != nil || path[1].x != 10 {
		t.Fatal(path, err)
	}
	// A cancelled call never substitutes a partial leg.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = recoveryLegWithProgress(ctx, exhausted, leg(150), "", 1, from, goal, 35); err == nil {
		t.Fatal("cancelled planning returned movement")
	}
}
