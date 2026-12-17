package buddynav

import (
	"math"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/movementflags"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func TestGroundRouteStopPreservesOnlyStationaryPassiveFlags(t *testing.T) {
	frame := func(info movementinfo.Info) []byte {
		t.Helper()
		wire, err := movementinfo.MoverFrame(11, info)
		if err != nil {
			t.Fatal(err)
		}
		return wire
	}
	for _, flags := range []uint32{0, 0x10000000, 0x20000000, 0x40000000, movementflags.PassiveModifiers} {
		wire := frame(movementinfo.Info{Flags: flags})
		if !RouteBodyFrame(opcode.MSGMoveStop, wire, 11) || RouteBodyFrame(opcode.MSGMoveStop, wire, 12) ||
			RouteBodyFrame(opcode.MSGMoveStop, wire[:len(wire)-1], 11) || RouteBodyFrame(opcode.MSGMoveStop, append(wire, 0), 11) {
			t.Fatalf("unexpected ground STOP admission for flags %#x", flags)
		}
		if flags != 0 && RouteBodyFrame(opcode.MSGMoveSetFacing, wire, 11) {
			t.Fatal("STOP modifiers admitted for facing")
		}
	}
	const safeFall = 0x20000000
	for _, bad := range []movementinfo.Info{
		{Flags: safeFall | 1}, {Flags: safeFall | 0x100}, {Flags: safeFall | movementflags.Rooted},
		{Flags: safeFall | movementflags.Falling, JumpPresent: true}, {Flags: safeFall | 0x80000000},
		{Flags: safeFall, ExtraFlags: 1}, {Flags: safeFall, FallTime: 1},
	} {
		if RouteBodyFrame(opcode.MSGMoveStop, frame(bad), 11) {
			t.Fatalf("non-stationary or unsupported STOP admitted: %+v", bad)
		}
	}
}

func TestTransportBodyFramesKeepTheActualPassengerTail(t *testing.T) {
	base := movementinfo.Info{Flags: 0x201, X: -3900, Y: -600, Z: 6, TransportPresent: true,
		Transport: movementinfo.Transport{GUID: 0x1fc0000000000001, X: 4, Y: -2, Z: 6, Time: 41230, Seat: -1}}
	for _, op := range []uint32{opcode.MSGMoveStartForward, opcode.MSGMoveHeartbeat, opcode.MSGMoveStop, opcode.MSGMoveFallLand, opcode.MSGMoveJump} {
		i := base
		if op == opcode.MSGMoveStop {
			i.Flags = 0x200
		}
		if op == opcode.MSGMoveFallLand {
			i.FallTime = 800
		}
		if op == opcode.MSGMoveJump {
			i.Flags = 0x1201
			i.JumpPresent = true
			i.Jump = movementinfo.Jump{Velocity: BodyJumpVelocity, XYSpeed: 7, CosAngle: 1}
		}
		wire, err := movementinfo.MoverFrame(11, i)
		if err != nil || !RouteBodyFrame(op, wire, 11) {
			t.Fatalf("ordinary measured passenger %s was refused: %v", opcode.WorldName(op), err)
		}
		for _, bad := range []movementinfo.Info{
			func() movementinfo.Info { q := i; q.Transport.GUID = 0xf110000000000001; return q }(),
			func() movementinfo.Info { q := i; q.Transport.GUID = 0x1fc0000000000000; return q }(),
			func() movementinfo.Info { q := i; q.Transport.GUID = 0x1fc0010000000001; return q }(),
			func() movementinfo.Info { q := i; q.Transport.Seat = 0; return q }(),
			func() movementinfo.Info { q := i; q.Transport.X = float32(math.NaN()); return q }(),
		} {
			broken, _ := movementinfo.MoverFrame(11, bad)
			if RouteBodyFrame(op, broken, 11) {
				t.Fatalf("invalid %s passenger frame accepted", opcode.WorldName(op))
			}
		}
		if RouteBodyFrame(op, wire[:len(wire)-1], 11) || RouteBodyFrame(op, wire, 12) {
			t.Fatal("incomplete or foreign passenger frame accepted")
		}
	}
	base.Flags = 0x1200
	base.JumpPresent = true
	base.FallTime = 500
	base.Jump = movementinfo.Jump{Velocity: BodyJumpVelocity, CosAngle: 1}
	frame, _ := movementinfo.MoverFrame(11, base)
	if !RouteBodyFrame(opcode.MSGMoveHeartbeat, frame, 11) {
		t.Fatal("releasing forward blocked the passenger's existing gravity")
	}
	base.Flags = 0x1201
	base.Transport.GUID = 0x1fc00000fedcba98
	base.Jump = movementinfo.Jump{CosAngle: 1, XYSpeed: 7}
	frame, _ = movementinfo.MoverFrame(11, base)
	if !RouteBodyFrame(opcode.MSGMoveHeartbeat, frame, 11) || RouteBodyFrame(opcode.MSGMoveJump, frame, 11) {
		t.Fatal("a passenger walk-off must continue gravity without a new jump impulse")
	}
}
