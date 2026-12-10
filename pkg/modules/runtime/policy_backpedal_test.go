package modrt

import (
	"context"
	"encoding/binary"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

// A Lua backpedal step reaches move_body with its landing intact and may write
// only its own backward START; an ordinary body step still cannot.
func TestPolicyBackpedalStepMapsLandingAndAdmitsOnlyItsBackwardStart(t *testing.T) {
	for _, mode := range []string{"backpedal", "ordinary"} {
		t.Run(mode, func(t *testing.T) {
			x := newInstanceEntryFixture(t)
			called := false
			x.handle = func(ctx context.Context, method string, request, result proto.Message) error {
				called = true
				if method != actionsv1.BuddyActions_MoveBody_FullMethodName {
					t.Fatal(method)
				}
				r := request.ProtoReflect()
				want := map[string]string{"backpedal": "backpedal", "ordinary": ""}[mode]
				if got := r.Get(r.Descriptor().Fields().ByName("landing")).String(); got != want {
					t.Fatal("landing", got)
				}
				in := instanceEntryIncoming(ctx)
				w := x.m.modulePacketWriter(friendlyEncounterSession, actionsModule)
				// The actuator's real backward packets carry MOVEMENTFLAG_BACKWARD (0x2).
				backward := func(guid uint64, flags uint32) []byte {
					b := policyMovementPacket(guid)
					binary.LittleEndian.PutUint32(b[2:], flags)
					return b
				}
				if err := w(in, opcode.MSGMoveStartBackward, backward(22, 0x3)); !modcb.PacketWasNotDispatched(err) {
					t.Fatal("backward and forward flags together", err)
				}
				err := w(in, opcode.MSGMoveStartBackward, backward(22, 0x2))
				if mode == "backpedal" && err != nil {
					t.Fatal("backpedal START_BACKWARD refused", err)
				}
				if mode == "ordinary" && !modcb.PacketWasNotDispatched(err) {
					t.Fatal("ordinary body step wrote START_BACKWARD", err)
				}
				if err := w(in, opcode.MSGMoveStartBackward, policyMovementPacket(23)); !modcb.PacketWasNotDispatched(err) {
					t.Fatal("another body's START_BACKWARD", err)
				}
				if mode == "backpedal" {
					if err := w(in, opcode.MSGMoveHeartbeat, backward(22, 0x2)); err != nil {
						t.Fatal("moving backpedal heartbeat refused", err)
					}
				} else if err := w(in, opcode.MSGMoveHeartbeat, backward(22, 0x2)); !modcb.PacketWasNotDispatched(err) {
					t.Fatal("ordinary body step wrote a backward heartbeat", err)
				}
				if err := w(in, opcode.MSGMoveStop, policyMovementPacket(22)); err != nil {
					t.Fatal("own STOP", err)
				}
				proto.Merge(result, &actionsv1.State{BodyMovement: &actionsv1.BodyMovementState{VisitId: 1, SequenceId: 17, Phase: "body_input_written", TransportWritten: true}})
				return nil
			}
			action := policyBodyIdleAction()
			if mode == "backpedal" {
				action["landing"] = "backpedal"
			}
			x.step(t, action)
			if !called {
				t.Fatal("move_body not dispatched")
			}
		})
	}
	for _, bad := range []map[string]any{{"jump": true}, {"idleToken": "tok"}} {
		x := newInstanceEntryFixture(t)
		x.handle = func(context.Context, string, proto.Message, proto.Message) error {
			t.Fatal("refused backpedal combination dispatched")
			return nil
		}
		action := policyBodyIdleAction()
		action["landing"] = "backpedal"
		for k, v := range bad {
			action[k] = v
		}
		if _, err := x.p.resolveBodyMovement(action); err == nil {
			t.Fatal("backpedal accepted", bad)
		}
	}
}
