package buddyactions

import (
	"context"
	"testing"
	"time"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

type explicitStopWriter struct {
	sessionAPI
	attempts []*modv1.SendPacketRequest
	refusal  error
	refusals int // 0: refuse every attempt; n: refuse only the first n
}

func (w *explicitStopWriter) SendPacket(ctx context.Context, r *modv1.SendPacketRequest, options ...grpc.CallOption) (*emptypb.Empty, error) {
	w.attempts = append(w.attempts, proto.Clone(r).(*modv1.SendPacketRequest))
	if w.refusal != nil && (w.refusals == 0 || len(w.attempts) <= w.refusals) {
		return nil, w.refusal
	}
	return w.sessionAPI.SendPacket(ctx, r, options...)
}

func TestExplicitTargetStopReconcilesOldUnknownWithoutReplayingIt(t *testing.T) {
	for _, outcome := range []string{"written", "written_self_target", "physical_scope_refused", "physical_scope_refused_once", "write_unknown"} {
		t.Run(outcome, func(t *testing.T) {
			s, f, request, ctx, _ := targetMovementFixture(t)
			s.state.Following, s.state.Assisting = true, true
			s.followUntil, s.assistUntil = s.now().Add(time.Minute), s.now().Add(time.Minute)
			s.followRevision = 17
			if _, err := s.ApproachTarget(ctx, request); err != nil {
				t.Fatal(err)
			}
			// Enter a real earlier movement RPC and retain its ambiguous STOP
			// result. A second intentional STOP must not replay that operation.
			request.Stop = true
			f.failSend, f.failSendOpcode = true, opcode.MSGMoveStop
			original, err := s.ApproachTarget(ctx, request)
			if err != nil || !original.GetMotionUnconfirmed() || !original.GetLastTransportFailure().GetOutcomeUnknown() {
				t.Fatal("fixture did not retain the original unknown STOP", original, err)
			}
			preserved := proto.Clone(original)
			beforePackets, beforeWrites := len(f.packets), s.state.TransportWrites
			beforeFailure := original.LastTransportFailure.Sequence
			writer := &explicitStopWriter{sessionAPI: s.session}
			s.session = writer
			f.failSend = outcome == "write_unknown"
			if outcome == "written_self_target" {
				// Coordinate travel has no enemy target. The existing STOP DTO
				// can identify this own body without inventing an observed NPC.
				request.TargetGuid, request.RangeYards = s.selfGUID, 0
				f.world.RequestedCreature = nil
			}
			// A STOP positively refused unsent is pressed again against the
			// current scope (three more times at most); it is never left as a
			// standing "unconfirmed" body that refuses all later movement.
			wantAttempts := 1
			if outcome == "physical_scope_refused" {
				wantAttempts = 4
			}
			if outcome == "physical_scope_refused_once" {
				wantAttempts, writer.refusals = 2, 1
			}
			if outcome == "physical_scope_refused" || outcome == "physical_scope_refused_once" {
				writer.refusal = modcb.PacketNotDispatchedError("ground STOP transport scope is absent or no longer current")
			}
			current, err := s.ApproachTarget(ctx, request)
			if err != nil || len(writer.attempts) != wantAttempts {
				t.Fatal("fresh STOP was blocked before its physical writer", current, err, len(writer.attempts))
			}
			packet := writer.attempts[0]
			guid, n, decodeErr := readGUID(packet.Payload)
			info, consumed, infoErr := movementinfo.DecodePrefix(packet.Payload[n:])
			if packet.Opcode != opcode.MSGMoveStop || decodeErr != nil || guid != s.selfGUID || infoErr != nil || consumed != len(packet.Payload)-n || info.Flags&0xff != 0 || !info.AllFinite() {
				t.Fatal("fresh request was not exactly one stationary own STOP", packet.Opcode, decodeErr, infoErr)
			}
			if !proto.Equal(original, preserved) || !current.Following || !current.Assisting || s.followRevision != 17 {
				t.Fatal("new STOP rewrote the original receipt or standing intent", current)
			}
			if outcome == "physical_scope_refused_once" {
				if current.MotionUnconfirmed || current.Moving || !current.TargetMovement.Ready || current.TargetMovement.Phase != "stopped" || len(f.packets) != beforePackets+1 {
					t.Fatal("a STOP refused once unsent was not pressed again and settled", current)
				}
			} else if outcome == "written" || outcome == "written_self_target" {
				if current.MotionUnconfirmed || current.Moving || !current.TargetMovement.Ready || current.TargetMovement.Phase != "stopped" || len(f.packets) != beforePackets+1 || current.TransportWrites != beforeWrites+1 {
					t.Fatal("actual new STOP did not settle physical motion", current)
				}
			} else {
				failure := current.LastTransportFailure
				if !current.MotionUnconfirmed || current.TargetMovement.Ready || current.TargetMovement.Phase != "movement_stop_unconfirmed" || failure.Sequence != beforeFailure+uint64(wantAttempts) || failure.OutcomeUnknown != (outcome == "write_unknown") || current.TransportWrites != beforeWrites {
					t.Fatal("refused/unknown new STOP was reported as settled", current)
				}
				if outcome == "physical_scope_refused" && len(f.packets) != beforePackets {
					t.Fatal("physical refusal reached the simulated socket")
				}
			}
			// Reading status cannot retry either the original or the new write.
			if _, err := s.Status(ctx, &emptypb.Empty{}); err != nil || len(writer.attempts) != wantAttempts {
				t.Fatal("status retried a movement operation", err, len(writer.attempts))
			}
		})
	}
}

func TestExplicitTargetStopDoesNotAdmitOrdinaryOrForeignMotion(t *testing.T) {
	for _, mode := range []string{"ordinary_approach", "wrong_session", "wrong_visit", "control_lost", "control_restoring", "position_absent"} {
		t.Run(mode, func(t *testing.T) {
			s, f, request, ctx, _ := targetMovementFixture(t)
			s.refreshPositionLocked(f.world)
			s.state.MotionUnconfirmed = true
			request.Stop = true
			switch mode {
			case "ordinary_approach":
				request.Stop = false
			case "wrong_session":
				request.SessionId = "other-body"
			case "wrong_visit":
				request.VisitId++
			case "control_lost":
				s.clientControlLost = true
			case "control_restoring":
				s.clientControlRestoring = true
			case "position_absent":
				f.world.Self.PositionKnown = false
			}
			writer := &explicitStopWriter{sessionAPI: s.session}
			s.session = writer
			_, err := s.ApproachTarget(ctx, request)
			if status.Code(err) != codes.FailedPrecondition || len(writer.attempts) != 0 || !s.state.MotionUnconfirmed {
				t.Fatal("explicit STOP exemption admitted ordinary/foreign motion", mode, err, len(writer.attempts))
			}
		})
	}
}
