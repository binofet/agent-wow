package buddyactions

import (
	"context"
	"encoding/binary"
	"math"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/buddynav"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// A backpedal step travels along its bearing while the body keeps facing the
// opposite way (toward what it backs away from), at the observed run-back rate,
// with MSG_MOVE_START_BACKWARD and MOVEMENTFLAG_BACKWARD instead of forward.
func TestBodyBackpedalFacesAwayFromTravelAtRunBackRate(t *testing.T) {
	s, f, _, ctx, advance := targetMovementFixture(t)
	f.world.Self.MovementRates = []*worldv1.MovementRateObservation{{MoveType: 1, Rate: 7}, {MoveType: 2, Rate: 4.5}}
	var plannedSpeed, plannedBearing float64
	s.bodyMotionPlan = func(_ context.Context, _ string, _ uint32, start buddynav.Point, bearing, speed float64, d time.Duration, _ bool) ([]buddynav.BodyMotionSample, error) {
		plannedSpeed, plannedBearing = speed, bearing
		end := start
		end.X += float32(math.Cos(bearing) * speed * d.Seconds())
		end.Y += float32(math.Sin(bearing) * speed * d.Seconds())
		return []buddynav.BodyMotionSample{{Point: start}, {At: d, Point: end}}, nil
	}
	s.bodyMotionWait = func(_ context.Context, d time.Duration) error { advance(d); return nil }
	facing := float64(s.pos.o)

	r := &actionsv1.BodyMovementRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, VisitId: 1, SequenceId: 11,
		DurationMs: 400, BearingRadians: math.Pi, Landing: "backpedal"}
	out, err := s.MoveBody(ctx, r)
	if err != nil || out.BodyMovement.Phase != "body_input_written" {
		t.Fatal("backpedal step not written", out, err)
	}
	if plannedSpeed != 4.5 {
		t.Fatal("backpedal must use the observed run-back rate, planned", plannedSpeed)
	}
	if d := math.Abs(math.Remainder(plannedBearing-(facing+math.Pi), 2*math.Pi)); d > 1e-6 {
		t.Fatal("travel bearing is not behind the body", plannedBearing, facing)
	}
	if countPackets(f, opcode.MSGMoveStartBackward) != 1 || countPackets(f, opcode.MSGMoveStartForward) != 0 {
		t.Fatal("backpedal must start backward, not forward", f.packets)
	}
	n := len(packedGUID(s.selfGUID))
	for _, p := range f.packets {
		if p.Opcode == opcode.MSGMoveStartBackward {
			flags := binary.LittleEndian.Uint32(p.Payload[n:])
			if flags&0x2 == 0 || flags&0x1 != 0 {
				t.Fatalf("start packet flags %#x lack BACKWARD or keep FORWARD", flags)
			}
		}
		if p.Opcode == opcode.MSGMoveSetFacing || p.Opcode == opcode.MSGMoveStartBackward || p.Opcode == opcode.MSGMoveStop {
			o := float64(math.Float32frombits(binary.LittleEndian.Uint32(p.Payload[n+22:])))
			if d := math.Abs(math.Remainder(o-facing, 2*math.Pi)); d > 1e-4 {
				t.Fatal("backpedal turned the body away from its original facing", p.Opcode, o, facing)
			}
		}
	}
	if countPackets(f, opcode.MSGMoveStop) != 1 {
		t.Fatal("a finite backpedal step owes exactly one STOP", f.packets)
	}

	jump := &actionsv1.BodyMovementRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, VisitId: 1, SequenceId: 12, Jump: true, Landing: "backpedal"}
	if _, err := s.MoveBody(ctx, jump); status.Code(err) != codes.InvalidArgument {
		t.Fatal("backpedal jump must be refused", err)
	}
}

// Without an observed run-back rate the step is refused before any write.
func TestBodyBackpedalRequiresObservedRunBackRate(t *testing.T) {
	s, f, _, ctx, _ := targetMovementFixture(t)
	f.world.Self.MovementRates = []*worldv1.MovementRateObservation{{MoveType: 1, Rate: 7}}
	r := &actionsv1.BodyMovementRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, VisitId: 1, SequenceId: 13,
		DurationMs: 300, BearingRadians: math.Pi, Landing: "backpedal"}
	if _, err := s.MoveBody(ctx, r); status.Code(err) != codes.FailedPrecondition || len(f.packets) != 0 {
		t.Fatal("backpedal without an observed run-back rate wrote or was admitted", err, f.packets)
	}
}
