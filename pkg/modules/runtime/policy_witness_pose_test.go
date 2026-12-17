package modrt

import (
	"context"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// A Lua witness_pose press reaches move_body as a zero-distance input. Its
// heartbeat is admitted as the press's own packet, a written press settles as
// transport written and a refused one as a known non-dispatch with its reason.
func TestPolicyWitnessPosePressMapsAndReportsItsRealOutcome(t *testing.T) {
	for _, tc := range []string{"written", "refused"} {
		t.Run(tc, func(t *testing.T) {
			x := newInstanceEntryFixture(t)
			x.handle = func(ctx context.Context, method string, request, result proto.Message) error {
				r := request.ProtoReflect()
				get := func(name string) protoreflect.Value {
					return r.Get(r.Descriptor().Fields().ByName(protoreflect.Name(name)))
				}
				if method != actionsv1.BuddyActions_MoveBody_FullMethodName || !get("witness_pose").Bool() || get("duration_ms").Uint() != 0 ||
					get("bearing_radians").Float() != 0 || get("jump").Bool() {
					t.Fatalf("not a zero-distance witness press: %s %v", method, r)
				}
				state := &actionsv1.BodyMovementState{VisitId: 1, SequenceId: 17, Phase: "witness_pose_refused", Detail: "body_moving"}
				if tc == "written" {
					w := x.m.modulePacketWriter(friendlyEncounterSession, actionsModule)
					if err := w(instanceEntryIncoming(ctx), opcode.MSGMoveHeartbeat, policyMovementPacket(22)); err != nil {
						t.Fatal("own heartbeat refused", err)
					}
					state = &actionsv1.BodyMovementState{VisitId: 1, SequenceId: 17, Phase: "witness_pose_written", TransportWritten: true, PositionEstimated: true}
				}
				proto.Merge(result, &actionsv1.State{BodyMovement: state})
				return nil
			}
			action := policyBodyIdleAction()
			delete(action, "bearingRadians")
			delete(action, "durationMs")
			action["witnessPose"] = true
			receipt := x.step(t, action)
			switch tc {
			case "written":
				if receipt.Outcome != behavior.ActionSettledUnverified || receipt.Payload["phase"] != "witness_pose_written" || receipt.Payload["transport_written"] != true {
					t.Fatalf("written press: %+v", receipt)
				}
			case "refused":
				if receipt.Outcome != behavior.ActionNotDispatched || receipt.Payload["phase"] != "witness_pose_refused" || receipt.Payload["detail"] != "body_moving" {
					t.Fatalf("refused press: %+v", receipt)
				}
			}
		})
	}
	for _, bad := range []map[string]any{{"durationMs": float64(100)}, {"jump": true}, {"bearingRadians": float64(.5)}, {"landing": "ground_or_water"}, {"witnessPose": "yes"}} {
		x := newInstanceEntryFixture(t)
		action := policyBodyIdleAction()
		delete(action, "bearingRadians")
		delete(action, "durationMs")
		action["witnessPose"] = true
		for k, v := range bad {
			action[k] = v
		}
		if _, err := x.p.resolveBodyMovement(action); err == nil {
			t.Fatal("witness press accepted with", bad)
		}
	}
}
