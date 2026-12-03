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
	"github.com/agent-wow/agent-wow/pkg/worldconn"
	"google.golang.org/protobuf/proto"
)

func canFlyPacket(t *testing.T, c *bodyContinuitySession, op uint16, b []byte) error {
	t.Helper()
	_, err := c.e.handlePacket(packet{opcode: op, body: b, receivedAt: time.Now()})
	if err == nil {
		c.deliver(&modv1.WorldPacket{Opcode: uint32(op), Payload: b, TransportScope: c.e.transport.snapshot()})
	}
	if err == nil {
		err = c.e.flushCanFlyClears()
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

type canFlyLoopConn struct {
	*rateTestConn
	ack chan struct{}
}

func (c *canFlyLoopConn) Write(b []byte) (int, error) {
	n, err := c.rateTestConn.Write(b)
	if err == nil && len(b) >= 6 && binary.LittleEndian.Uint32(b[2:6]) == opcode.CMSGMoveSetCanFlyAck {
		select {
		case <-c.ack:
		default:
			close(c.ack)
		}
	}
	return n, err
}

func TestCanFlyClearIncomingFlightClearMustConsumeReadyControlLoss(t *testing.T) {
	for _, mover := range []uint64{99, 42} {
		c, sock, _ := rateTestSession(t, false)
		e := c.e
		loopSocket := &canFlyLoopConn{sock, make(chan struct{})}
		e.s.conn = worldconn.New(loopSocket)
		observed := &scopeObservedRuntime{observedRuntime: newObserved(), facts: make(chan *modv1.WorldPacket, 64)}
		e.s.modules, e.s.ctx, e.s.abort, e.s.startLogin, e.s.writes = observed, context.Background(), make(chan struct{}), make(chan struct{}), make(chan writeRequest)
		e.timing.ping, e.timing.pong = time.Hour, time.Hour
		in := make(chan packet, 3)
		// Ordinary inbound path, with the next packet becoming ready at the actual
		// socket deadline setter; no manual override of the engine's drain.
		injected := false
		sock.deadline = func() {
			if !injected {
				injected = true
				in <- packet{opcode: opcode.SMSGClientControlUpdate, body: append(scopePackedGUID(mover), 0), receivedAt: time.Now()}
			}
		}
		in <- packet{opcode: opcode.SMSGMoveUnsetCanFly, body: canFlyOrder(99, 17), receivedAt: time.Now()}
		done := make(chan error, 1)
		go func() { done <- e.loop(in) }()
		timeout := time.After(2 * time.Second)
		waiting := true
		for waiting {
			select {
			case fact := <-observed.facts:
				waiting = fact.GetOpcode() != opcode.SMSGClientControlUpdate
			case <-timeout:
				close(e.s.abort)
				<-done
				t.Fatal("normal packet loop did not observe the control record")
			case err := <-done:
				t.Fatalf("normal packet loop exited early: %v", err)
			}
		}
		if mover == 42 {
			select {
			case <-loopSocket.ack:
			case <-timeout:
				close(e.s.abort)
				<-done
				t.Fatal("foreign control prevented physical own ACK")
			}
		}
		close(e.s.abort)
		<-done
		if e.pongTimer != nil {
			e.pongTimer.Stop()
		}
		observed.Stop()
		observed.Close()
		count := 0
		for _, op := range sock.opcodes {
			if op == opcode.CMSGMoveSetCanFlyAck {
				count++
			}
		}
		if mover == 99 && count != 0 {
			t.Errorf("normal incoming dispatch physically wrote %d flight ACK despite a ready same-body control loss: %v", count, sock.opcodes)
		}
		if mover == 42 && count != 1 {
			t.Errorf("foreign loss changed genuine own ACK: %v", sock.opcodes)
		}
	}
}

func TestCanFlyClearNewerFlightGrantCannotReleaseOlderGroundClear(t *testing.T) {
	c, sock := newBodyContinuitySession(t)
	c.e.s.started = time.Now().Add(-time.Second)
	send := func(op uint16, p []byte) {
		t.Helper()
		if err := canFlyPacket(t, c, op, p); err != nil {
			t.Fatal(err)
		}
	}
	send(opcode.SMSGLoginVerifyWorld, positionBody(429, 10, 20, 30, 0))
	send(opcode.SMSGMoveUnsetCanFly, canFlyOrder(99, 17))
	if len(sock.opcodes) != 0 || len(c.e.canFly.pending) != 1 {
		t.Fatal("original clear must be held until actual own body")
	}
	send(opcode.SMSGMoveSetCanFly, canFlyOrder(99, 18))
	send(opcode.SMSGUpdateObject, bodyPlayerCreate(99, 10, 20, 30, 0))
	if err := c.e.flushCanFlyClears(); err != nil {
		t.Fatal(err)
	}
	for _, op := range sock.opcodes {
		if op == opcode.CMSGMoveSetCanFlyAck {
			t.Fatalf("older clear17 physically wrote after genuine newer same-body grant18 without newer clear: %v", sock.opcodes)
		}
	}
}

func TestCanFlyClearMalformedTeleportCannotKeepPreTeleportFlightACKPose(t *testing.T) {
	c, sock, old := rateTestSession(t, false)
	fresh := old
	fresh.X += 120
	fresh.Time = 410
	raw, err := movementinfo.Encode(fresh)
	if err != nil {
		t.Fatal(err)
	}
	wire := binary.LittleEndian.AppendUint32([]byte{3, 99, 0}, 16)
	wire = append(wire, raw...)
	if err := canFlyPacket(t, c, opcode.MSGMoveTeleportAck, wire); err != nil {
		t.Fatal(err)
	}
	if err := canFlyPacket(t, c, opcode.SMSGMoveUnsetCanFly, canFlyOrder(99, 17)); err != nil {
		t.Fatal(err)
	}
	for k, op := range sock.opcodes {
		if op == opcode.CMSGMoveSetCanFlyAck {
			_, n := movementinfo.CanonicalMover(sock.frames[k])
			i, _, err := movementinfo.DecodePrefix(sock.frames[k][n+4:])
			if err != nil {
				t.Fatal(err)
			}
			if i.X == old.X {
				t.Fatalf("physically acknowledged clear at original X %.3f after ambiguous own teleport to %.3f", i.X, fresh.X)
			}
		}
	}
}

func TestCanFlyClearDistinctNewGroundedClearAfterFlightOrder(t *testing.T) {
	for _, tc := range []struct {
		name       string
		set, clear uint32
	}{{"older_set", 16, 18}, {"newer_set", 18, 19}} {
		t.Run(tc.name, func(t *testing.T) {
			c, sock, p := rateTestSession(t, false)
			send := func(op uint16, b []byte) {
				t.Helper()
				if err := canFlyPacket(t, c, op, b); err != nil {
					t.Fatal(err)
				}
				if err := c.e.flushCanFlyClears(); err != nil {
					t.Fatal(err)
				}
			}
			send(opcode.SMSGMoveUnsetCanFly, canFlyOrder(99, 17))
			if len(sock.frames) != 2 || sock.opcodes[1] != opcode.CMSGMoveSetCanFlyAck {
				t.Fatal("first grounded clear did not write")
			}
			send(opcode.SMSGMoveSetCanFly, canFlyOrder(99, tc.set))
			if len(sock.frames) != 2 {
				t.Fatal("unsupported SET was acknowledged")
			}
			send(opcode.SMSGMoveUnsetCanFly, canFlyOrder(99, tc.clear))
			p.X += 0.75
			p.Time += 450
			wire, err := movementinfo.MoverFrame(99, p)
			if err != nil {
				t.Fatal(err)
			}
			send(opcode.MSGMoveHeartbeat, wire)
			if len(sock.frames) != 3 || sock.opcodes[2] != opcode.CMSGMoveSetCanFlyAck {
				t.Fatalf("fresh own ground frame after explicit clear%d gave no ACK; old clear17 was already completed; %d remaining, opcodes %v", tc.clear, len(c.e.canFly.pending), sock.opcodes)
			}
			_, n := movementinfo.CanonicalMover(sock.frames[2])
			counter := binary.LittleEndian.Uint32(sock.frames[2][n:])
			if counter != tc.clear {
				t.Fatalf("wrong clear counter %d", counter)
			}
		})
	}
}

func TestCanFlyClearNewOrderMayUseFirstActuallyReceivedOwnBody(t *testing.T) {
	c, sock := newBodyContinuitySession(t)
	canFlyPacket(t, c, opcode.SMSGLoginVerifyWorld, positionBody(429, 10, 20, 30, 0))
	for _, x := range []struct {
		op      uint16
		counter uint32
	}{{opcode.SMSGMoveUnsetCanFly, 17}, {opcode.SMSGMoveSetCanFly, 18}, {opcode.SMSGMoveUnsetCanFly, 19}} {
		if err := canFlyPacket(t, c, x.op, canFlyOrder(99, x.counter)); err != nil {
			t.Fatal(err)
		}
	}
	if len(sock.opcodes) != 0 || !c.e.canFly.supersededKnown || c.e.canFly.superseded.Counter != 17 {
		t.Fatal("unknown endpoint or old unentered order used", sock.opcodes)
	}
	if err := canFlyPacket(t, c, opcode.SMSGUpdateObject, bodyPlayerCreate(99, 14, 24, 33, 0)); err != nil {
		t.Fatal(err)
	}
	if len(sock.opcodes) != 1 || sock.opcodes[0] != opcode.CMSGMoveSetCanFlyAck {
		t.Fatal("first actual own body failed to serve new clear", sock.opcodes)
	}
}
