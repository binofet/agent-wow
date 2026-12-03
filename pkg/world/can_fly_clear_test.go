package world

import (
	"context"
	"encoding/binary"
	"testing"
	"time"

	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

func canFlyPacket(t *testing.T, c *bodyContinuitySession, op uint16, b []byte) error {
	t.Helper()
	_, err := c.e.handlePacket(packet{opcode: op, body: b, receivedAt: time.Now()})
	if err == nil {
		c.deliver(&modv1.WorldPacket{Opcode: uint32(op), Payload: b, TransportScope: c.e.transport.snapshot()})
	}
	return err
}
func canFlyOrder(guid uint64, counter uint32) []byte {
	return binary.LittleEndian.AppendUint32(scopePackedGUID(guid), counter)
}

func TestCanonicalCanFlyClearUsesActualGroundPose(t *testing.T) {
	for _, moving := range []bool{false, true} {
		t.Run(map[bool]string{false: "STOP", true: "moving"}[moving], func(t *testing.T) {
			c, conn, pos := rateTestSession(t, moving)
			prior := proto.Clone(c.e.s.OwnMovementReport())
			before := c.e.transport.snapshot()
			if err := canFlyPacket(t, c, opcode.SMSGMoveUnsetCanFly, canFlyOrder(99, 17)); err != nil {
				t.Fatal(err)
			}
			if len(conn.frames) != 2 || conn.opcodes[1] != opcode.CMSGMoveSetCanFlyAck {
				t.Fatal("no canonical physical ACK", conn.opcodes)
			}
			raw := conn.frames[1]
			guid, n := movementinfo.CanonicalMover(raw)
			i, k, err := movementinfo.DecodePrefix(raw[n+4:])
			clock := i.Time
			i.Time = pos.Time
			if guid != 99 || binary.LittleEndian.Uint32(raw[n:]) != 17 || err != nil || clock == pos.Time || i != pos || n+4+k+4 != len(raw) || binary.LittleEndian.Uint32(raw[n+4+k:]) != 0 {
				t.Fatal("ACK changed measured pose/counter or omitted server suffix", i, err)
			}
			if !proto.Equal(prior, c.e.ownMovementReport) || c.e.transport.snapshot().MotionRevision != before.MotionRevision+1 {
				t.Fatalf("capability ACK replaced gameplay pose or scope: prior=%v now=%v before=%v after=%v", prior, c.e.s.OwnMovementReport(), before, c.e.transport.snapshot())
			}
			if err := canFlyPacket(t, c, opcode.SMSGMoveUnsetCanFly, canFlyOrder(99, 17)); err != nil || len(conn.frames) != 2 {
				t.Fatal("duplicate ACK", err)
			}
			pos.Flags = 0
			op := uint32(opcode.MSGMoveStop)
			if !moving {
				pos.Flags = 1
				op = opcode.MSGMoveStartForward
			}
			wire, _ := movementinfo.MoverFrame(99, pos)
			if _, _, err := c.e.writeContext(modsession.WithBodyInput(context.Background()), op, wire, c.e.transport.snapshot()); err != nil {
				t.Fatal("ordinary new input or owed STOP lost", err)
			}
		})
	}
}

func TestCanFlyClearOwnCreateAndForeignIsolation(t *testing.T) {
	c, conn := newBodyContinuitySession(t)
	c.e.s.started = time.Now().Add(-time.Second)
	if err := canFlyPacket(t, c, opcode.SMSGLoginVerifyWorld, positionBody(429, 10, 20, 30, 0)); err != nil {
		t.Fatal(err)
	}
	// The login endpoint alone cannot supply a capability ACK.
	if err := canFlyPacket(t, c, opcode.SMSGMoveUnsetCanFly, canFlyOrder(99, 1)); err != nil || len(conn.opcodes) != 0 {
		t.Fatal("login endpoint invented ACK pose", err, conn.opcodes)
	}
	if err := canFlyPacket(t, c, opcode.SMSGUpdateObject, bodyPlayerCreate(99, 10, 20, 30, 0)); err != nil {
		t.Fatal(err)
	}
	if err := c.e.flushCanFlyClears(); err != nil || len(conn.opcodes) != 1 || conn.opcodes[0] != opcode.CMSGMoveSetCanFlyAck {
		t.Fatal("actual own CREATE failed to release protocol-only ACK", err, conn.opcodes)
	}
	before := c.e.transport.snapshot()
	if err := canFlyPacket(t, c, opcode.SMSGMoveUnsetCanFly, canFlyOrder(42, 2)); err != nil || len(conn.opcodes) != 1 || !proto.Equal(before, c.e.transport.snapshot()) {
		t.Fatal("foreign capability changed own scope or wrote ACK", err)
	}
}

func TestCanFlyClearCannotRestoreWithdrawnOrUnknownPose(t *testing.T) {
	for _, kind := range []string{"control_loss", "set", "malformed", "partial"} {
		t.Run(kind, func(t *testing.T) {
			c, conn, _ := rateTestSession(t, false)
			switch kind {
			case "control_loss":
				b := append(scopePackedGUID(99), 0)
				if err := canFlyPacket(t, c, opcode.SMSGClientControlUpdate, b); err != nil {
					t.Fatal(err)
				}
				b[len(b)-1] = 1
				canFlyPacket(t, c, opcode.SMSGClientControlUpdate, b)
			case "set":
				canFlyPacket(t, c, opcode.SMSGMoveSetCanFly, canFlyOrder(99, 16))
			case "malformed":
				canFlyPacket(t, c, opcode.SMSGMoveUnsetCanFly, []byte{3, 99, 0, 17, 0, 0, 0})
			case "partial":
				conn.fail = true
			}
			err := canFlyPacket(t, c, opcode.SMSGMoveUnsetCanFly, canFlyOrder(99, 17))
			if kind == "partial" {
				if err == nil || !c.e.canFly.entered || len(c.e.canFly.pending) != 1 {
					t.Fatal("partial ACK lost uncertainty", err)
				}
				conn.fail = false
				count := len(conn.frames)
				if err := c.e.flushCanFlyClears(); err != nil || len(conn.frames) != count {
					t.Fatal("replayed partial ACK", err)
				}
			} else if err != nil || len(conn.frames) != 1 || len(c.e.canFly.pending) != 1 {
				t.Fatal("withdrawn pose was restored", err, conn.opcodes)
			}
		})
	}
}

func TestCanFlyClearFinalDrainCannotBorrowNewOrUnknownInput(t *testing.T) {
	for _, kind := range []string{"loss", "visit", "partial_move"} {
		t.Run(kind, func(t *testing.T) {
			c, conn, pos := rateTestSession(t, false)
			if kind == "partial_move" {
				conn.fail = true
				pos.Flags = 1
				wire, _ := movementinfo.MoverFrame(99, pos)
				c.e.writeContext(modsession.WithBodyInput(context.Background()), opcode.MSGMoveStartForward, wire, c.e.transport.snapshot())
				conn.fail = false
			} else {
				c.e.beforeScopedWrite = func() error {
					c.e.beforeScopedWrite = nil
					if kind == "loss" {
						return canFlyPacket(t, c, opcode.SMSGClientControlUpdate, append(scopePackedGUID(99), 0))
					}
					return canFlyPacket(t, c, opcode.SMSGNewWorld, positionBody(1, 100, 200, 300, 0))
				}
			}
			count := len(conn.frames)
			if err := canFlyPacket(t, c, opcode.SMSGMoveUnsetCanFly, canFlyOrder(99, 17)); err != nil {
				t.Fatal(err)
			}
			for _, op := range conn.opcodes[count:] {
				if op == opcode.CMSGMoveSetCanFlyAck {
					t.Fatal("ACK used revoked/unknown/foreign-visit pose")
				}
			}
		})
	}
}

func TestCanFlyClearFirstCreateCannotOverrideActualControlLoss(t *testing.T) {
	c, conn := newBodyContinuitySession(t)
	canFlyPacket(t, c, opcode.SMSGLoginVerifyWorld, positionBody(429, 10, 20, 30, 0))
	canFlyPacket(t, c, opcode.SMSGClientControlUpdate, append(scopePackedGUID(99), 0))
	canFlyPacket(t, c, opcode.SMSGUpdateObject, bodyPlayerCreate(99, 10, 20, 30, 0))
	canFlyPacket(t, c, opcode.SMSGMoveUnsetCanFly, canFlyOrder(99, 17))
	if len(conn.opcodes) != 0 {
		t.Fatal("CREATE overrode explicit control loss", conn.opcodes)
	}
	canFlyPacket(t, c, opcode.SMSGClientControlUpdate, append(scopePackedGUID(99), 1))
	if err := c.e.flushCanFlyClears(); err != nil || len(conn.opcodes) != 0 {
		t.Fatal("grant restored withdrawn pose", err, conn.opcodes)
	}
}

func TestCanFlyClearPreservesReceivedGroundSourceForFreshGossip(t *testing.T) {
	for _, foreign := range []bool{false, true} {
		t.Run(map[bool]string{false: "own", true: "foreign"}[foreign], func(t *testing.T) {
			c, conn := newBodyContinuitySession(t)
			c.e.s.started = time.Now().Add(-time.Second)
			canFlyPacket(t, c, opcode.SMSGLoginVerifyWorld, positionBody(429, 10, 20, 30, 0))
			canFlyPacket(t, c, opcode.SMSGUpdateObject, bodyPlayerCreate(99, 10, 20, 30, 0))
			original := c.e.s.parsedOwnPose
			if original == nil {
				t.Fatal("actual World parser did not supply pose")
			}
			guid := uint64(99)
			if foreign {
				guid = 42
			}
			if err := canFlyPacket(t, c, opcode.SMSGMoveUnsetCanFly, canFlyOrder(guid, 17)); err != nil {
				t.Fatal(err)
			}
			ctx := modsession.WithFlightpathWorldCheck(context.Background(), func() bool { return true })
			count := conn.writes
			if _, _, err := c.e.writeContext(ctx, opcode.CMSGGossipHello, binary.LittleEndian.AppendUint64(nil, flightmasterTestGUID), original.TransportScope); err != nil || conn.writes != count+1 || conn.opcodes[len(conn.opcodes)-1] != opcode.CMSGGossipHello || c.e.ownMovementReport != nil {
				t.Fatal("fresh gossip lost genuine received pose", err, conn.opcodes)
			}
		})
	}
}
