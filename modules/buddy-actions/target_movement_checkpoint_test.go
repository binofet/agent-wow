package buddyactions

import (
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// A decision can arrive between actual movement checkpoints. That successful
// RPC observes the existing stride; it neither writes nor loses transport.
func TestTargetMovementBetweenCheckpointsReturnsKnownOngoingWithoutWrite(t *testing.T) {
	s, f, r, ctx, advance := targetMovementFixture(t)
	first, err := s.ApproachTarget(ctx, r)
	if err != nil || !first.Moving || first.MotionUnconfirmed || first.TargetMovement.Phase != "approaching" ||
		len(f.packets) != 1 || f.packets[0].Opcode != opcode.MSGMoveStartForward {
		t.Fatalf("first real stride: state=%v err=%v packets=%v", first, err, f.packets)
	}
	advance(50 * time.Millisecond)
	wait, err := s.ApproachTarget(ctx, r)
	if err != nil || !wait.Moving || wait.MotionUnconfirmed || wait.TargetMovement.Phase != "approaching" ||
		wait.TargetMovement.Ready || len(f.packets) != 1 {
		t.Fatalf("checkpoint wait invented a write or uncertainty: state=%v err=%v packets=%v", wait, err, f.packets)
	}
	advance(150 * time.Millisecond)
	next, err := s.ApproachTarget(ctx, r)
	if err != nil || !next.Moving || next.MotionUnconfirmed || len(f.packets) != 2 ||
		f.packets[1].Opcode != opcode.MSGMoveHeartbeat || s.pos.x <= 0 {
		t.Fatalf("next legitimate stride did not progress: state=%v err=%v packets=%v", next, err, f.packets)
	}
}
