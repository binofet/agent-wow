package modrt

import (
	"context"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func relay(reply proto.Message, result proto.Message) error {
	wire, err := proto.Marshal(reply)
	if err != nil {
		return err
	}
	return proto.Unmarshal(wire, result)
}

// Lua's "explore" rung asks for random walkable steps on its own floor.
func TestPolicyWalkablePointsReturnsTypedPoints(t *testing.T) {
	x := newInstanceEntryFixture(t)
	x.handle = func(_ context.Context, method string, request, result proto.Message) error {
		if method != actionsv1.BuddyActions_WalkablePoints_FullMethodName {
			t.Fatalf("unexpected typed method %s", method)
		}
		r := request.(*actionsv1.WalkablePointsRequest)
		if r.MinRadius != 5 || r.MaxRadius != 15 || r.Count != 3 || r.Seed != 18446744073709551615 || r.FloorBand != 0 {
			t.Fatalf("bounds lost in transit: %+v", r)
		}
		return relay(&actionsv1.WalkablePointsResponse{SessionId: r.SessionId, SelfGuid: r.SelfGuid, MapId: r.MapId, VisitId: 1,
			Start: &actionsv1.RouteLegPoint{X: 1, Y: 2, Z: 3}, Points: []*actionsv1.RouteLegPoint{{X: 9, Y: 2, Z: 3.25}}}, result)
	}
	a := instanceEntryAction("walkable_points")
	a["mapId"], a["minRadius"], a["maxRadius"], a["count"], a["seed"] = float64(0), float64(5), float64(15), float64(3), "18446744073709551615"
	receipt := x.step(t, a)
	result, _ := receipt.Payload["result"].(map[string]any)
	points, _ := result["points"].([]any)
	first, _ := points[0].(map[string]any)
	if receipt.Outcome != behavior.ActionConfirmed || len(points) != 1 || first["z"] != 3.25 {
		t.Fatalf("typed walkable receipt lost its points: %+v", receipt)
	}
}

func TestPolicyNearestWalkableReturnsTypedColumns(t *testing.T) {
	x := newInstanceEntryFixture(t)
	x.handle = func(_ context.Context, method string, request, result proto.Message) error {
		if method != actionsv1.BuddyActions_NearestWalkable_FullMethodName {
			t.Fatalf("unexpected typed method %s", method)
		}
		r := request.(*actionsv1.NearestWalkableRequest)
		if len(r.Points) != 1 || r.Radius != 8 || r.FloorBand != 2 {
			t.Fatalf("request lost in transit: %+v", r)
		}
		return relay(&actionsv1.NearestWalkableResponse{SessionId: r.SessionId, SelfGuid: r.SelfGuid, MapId: r.MapId, VisitId: 1,
			Columns: []*actionsv1.NearestWalkableColumn{{Point: r.Points[0], Nearest: &actionsv1.RouteLegPoint{X: 4, Y: 5, Z: -3.5}, Distance: 1.5}}}, result)
	}
	a := instanceEntryAction("nearest_walkable")
	a["mapId"], a["radius"], a["floorBand"] = float64(0), float64(8), float64(2)
	a["points"] = []any{map[string]any{"x": float64(4), "y": float64(6), "z": float64(-3)}}
	receipt := x.step(t, a)
	result, _ := receipt.Payload["result"].(map[string]any)
	columns, _ := result["columns"].([]any)
	first, _ := columns[0].(map[string]any)
	nearest, _ := first["nearest"].(map[string]any)
	if receipt.Outcome != behavior.ActionConfirmed || nearest["z"] != -3.5 || first["distance"] != 1.5 {
		t.Fatalf("typed nearest walkable receipt lost its column: %+v", receipt)
	}
}

func TestPolicyWalkableRefusesMalformedBounds(t *testing.T) {
	x := newInstanceEntryFixture(t)
	walk := func(k string, v any) map[string]any {
		a := instanceEntryAction("walkable_points")
		a["mapId"], a["maxRadius"] = float64(0), float64(10)
		if k != "" {
			a[k] = v
		}
		return a
	}
	noMax := walk("", nil)
	delete(noMax, "maxRadius")
	near := instanceEntryAction("nearest_walkable")
	near["mapId"] = float64(0)
	for name, a := range map[string]map[string]any{
		"no max":         noMax,
		"far":            walk("maxRadius", float64(61)),
		"wide band":      walk("floorBand", float64(11)),
		"count fraction": walk("count", float64(1.5)),
		"count many":     walk("count", float64(17)),
		"numeric seed":   walk("seed", float64(3)),
		"extra":          walk("speed", float64(1)),
		"near no points": near,
	} {
		if _, err := x.p.resolveKnownSpell(a); status.Code(err) != codes.InvalidArgument || len(x.calls) != 0 {
			t.Fatalf("%s: malformed request reached the module: %v", name, err)
		}
	}
}
