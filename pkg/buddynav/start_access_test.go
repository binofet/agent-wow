package buddynav

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
)

func TestStartOffGroundClassifiesOnlyTheStart(t *testing.T) {
	start := fmt.Errorf("complete recovery corridor: %w", fmt.Errorf("start: %w", errOutsideGroundPolygon))
	noPoly := fmt.Errorf("complete recovery corridor: %w", fmt.Errorf("start: %w", errNoGroundPolygon))
	dest := fmt.Errorf("complete recovery corridor: %w", destinationGroundError{"destination: ", errOutsideGroundPolygon})
	if !startOffGround(start) || !startOffGround(noPoly) {
		t.Fatal("start ground refusal not recognized")
	}
	if startOffGround(dest) || startOffGround(errors.New("navigation polygon path is partial")) || startOffGround(nil) {
		t.Fatal("a destination or unrelated refusal must never take the start-access path")
	}
}

// Live DMW 17 Dec 01:52-02:03: the tank stood at (90.4,432.4,-4.4), 0.46 yd
// outside the ground polygon edge, and every route read from there failed with
// "complete recovery corridor: start: sample is outside ground polygon".
// Needs copied DMW (map 429) client navigation assets.
func TestRouteLegStartsWithWalkedConnectorOffPolygonDMW(t *testing.T) {
	dir := os.Getenv("BUDDY_NAV_DMW_TEST_DATA_DIR")
	if dir == "" {
		t.Skip("set BUDDY_NAV_DMW_TEST_DATA_DIR to copied client navigation assets with map 429")
	}
	tank, regroup := Point{90.4, 432.4, -4.4}, Point{75, 510, -4}
	report := &RouteReport{}
	path, err := PlanLegContext(WithRouteReport(context.Background(), report), dir, 429, tank, regroup)
	if err != nil {
		t.Fatal("off-polygon start still refused", err)
	}
	if path[0] != tank || len(report.Fallbacks) != 1 || report.Fallbacks[0].Kind != FallbackStartAccess {
		t.Fatal("route must start at the true pose and report the walked connector", path[:2], report.Fallbacks)
	}
	if d := horizontalDistance(tank, report.Fallbacks[0].At); d > StartAccessMaxDistance || d < .3 {
		t.Fatal("connector end outside the bounded access distance", d)
	}
	if report.Refused == "" {
		t.Fatal("report must name the start refusal the connector replaced")
	}
	// A verified-only plan keeps the original refusal.
	if _, err := PlanLegContext(WithVerifiedRouteOnly(context.Background()), dir, 429, tank, regroup); !startOffGround(err) {
		t.Fatal("verified-only plan took the start-access fallback", err)
	}
	// Beyond the bound the start is refused exactly as before, unreported.
	far := Point{88.9, 432.45, -4.4}
	report = &RouteReport{}
	if _, err := PlanLegContext(WithRouteReport(context.Background(), report), dir, 429, far, regroup); err == nil || !startOffGround(err) || len(report.Fallbacks) != 0 {
		t.Fatal("a start beyond the access bound must keep its refusal", err, report.Fallbacks)
	}
	// An off-polygon destination is never snapped by this path.
	report = &RouteReport{}
	if _, err := PlanLegContext(WithRouteReport(context.Background(), report), dir, 429, Point{92.2, 431.7, -4.4}, tank); err == nil || len(report.Fallbacks) != 0 {
		t.Fatal("an off-polygon destination took the start-access path", err, report.Fallbacks)
	}
}
