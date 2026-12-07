package modrt

import (
	"context"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

func TestPolicyRouteGuidanceSurvivesTypedReceipt(t *testing.T) {
	for _, guidance := range []string{"partial_corridor", "complete_corridor"} {
		t.Run(guidance, func(t *testing.T) {
			x := newInstanceEntryFixture(t)
			reached := guidance == "complete_corridor"
			x.handle = func(_ context.Context, method string, request, result proto.Message) error {
				if method != actionsv1.BuddyActions_PlanRouteLeg_FullMethodName {
					t.Fatalf("unexpected typed method %s", method)
				}
				r := request.(*actionsv1.PlanRouteLegRequest)
				reply := &actionsv1.RouteLeg{SessionId: r.SessionId, SelfGuid: r.SelfGuid, MapId: r.MapId,
					VisitId: 1, ServerPositionRevision: 7, GuidanceStatus: guidance, GoalReached: reached,
					PlannedPoints: []*actionsv1.RouteLegPoint{{X: 1, Y: 2, Z: 3}, {X: 1, Y: 3, Z: 3}}}
				wire, err := proto.Marshal(reply)
				if err != nil {
					return err
				}
				return proto.Unmarshal(wire, result)
			}
			receipt := x.step(t, instanceEntryAction("plan_route_leg"))
			result, _ := receipt.Payload["result"].(map[string]any)
			points, _ := result["plannedPoints"].([]any)
			// Proto3 false may be omitted from the JSON receipt. It must never
			// become true merely because useful partial geometry was returned.
			if receipt.Outcome != behavior.ActionConfirmed || result["guidanceStatus"] != guidance ||
				(result["goalReached"] == true) != reached || result["visitId"] != "1" || len(points) != 2 {
				t.Fatalf("typed route receipt lost guidance or inferred completion: %+v", receipt)
			}
		})
	}
}
