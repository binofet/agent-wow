package buddyactions

import (
	"context"
	"math"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/buddynav"
	"github.com/agent-wow/agent-wow/pkg/movementflags"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// Live DMW 16 Dec 23:41:44 (Eviljoel, release 19): a 571 ms MoveBody during
// melee wrote START and its first frames, then this module's own pre-write
// check refused the next frame (phase body_or_authoritative_position_changed).
// No STOP was owed, so the body waited 18 minutes for a "fresh pose" the server
// never echoes to its own client; every clear_area start then ended
// anchor_not_witnessed. Every frame's outcome was known: only one fresh STOP at
// the last written pose is owed, and it settles the motion.
func TestCheckRefusedMidTrajectoryOwesOneStopAndSettles(t *testing.T) {
	s, f, _, ctx, advance := targetMovementFixture(t)
	login := playerPosition(f.world.Self)
	s.bodyMotionPlan = func(_ context.Context, _ string, _ uint32, start buddynav.Point, _, _ float64, _ time.Duration, _ bool) ([]buddynav.BodyMotionSample, error) {
		mid, end := start, start
		mid.X += .7
		end.X += 1.4
		return []buddynav.BodyMotionSample{{Point: start}, {At: 100 * time.Millisecond, Point: mid}, {At: 200 * time.Millisecond, Point: end}}, nil
	}
	waits := 0
	s.bodyMotionWait = func(_ context.Context, d time.Duration) error {
		advance(d)
		waits++
		if waits == 2 {
			// After the first heartbeat: the observed body briefly cannot take
			// input (a forced movement flag), so the next frame's check fails.
			f.world.Self.UnitFlags_2 |= movementflags.ForcedOrFeign
		}
		return nil
	}
	r := &actionsv1.BodyMovementRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, VisitId: 1, SequenceId: 7, DurationMs: 200}
	out, err := s.MoveBody(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	if phase := out.GetBodyMovement().GetPhase(); phase != "body_or_authoritative_position_changed" {
		t.Fatal("fixture: want the check-refused phase", phase, out.GetBodyMovement())
	}
	written := s.pos
	if math.Abs(float64(written.x-login.x)) < .001 || countPackets(f, opcode.MSGMoveStop) != 0 || !s.state.MotionUnconfirmed {
		t.Fatal("fixture: want a written frame, no STOP yet and motion unconfirmed", s.pos, login, s.stateLocked(), f.packets)
	}
	heartbeats := countPackets(f, opcode.MSGMoveHeartbeat)

	// The body can take input again; ordinary ticks settle the owed STOP.
	f.world.Self.UnitFlags_2 &^= movementflags.ForcedOrFeign
	for range 3 {
		advance(100 * time.Millisecond)
		s.Tick(context.Background())
	}
	if s.state.MotionUnconfirmed || s.state.Moving || s.state.Reason == "motion_unconfirmed_waiting_for_fresh_pose" {
		t.Fatal("a check-refused frame left the body waiting for a pose the server never echoes", s.stateLocked())
	}
	if countPackets(f, opcode.MSGMoveHeartbeat) != heartbeats || countPackets(f, opcode.MSGMoveStop) != 1 {
		t.Fatal("refused frame replayed or owed STOP not written exactly once", f.packets)
	}
	var stopFrame movementinfo.Info
	for _, p := range f.packets {
		if p.Opcode == opcode.MSGMoveStop {
			fr, ok := movementinfo.OwnFrame(p.Payload, s.selfGUID)
			if !ok {
				t.Fatal("STOP frame unreadable")
			}
			stopFrame = fr
		}
	}
	if stopFrame.X != written.x || stopFrame.Y != written.y || stopFrame.Flags&0xff != 0 {
		t.Fatal("STOP was not at the last written pose", stopFrame, written)
	}
	// The encounter self row is current again: what witness_anchor requires.
	projection := &actionsv1.EncounterObservationResponse{Players: map[string]*actionsv1.EncounterPlayer{}}
	s.encounterPlayers(f.world, nil, projection)
	self := projection.Players["1"]
	if self == nil || self.X != written.x || !self.PositionEstimated || !self.MovementKnown || self.Moving {
		t.Fatal("encounter self row is not a known, stopped own pose", self, written)
	}
}

// An unreadable World at the check is not a known outcome: no STOP is owed or
// written from it, and the body keeps waiting for observations as before.
func TestCheckWithUnreadableWorldOwesNoStop(t *testing.T) {
	s, f, _, ctx, advance := targetMovementFixture(t)
	s.bodyMotionPlan = func(_ context.Context, _ string, _ uint32, start buddynav.Point, _, _ float64, _ time.Duration, _ bool) ([]buddynav.BodyMotionSample, error) {
		mid, end := start, start
		mid.X += .7
		end.X += 1.4
		return []buddynav.BodyMotionSample{{Point: start}, {At: 100 * time.Millisecond, Point: mid}, {At: 200 * time.Millisecond, Point: end}}, nil
	}
	waits := 0
	s.bodyMotionWait = func(_ context.Context, d time.Duration) error {
		advance(d)
		waits++
		if waits == 2 {
			f.failSnapshot = true
		}
		return nil
	}
	r := &actionsv1.BodyMovementRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, VisitId: 1, SequenceId: 7, DurationMs: 200}
	if _, err := s.MoveBody(ctx, r); err != nil {
		t.Fatal(err)
	}
	if !s.state.MotionUnconfirmed || s.knownMotionStop.valid {
		t.Fatal("an unreadable World must not arm an owed STOP", s.stateLocked(), s.knownMotionStop)
	}
	f.failSnapshot = false
	for range 3 {
		advance(100 * time.Millisecond)
		s.Tick(context.Background())
	}
	if countPackets(f, opcode.MSGMoveStop) != 0 || !s.state.MotionUnconfirmed {
		t.Fatal("a STOP was written over an unknown check outcome", s.stateLocked(), f.packets)
	}
}

// Live DMW 17 Dec 02:03:43 (Eviljoel, release 21): the same check refusal
// happened mid-swing. The tick returned at the active encounter swing before
// settling, and the next Sunder Armor press advanced the transport sequence,
// which invalidated the owed STOP: the body waited forever. A melee swing and
// pose-neutral presses must not stop the owed STOP; a movement write still does.
func TestCheckRefusedMidSwingSettlesThroughPresses(t *testing.T) {
	for _, after := range []string{"cast_press", "movement_write", "charge_press", "control_lost", "death_recovery"} {
		t.Run(after, func(t *testing.T) { checkRefusedMidSwing(t, after) })
	}
}

func checkRefusedMidSwing(t *testing.T, after string) {
	s, f, _, ctx, advance := targetMovementFixture(t)
	s.bodyMotionPlan = func(_ context.Context, _ string, _ uint32, start buddynav.Point, _, _ float64, _ time.Duration, _ bool) ([]buddynav.BodyMotionSample, error) {
		mid, end := start, start
		mid.X += .7
		end.X += 1.4
		return []buddynav.BodyMotionSample{{Point: start}, {At: 100 * time.Millisecond, Point: mid}, {At: 200 * time.Millisecond, Point: end}}, nil
	}
	waits := 0
	s.bodyMotionWait = func(_ context.Context, d time.Duration) error {
		advance(d)
		waits++
		if waits == 2 {
			f.world.Self.UnitFlags_2 |= movementflags.ForcedOrFeign
		}
		return nil
	}
	r := &actionsv1.BodyMovementRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, VisitId: 1, SequenceId: 7, DurationMs: 200}
	if _, err := s.MoveBody(ctx, r); err != nil {
		t.Fatal(err)
	}
	if !s.state.MotionUnconfirmed || !s.knownMotionStop.valid {
		t.Fatal("fixture: want an owed STOP after the check refusal", s.stateLocked())
	}
	f.world.Self.UnitFlags_2 &^= movementflags.ForcedOrFeign
	// The tank keeps swinging and pressing between the refusal and the tick.
	s.encounterSwing.target = enemyGUID
	switch after {
	case "cast_press":
		// Sunder Armor (7386): no effect moves the caster.
		if err := s.sendCastPressPacketLocked(ctx, opcode.CMSGCastSpell, []byte{1, 0xda, 0x1c, 0, 0, 0}); err != nil {
			t.Fatal(err)
		}
		if err := s.sendPacketLocked(ctx, opcode.CMSGAttackswing, make([]byte, 8)); err != nil {
			t.Fatal(err)
		}
	case "movement_write":
		// A later movement frame has its own outcome; the old record no
		// longer describes the realm's pose and must not authorize a STOP.
		if err := s.sendPacketLocked(ctx, opcode.MSGMoveSetFacing, []byte{1}); err != nil {
			t.Fatal(err)
		}
	case "charge_press":
		// Charge (100) moves the caster server-side (effect CHARGE). A tick
		// before its self spline arrives must not write a STOP at the
		// pre-Charge pose (Tyrande, review of 974).
		if err := s.sendCastPressPacketLocked(ctx, opcode.CMSGCastSpell, []byte{1, 100, 0, 0, 0, 0}); err != nil {
			t.Fatal(err)
		}
	case "control_lost":
		// Fear, charm or stun: the server owns movement, so no STOP is written
		// until control returns (Tyrande, review of 974).
		s.clientControlLost = true
	case "death_recovery":
		// Death recovery owns the body: no STOP from this record.
		s.recovery.state.Active = true
	}
	stops := countPackets(f, opcode.MSGMoveStop)
	for range 3 {
		advance(200 * time.Millisecond)
		s.Tick(context.Background())
	}
	switch after {
	case "movement_write", "charge_press", "death_recovery":
		if countPackets(f, opcode.MSGMoveStop) != stops {
			t.Fatal("a STOP was written after", after, f.packets)
		}
		return
	case "control_lost":
		if countPackets(f, opcode.MSGMoveStop) != stops {
			t.Fatal("a STOP was written while client control was lost", f.packets)
		}
		s.clientControlLost = false
		for range 2 {
			advance(200 * time.Millisecond)
			s.Tick(context.Background())
		}
	}
	if s.state.MotionUnconfirmed || countPackets(f, opcode.MSGMoveStop) != stops+1 {
		t.Fatal("owed STOP not settled during melee with presses", s.stateLocked(), f.packets)
	}
	projection := &actionsv1.EncounterObservationResponse{Players: map[string]*actionsv1.EncounterPlayer{}}
	s.encounterPlayers(f.world, nil, projection)
	if self := projection.Players["1"]; self == nil || !self.MovementKnown {
		t.Fatal("self row not movementKnown after the settled STOP", self)
	}
}
