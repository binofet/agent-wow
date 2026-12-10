package buddyactions

import (
	"context"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// A Lua approach without a movement owner leaves forward input running for its
// next decision. When that decision presses a spell instead, the native tick
// must end the stride inside the measured ground horizon (a later knockback
// order then has a stationary, ACKable origin) and leave the next step to Lua.
func TestOwnerlessTargetApproachExpiresNativelyWithoutNewRouteStep(t *testing.T) {
	s, f, r, ctx, advance := targetMovementFixture(t)
	if s.movementOwner.token != "" {
		t.Fatal("fixture unexpectedly owns movement")
	}
	st, err := s.ApproachTarget(ctx, r)
	if err != nil || !st.Moving || countPackets(f, opcode.MSGMoveStartForward) != 1 {
		t.Fatalf("approach did not start: %v %v", st, err)
	}
	start := s.pos
	advance(200 * time.Millisecond)
	s.Tick(context.Background())
	if !s.state.Moving || countPackets(f, opcode.MSGMoveStop) != 0 {
		t.Fatal("stride stopped before its expiry")
	}
	advance(250 * time.Millisecond)
	s.Tick(context.Background())
	if s.state.Moving || countPackets(f, opcode.MSGMoveStop) != 1 || s.state.MotionUnconfirmed {
		t.Fatalf("open stride was not stopped natively: moving=%v stops=%d unconfirmed=%v", s.state.Moving, countPackets(f, opcode.MSGMoveStop), s.state.MotionUnconfirmed)
	}
	if s.pos.x <= start.x || distance(start, s.pos) > float64(observedRunSpeed(s.lastWorld.GetSelf()))*.45+.01 {
		t.Fatalf("STOP not on the measured segment: from %+v to %+v", start, s.pos)
	}
	if countPackets(f, opcode.MSGMoveHeartbeat) != 0 || countPackets(f, opcode.MSGMoveStartForward) != 1 {
		t.Fatal("native expiry authored a new route step")
	}
	// The next Lua decision continues the same target from the stopped pose.
	for range 5 {
		advance(200 * time.Millisecond)
		if st, err = s.ApproachTarget(ctx, r); err != nil {
			t.Fatal(err)
		}
		if st.Moving {
			break
		}
	}
	if !st.Moving || countPackets(f, opcode.MSGMoveStartForward) != 2 {
		t.Fatalf("Lua could not resume: %v", st)
	}
}

// A Lua call that continues within the expiry keeps one continuous stride.
func TestOwnerlessTargetApproachContinuedByLuaIsNotStopped(t *testing.T) {
	s, f, r, ctx, advance := targetMovementFixture(t)
	if _, err := s.ApproachTarget(ctx, r); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		advance(200 * time.Millisecond)
		s.Tick(context.Background())
		if _, err := s.ApproachTarget(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	if countPackets(f, opcode.MSGMoveStop) != 0 || countPackets(f, opcode.MSGMoveStartForward) != 1 || !s.state.Moving {
		t.Fatalf("continuous Lua approach was interrupted: stops=%d starts=%d", countPackets(f, opcode.MSGMoveStop), countPackets(f, opcode.MSGMoveStartForward))
	}
}

// A STOP refused before dispatch keeps the open stride for the next tick.
func TestOwnerlessTargetApproachExpiryRetriesUndispatchedStop(t *testing.T) {
	s, f, r, ctx, advance := targetMovementFixture(t)
	if _, err := s.ApproachTarget(ctx, r); err != nil {
		t.Fatal(err)
	}
	advance(450 * time.Millisecond)
	f.world.Self.PositionKnown = false
	s.Tick(context.Background())
	if countPackets(f, opcode.MSGMoveStop) != 0 || !s.state.Moving || s.targetMovement.openRevision == 0 {
		t.Fatalf("refused STOP dropped the open stride: stops=%d moving=%v open=%d", countPackets(f, opcode.MSGMoveStop), s.state.Moving, s.targetMovement.openRevision)
	}
	f.world.Self.PositionKnown = true
	advance(100 * time.Millisecond)
	s.Tick(context.Background())
	if countPackets(f, opcode.MSGMoveStop) != 1 || s.state.Moving {
		t.Fatal("open stride was not stopped on retry")
	}
}
