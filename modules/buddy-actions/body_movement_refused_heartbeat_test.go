package buddyactions

import (
	"context"
	"math"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/buddynav"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// Live (Eviljoel, Dire Maul West): a self update bumped the core motion
// revision between the trajectory's check and its heartbeat. The core refused
// that heartbeat before the socket with a typed scope mismatch. Every frame's
// outcome was known, yet the body waited for a "fresh pose" the server never
// echoes, and its encounter self pose fell back to the login position.
func TestRefusedMidTrajectoryHeartbeatOwesOnlyOneFreshStop(t *testing.T) {
	for _, stopOutcome := range []string{"written", "refused_then_written", "ambiguous"} {
		t.Run(stopOutcome, func(t *testing.T) { refusedMidTrajectoryHeartbeat(t, stopOutcome) })
	}
}

func refusedMidTrajectoryHeartbeat(t *testing.T, stopOutcome string) {
	s, f, _, ctx, advance := targetMovementFixture(t)
	login := playerPosition(f.world.Self)
	s.bodyMotionPlan = func(_ context.Context, _ string, _ uint32, start buddynav.Point, _, _ float64, _ time.Duration, _ bool) ([]buddynav.BodyMotionSample, error) {
		mid, end := start, start
		mid.X += .7
		end.X += 1.4
		return []buddynav.BodyMotionSample{{Point: start}, {At: 100 * time.Millisecond, Point: mid}, {At: 200 * time.Millisecond, Point: end}}, nil
	}
	s.bodyMotionWait = func(_ context.Context, d time.Duration) error { advance(d); return nil }
	heartbeats := 0
	f.refuseSend = func(r *modv1.SendPacketRequest) error {
		if r.Opcode == opcode.MSGMoveHeartbeat {
			heartbeats++
			if heartbeats == 2 {
				return modcb.PacketNotDispatchedError("body input transport scope is absent or no longer current; reason=scope_mismatch diff=motion_revision")
			}
		}
		return nil
	}
	r := &actionsv1.BodyMovementRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, VisitId: 1, SequenceId: 7, DurationMs: 200}
	out, err := s.MoveBody(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	written := s.pos
	if math.Abs(float64(written.x-login.x)-.7) > .001 || countPackets(f, opcode.MSGMoveHeartbeat) != 1 || countPackets(f, opcode.MSGMoveStop) != 0 {
		t.Fatal("unexpected trajectory before refusal", out.GetBodyMovement(), s.pos, f.packets)
	}
	if failure := out.GetLastTransportFailure(); failure == nil || failure.Opcode != opcode.MSGMoveHeartbeat || failure.OutcomeUnknown {
		t.Fatal("typed refusal was not reported as a known unsent frame", failure)
	}
	f.refuseSend = nil
	switch stopOutcome {
	case "refused_then_written":
		f.refuseSend = func(r *modv1.SendPacketRequest) error {
			if r.Opcode == opcode.MSGMoveStop {
				return modcb.PacketNotDispatchedError("transport scope changed")
			}
			return nil
		}
		s.Tick(context.Background())
		if !s.state.MotionUnconfirmed || !s.state.Moving || s.state.Reason != "unsent_body_frame_stop_not_dispatched" || countPackets(f, opcode.MSGMoveStop) != 0 {
			t.Fatal("refused STOP lost its owed cleanup or its result", s.stateLocked())
		}
		f.refuseSend = nil
	case "ambiguous":
		f.failSend, f.failSendOpcode = true, opcode.MSGMoveStop
		for range 3 {
			advance(100 * time.Millisecond)
			s.Tick(context.Background())
		}
		if !s.state.MotionUnconfirmed || countPackets(f, opcode.MSGMoveStop) != 1 || !s.state.LastTransportFailure.OutcomeUnknown {
			t.Fatal("ambiguous STOP was replayed or its UNKNOWN erased", s.stateLocked(), f.packets)
		}
		return
	}
	for range 3 {
		advance(100 * time.Millisecond)
		s.Tick(context.Background())
	}
	if s.state.MotionUnconfirmed || s.state.Moving || s.state.Reason == "motion_unconfirmed_waiting_for_fresh_pose" {
		t.Fatal("known unsent heartbeat left the body waiting for a pose the server never echoes", s.stateLocked())
	}
	if countPackets(f, opcode.MSGMoveHeartbeat) != 1 || countPackets(f, opcode.MSGMoveStop) != 1 {
		t.Fatal("refused heartbeat replayed or owed STOP not written exactly once", f.packets)
	}
	var stop *modv1.SendPacketRequest
	for _, p := range f.packets {
		if p.Opcode == opcode.MSGMoveStop {
			stop = p
		}
	}
	frame, ok := movementinfo.OwnFrame(stop.Payload, s.selfGUID)
	if !ok || frame.X != written.x || frame.Y != written.y || frame.Flags&0xff != 0 {
		t.Fatal("STOP was not at the last written pose", frame, written)
	}
	projection := &actionsv1.EncounterObservationResponse{Players: map[string]*actionsv1.EncounterPlayer{}}
	s.encounterPlayers(f.world, nil, projection)
	if self := projection.Players["1"]; self == nil || self.X != written.x || !self.PositionEstimated {
		t.Fatal("encounter self pose dropped the written estimate", self, written)
	}
}
