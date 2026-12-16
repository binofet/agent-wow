package buddyactions

import (
	"context"
	"strconv"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

// DMW 16 Dec 05:36: a realm self spline settled as an inferred own pose. The
// realm never echoes own movement, so the standing tank was never witnessed
// and every clear_area ended anchor_not_witnessed. A witness_pose press writes
// one zero-distance heartbeat at that pose; the encounter observation then
// reports the written pose, and the press reports its real outcome.
func TestWitnessPoseWritesOneHeartbeatAtTheInferredPose(t *testing.T) {
	for _, tc := range []string{"written", "moving", "not_dispatched", "invalid", "knockback_ack", "unknown_source", "spline_active", "passenger"} {
		t.Run(tc, func(t *testing.T) {
			s, f, _, ctx, _ := targetMovementFixture(t)
			f.world.Self.PositionInferred, f.world.Self.PositionInference = true, "realm_spline_destination"
			at := playerPosition(f.world.Self)
			r := &actionsv1.BodyMovementRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, VisitId: 1, SequenceId: 9, WitnessPose: true}
			switch tc {
			case "moving":
				f.world.Self.MovementFlags = 1
			case "not_dispatched":
				f.refuseSend = func(r *modv1.SendPacketRequest) error {
					return modcb.PacketNotDispatchedError("transport scope changed")
				}
			case "invalid":
				r.DurationMs = 100
			case "knockback_ack":
				f.world.Self.PositionInference = "knockback_ack"
			case "unknown_source":
				f.world.Self.PositionInference = ""
			case "spline_active":
				f.world.SelfMotionAuthority = &worldv1.OwnMotionAuthority{TransportScope: &modv1.TransportScope{SplineActive: true}}
			case "passenger":
				f.world.Self.MovementFlags = 0x200
			}
			before := len(f.packets)
			out, err := s.MoveBody(ctx, r)
			if tc == "invalid" {
				if status.Code(err) != codes.InvalidArgument || len(f.packets) != before {
					t.Fatalf("a witness press with a duration must be refused before any write: %v", err)
				}
				return
			}
			if (tc == "moving" || tc == "passenger" || tc == "spline_active") && status.Code(err) == codes.FailedPrecondition {
				// The ordinary admission refuses a body with incompatible flags.
				if len(f.packets) != before {
					t.Fatal("refused press wrote a packet")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			v := out.GetBodyMovement()
			switch tc {
			case "written":
				if v.GetPhase() != "witness_pose_written" || !v.GetTransportWritten() || len(f.packets) != before+1 ||
					f.packets[before].Opcode != opcode.MSGMoveHeartbeat {
					t.Fatalf("want one heartbeat written: %+v packets=%d", v, len(f.packets)-before)
				}
				info, _, err := movementinfo.DecodePrefix(f.packets[before].Payload[1+popcount(f.packets[before].Payload[0]):])
				if err != nil || info.X != at.x || info.Y != at.y || info.Z != at.z || info.Flags&0xff != 0 {
					t.Fatalf("heartbeat not at the standing pose: %+v err=%v", info, err)
				}
				obs, err := s.EncounterObservation(context.Background(), &emptypb.Empty{})
				if err != nil {
					t.Fatal(err)
				}
				me := obs.Players[strconv.FormatUint(s.selfGUID, 10)]
				if me == nil || me.PositionInferred || !me.PositionEstimated {
					t.Fatalf("encounter self pose still unwitnessed: %+v", me)
				}
			case "moving":
				if v.GetPhase() != "witness_pose_refused" || v.GetDetail() != "body_moving" || len(f.packets) != before {
					t.Fatalf("want a refused press for a moving body: %+v", v)
				}
			case "knockback_ack", "unknown_source", "spline_active", "passenger":
				want := map[string]string{"knockback_ack": "pose_not_realm_supplied:knockback_ack", "unknown_source": "pose_not_realm_supplied",
					"spline_active": "realm_spline_active", "passenger": "body_on_transport"}[tc]
				if v.GetPhase() != "witness_pose_refused" || v.GetDetail() != want || len(f.packets) != before || v.GetTransportWritten() {
					t.Fatalf("want refused %q with no packet: %+v packets=%d", want, v, len(f.packets)-before)
				}
			case "not_dispatched":
				if v.GetPhase() != "witness_pose_refused" || v.GetDetail() == "" || v.GetTransportWritten() {
					t.Fatalf("want a refused press with its reason: %+v", v)
				}
			}
		})
	}
}

func popcount(b byte) int {
	n := 0
	for ; b != 0; b &= b - 1 {
		n++
	}
	return n
}
