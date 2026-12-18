package buddyactions

import (
	"context"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestGhostRecoveryLeaseStopCallbackBoundary(t *testing.T) {
	for _, mode := range []string{"before_callback", "inside_callback"} {
		t.Run(mode, func(t *testing.T) {
			s, f, advance := recoveryRig(t)
			tickDeathLua(t, s)
			ghostAt(f, 0)
			tickDeathLua(t, s)
			recoveryObserve(t, s, opcode.MSGCorpseQuery, corpseQueryFixture(0, 0, position{x: 60}))
			tickDeathLua(t, s)
			advance(recoveryLeaseDuration - 100*time.Millisecond)
			s.Tick(context.Background())
			if countOpcode(f, opcode.MSGMoveHeartbeat) != 1 || !s.state.Moving || !s.recoveryOwnsLocked() {
				t.Fatal("missing written ghost motion", s.stateLocked())
			}

			// A last forward heartbeat, unchanged raw position and an expiring
			// lease. Only a STOP is due. Distinguish an exhausted World read
			// from failure after crossing the callback boundary.
			before, at := s.transportSequence, s.pos
			prior := &actionsv1.TransportFailure{Sequence: before - 1, Error: "earlier unknown", OutcomeUnknown: true}
			s.state.LastTransportFailure = prior
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			clockRead := false
			f.onClock = func() { clockRead = true }
			x := &ordinaryDeadlineBeforePacket{sessionAPI: f, cancel: func() {
				if clockRead && mode == "before_callback" {
					cancel()
				}
			}}
			s.session = x
			f.refuseSend = func(q *modv1.SendPacketRequest) error {
				if q.Opcode != opcode.MSGMoveStop {
					t.Fatalf("unexpected packet %d", q.Opcode)
				}
				return status.Error(codes.DeadlineExceeded, "context deadline exceeded")
			}
			advance(100 * time.Millisecond)
			s.Tick(ctx)
			f.onClock, f.refuseSend = nil, nil
			got := s.stateLocked()
			if !clockRead || got.GetRecovery().GetReason() != "waiting_for_owned_stop" {
				t.Fatal("missing cleanup", got)
			}
			if mode == "inside_callback" {
				failure := s.state.LastTransportFailure
				if x.clientCalls != 1 || !got.MotionUnconfirmed || !failure.GetOutcomeUnknown() || failure.GetOpcode() != opcode.MSGMoveStop || failure.Sequence != before+1 {
					t.Fatal("lost actual STOP uncertainty", got)
				}
				for range 3 {
					advance(time.Minute)
					tickDeathLua(t, s)
				}
				if x.clientCalls != 1 || !s.state.MotionUnconfirmed || s.state.LastTransportFailure != failure || s.transportSequence != before+1 {
					t.Fatal("replayed or erased uncertain STOP", s.stateLocked())
				}
				return
			}
			if ctx.Err() == nil || x.clientCalls != 0 || got.MotionUnconfirmed || !got.Moving || !s.recoveryOwnsLocked() ||
				s.transportSequence != before || s.state.LastTransportFailure != prior || s.pos != at {
				t.Fatalf("pre-dispatch cancellation consumed STOP: calls=%d sequence=%d moving=%t unknown=%t failure=%v", x.clientCalls, s.transportSequence, got.Moving, got.MotionUnconfirmed, got.LastTransportFailure)
			}
			advance(200 * time.Millisecond)
			s.Tick(context.Background())
			s.Tick(context.Background())
			if x.clientCalls != 1 || countOpcode(f, opcode.MSGMoveStop) != 1 || s.state.MotionUnconfirmed || s.state.Moving || s.recovery.state.Active || s.state.InteractionOwner != "" || s.state.LastTransportFailure != prior {
				t.Fatal("fresh tick failed to finish only the owed STOP", s.stateLocked())
			}
			tickDeathLua(t, s)
			if countOpcode(f, opcode.MSGMoveStartForward) != 2 || !s.recoveryOwnsLocked() || !s.state.Moving {
				t.Fatal("fresh Lua approach did not resume", s.stateLocked())
			}
		})
	}
}
