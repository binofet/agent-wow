package buddyactions

import (
	"context"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/emptypb"
	"testing"
	"time"
)

type idlePoseRefusal struct {
	*fakeSession
	entered int
}

func (f *idlePoseRefusal) SendPacket(ctx context.Context, r *modv1.SendPacketRequest, opts ...grpc.CallOption) (*emptypb.Empty, error) {
	f.entered++
	return nil, modcb.PacketNotDispatchedError("idle motion before write: client_pose_changed")
}

func TestIdleTypedUnsentPoseRefusalPreservesKnownBodyForFreshInput(t *testing.T) {
	s, f, r, ctx, advance := idleBodyFixture(t, true)
	s.refreshPositionLocked(f.world)
	b, err := s.newIdleMotionScopeLocked(ctx, r.IdleToken, f.world, false)
	if err != nil {
		t.Fatal(err)
	}
	scoped := context.WithValue(ctx, idleMotionScopeKey{}, b)
	if !s.movementLocked(scoped, opcode.MSGMoveStartForward, s.pos, true) {
		t.Fatal(s.stateLocked())
	}
	before, writes := s.pos, s.state.TransportWrites
	rejected := &idlePoseRefusal{fakeSession: f}
	s.session = rejected
	advance(100 * time.Millisecond)
	if s.movementLocked(scoped, opcode.MSGMoveHeartbeat, before, true) {
		t.Fatal("refusal accepted")
	}
	failure := s.state.LastTransportFailure
	if rejected.entered != 1 || failure == nil || failure.OutcomeUnknown || s.state.MotionUnconfirmed || !b.broken || s.pos != before || s.state.TransportWrites != writes || len(f.packets) != 1 {
		t.Fatal("known unsent refusal fabricated unknown or progress", s.stateLocked(), f.packets)
	}
	// Old captured scope cannot replay. A new input still requires the full
	// current same-body observation and physical source, then its own STOP.
	s.session = f
	fresh, err := s.newIdleMotionScopeLocked(ctx, r.IdleToken, f.world, false)
	if err != nil {
		t.Fatal(err)
	}
	if !s.movementLocked(context.WithValue(ctx, idleMotionScopeKey{}, fresh), opcode.MSGMoveStop, before, false) || s.state.MotionUnconfirmed || s.state.Moving || countPackets(f, opcode.MSGMoveStop) != 1 {
		t.Fatal("fresh validated same-body input failed", s.stateLocked(), f.packets)
	}
	if failure.OutcomeUnknown {
		t.Fatal("historical refusal rewritten")
	}
}

func TestIdleAmbiguousCallbackStillRequiresReconciliation(t *testing.T) {
	s, f, r, ctx, _ := idleBodyFixture(t, true)
	s.refreshPositionLocked(f.world)
	b, err := s.newIdleMotionScopeLocked(ctx, r.IdleToken, f.world, false)
	if err != nil {
		t.Fatal(err)
	}
	ctx = context.WithValue(ctx, idleMotionScopeKey{}, b)
	if !s.movementLocked(ctx, opcode.MSGMoveStartForward, s.pos, true) {
		t.Fatal(s.stateLocked())
	}
	f.failSend = true
	f.failSendOpcode = opcode.MSGMoveHeartbeat
	if s.movementLocked(ctx, opcode.MSGMoveHeartbeat, s.pos, true) || !s.state.MotionUnconfirmed || !b.broken || !s.state.LastTransportFailure.OutcomeUnknown {
		t.Fatal("ambiguous callback lost UNKNOWN", s.stateLocked())
	}
}
