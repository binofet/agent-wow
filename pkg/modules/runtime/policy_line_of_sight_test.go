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

func lineOfSightAction(pairs ...any) map[string]any {
	a := instanceEntryAction("line_of_sight")
	a["mapId"] = float64(0)
	a["pairs"] = pairs
	return a
}

func sightEnd(x, y, z float64) map[string]any { return map[string]any{"x": x, "y": y, "z": z} }

func TestPolicyLineOfSightReturnsTypedResults(t *testing.T) {
	x := newInstanceEntryFixture(t)
	x.handle = func(_ context.Context, method string, request, result proto.Message) error {
		if method != actionsv1.BuddyActions_LineOfSight_FullMethodName {
			t.Fatalf("unexpected typed method %s", method)
		}
		r := request.(*actionsv1.LineOfSightRequest)
		if len(r.Pairs) != 2 || r.Pairs[0].From.X != 1 || r.Pairs[1].To.Z != 6 {
			t.Fatalf("pairs lost in transit: %+v", r)
		}
		reply := &actionsv1.LineOfSightResponse{SessionId: r.SessionId, SelfGuid: r.SelfGuid, MapId: r.MapId, VisitId: 1,
			Results: []*actionsv1.SightResult{{Pair: r.Pairs[0], Clear: true}, {Pair: r.Pairs[1]}}}
		wire, err := proto.Marshal(reply)
		if err != nil {
			return err
		}
		return proto.Unmarshal(wire, result)
	}
	receipt := x.step(t, lineOfSightAction(
		map[string]any{"from": sightEnd(1, 2, 3), "to": sightEnd(4, 5, 6)},
		map[string]any{"from": sightEnd(1, 2, 3), "to": sightEnd(4, 5, 6)}))
	result, _ := receipt.Payload["result"].(map[string]any)
	results, _ := result["results"].([]any)
	first, _ := results[0].(map[string]any)
	if receipt.Outcome != behavior.ActionConfirmed || len(results) != 2 || first["clear"] != true {
		t.Fatalf("typed line of sight receipt lost its results: %+v", receipt)
	}
}

func TestPolicyLineOfSightRefusesMalformedPairs(t *testing.T) {
	x := newInstanceEntryFixture(t)
	for name, a := range map[string]map[string]any{
		"none":  lineOfSightAction(),
		"half":  lineOfSightAction(map[string]any{"from": sightEnd(1, 2, 3)}),
		"extra": lineOfSightAction(map[string]any{"from": sightEnd(1, 2, 3), "to": sightEnd(4, 5, 6), "via": sightEnd(0, 0, 0)}),
		"text":  lineOfSightAction(map[string]any{"from": map[string]any{"x": "1", "y": 2.0, "z": 3.0}, "to": sightEnd(4, 5, 6)}),
	} {
		if _, err := x.p.resolveKnownSpell(a); status.Code(err) != codes.InvalidArgument || len(x.calls) != 0 {
			t.Fatalf("%s: malformed pairs reached the module: %v", name, err)
		}
	}
}
