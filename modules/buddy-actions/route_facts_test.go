package buddyactions

import (
	"context"
	"strings"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/buddynav"
)

// The Dire Maul West courtyard step (map 429, 2026-12-13): the planner now
// returns a route across the 1.11 yd rise and reports the fallback. The
// controller must accept that leg and carry the fact to NavReason. Since the
// one walking rule (routeWalkLip 1.2 yd) the strict check accepts this step
// too; a 1.5 yd lip is what still needs the reported fallback.
func TestAdjustedRouteLegIsAcceptedAndReported(t *testing.T) {
	start, goal := position{x: 0.6, y: 834.3, z: -33.0618}, position{x: 8, y: 834.3, z: -31.9496}
	path := []position{start, {x: 2, y: 834.3, z: -33.0618}, {x: 3.55, y: 834.3, z: -33.0618},
		{x: 3.61, y: 834.3, z: -31.9496}, {x: 5.5, y: 834.3, z: -31.9496}, {x: 7, y: 834.3, z: -31.9496}, goal}
	if _, ok := validRouteLeg(path, start, goal); !ok {
		t.Fatal("the strict check refused the 1.11 yd courtyard step under the 1.2 yd lip")
	}
	lip := append([]position{}, path...)
	for i := 3; i < len(lip); i++ {
		lip[i].z += 0.39 // a 1.5 yd lip from the same floor
	}
	if _, ok := validRouteLeg(lip, start, lip[len(lip)-1]); ok {
		t.Fatal("fixture does not contain a refused 1.5 yd lip")
	}
	if length, ok := validRouteLeg(lip, start, lip[len(lip)-1], true); !ok || length < 7 {
		t.Fatal("a leg with a reported fallback was rejected by the controller", length)
	}
	// A fall is never accepted, reported fallback or not.
	fall := append([]position{}, path...)
	fall[len(fall)-1].z -= 20
	if _, ok := validRouteLeg(fall, start, fall[len(fall)-1], true); ok {
		t.Fatal("a 20 yd fall passed the controller")
	}

	ctx, facts := withRouteFacts(context.Background())
	if facts.adjusted() || facts.label("client_navmesh_route_verified") != "client_navmesh_route_verified" {
		t.Fatal("a verified route must keep its ordinary reason")
	}
	_, err := planWithRouteFacts(ctx, func(ctx context.Context) ([]buddynav.Point, error) {
		report := ctx.Value(reportProbe{})
		_ = report
		return nil, context.Canceled
	})
	if err == nil || facts.adjusted() {
		t.Fatal("a failed plan must not report fallbacks")
	}
	var none *routeFacts
	if none.adjusted() || none.label("x") != "x" {
		t.Fatal("absent collector")
	}
	facts.rows = []string{"hop at 3.61,834.40,-33.06: rise 1.12 yd"}
	facts.refused = "physical ground has an unsupported vertical ledge at 3.6063,834.3969 (floor -33.0618 -> -31.9437)"
	label := facts.label("client_navmesh_route_verified")
	if !strings.HasPrefix(label, "client_navmesh_route_adjusted: hop at 3.61,834.40,-33.06") ||
		!strings.Contains(label, "verification refused: physical ground has an unsupported vertical ledge") || len(label) > 480 {
		t.Fatal(label)
	}
}

type reportProbe struct{}
