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

func groundLayersAction(points ...map[string]any) map[string]any {
	a := instanceEntryAction("ground_layers")
	a["mapId"] = float64(0)
	list := make([]any, len(points))
	for i, p := range points {
		list[i] = p
	}
	a["points"] = list
	return a
}

func TestPolicyGroundLayersReturnsTypedColumns(t *testing.T) {
	x := newInstanceEntryFixture(t)
	x.handle = func(_ context.Context, method string, request, result proto.Message) error {
		if method != actionsv1.BuddyActions_GroundLayers_FullMethodName {
			t.Fatalf("unexpected typed method %s", method)
		}
		r := request.(*actionsv1.GroundLayersRequest)
		if len(r.Points) != 2 || r.Points[0].X != 1 || r.Points[1].Z != 6 {
			t.Fatalf("points lost in transit: %+v", r)
		}
		reply := &actionsv1.GroundLayersResponse{SessionId: r.SessionId, SelfGuid: r.SelfGuid, MapId: r.MapId, VisitId: 1,
			Columns: []*actionsv1.GroundLayerColumn{{Point: r.Points[0], Heights: []float32{-3.5, 28.25}}, {Point: r.Points[1], Error: "outside"}}}
		wire, err := proto.Marshal(reply)
		if err != nil {
			return err
		}
		return proto.Unmarshal(wire, result)
	}
	receipt := x.step(t, groundLayersAction(map[string]any{"x": float64(1), "y": float64(2), "z": float64(3)},
		map[string]any{"x": float64(4), "y": float64(5), "z": float64(6)}))
	result, _ := receipt.Payload["result"].(map[string]any)
	columns, _ := result["columns"].([]any)
	first, _ := columns[0].(map[string]any)
	heights, _ := first["heights"].([]any)
	if receipt.Outcome != behavior.ActionConfirmed || len(columns) != 2 || len(heights) != 2 || heights[1] != 28.25 {
		t.Fatalf("typed ground layer receipt lost its columns: %+v", receipt)
	}
}

func TestPolicyGroundLayersRefusesMalformedPoints(t *testing.T) {
	x := newInstanceEntryFixture(t)
	for name, a := range map[string]map[string]any{
		"none":  groundLayersAction(),
		"extra": groundLayersAction(map[string]any{"x": float64(1), "y": float64(2), "z": float64(3), "w": float64(4)}),
		"text":  groundLayersAction(map[string]any{"x": "1", "y": float64(2), "z": float64(3)}),
		"many": func() map[string]any {
			list := make([]map[string]any, 33)
			for i := range list {
				list[i] = map[string]any{"x": float64(i), "y": float64(0), "z": float64(0)}
			}
			return groundLayersAction(list...)
		}(),
	} {
		if _, err := x.p.resolveKnownSpell(a); status.Code(err) != codes.InvalidArgument || len(x.calls) != 0 {
			t.Fatalf("%s: malformed points reached the module: %v", name, err)
		}
	}
}
