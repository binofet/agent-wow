package world

import (
	"context"
	"math"
	"strings"
	"testing"

	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// A body that was following (last own report a moving heartbeat) is rooted
// and slowed in the same fight. AzerothCore applies the movement frame of each
// written ROOT/UNROOT ACK (HandleMoveRootAck -> ProcessMovementInfo), so the
// written UNROOT ACK is the realm's current body. Speed orders received while
// rooted must be acknowledged from it after the unroot; otherwise rate ACKs
// wait for a fresh pose while every new movement waits for the rate ACKs.
func TestMovingBodyRootedAndSlowedAcknowledgesRatesAfterUnroot(t *testing.T) {
	c, conn, pos := rateTestSession(t, true)
	if err := canFlyPacket(t, c, opcode.SMSGForceMoveRoot, canFlyOrder(99, 17)); err != nil {
		t.Fatal(err)
	}
	c.observe(opcode.SMSGForceRunSpeedChange, rateTestOrder(99, opcode.SMSGForceRunSpeedChange, 18, 3.5))
	c.observe(opcode.SMSGForceWalkSpeedChange, rateTestOrder(99, opcode.SMSGForceWalkSpeedChange, 19, 1.25))
	if err := canFlyPacket(t, c, opcode.SMSGForceMoveUnroot, canFlyOrder(99, 20)); err != nil {
		t.Fatal(err)
	}
	if err := c.e.flushMovementRates(); err != nil {
		t.Fatal(err)
	}
	if len(c.e.rates.pending) != 0 {
		t.Fatal("rooted speed orders stranded after the unroot", c.e.rateAckDiagnostic(), conn.opcodes)
	}
	n := len(conn.frames)
	if n < 4 || conn.opcodes[n-2] != opcode.CMSGForceRunSpeedChangeAck || conn.opcodes[n-1] != opcode.CMSGForceWalkSpeedChangeAck {
		t.Fatal("rate ACKs missing or out of order", conn.opcodes)
	}
	// The ACKs report the point the server accepted with the unroot: the
	// measured coordinates with direction flags cleared, never a new pose.
	unroot := conn.frames[n-3]
	g, k := movementinfo.CanonicalMover(unroot)
	ack, _, err := movementinfo.DecodePrefix(unroot[k+4:])
	if g != 99 || err != nil || conn.opcodes[n-3] != opcode.CMSGForceMoveUnrootAck {
		t.Fatal("unroot ACK not the latest pose source", conn.opcodes, err)
	}
	stopped := pos
	stopped.Flags = 0
	stopped.Time = ack.Time
	if ack != stopped {
		t.Fatal("unroot ACK substituted a pose", ack, stopped)
	}
	checkRootRateACK(t, conn.frames[n-2], 18, 3.5, ack)
	checkRootRateACK(t, conn.frames[n-1], 19, 1.25, ack)
	// The live recovery: the moving report is closed by an ordinary STOP at
	// the realm's current point, which then seeds new stopped selection.
	stop := ack
	wire, _ := movementinfo.MoverFrame(99, stop)
	ctx := modsession.WithBodyInput(modsession.WithWriteOrigin(context.Background(), modsession.WriteOrigin{MovementAttempt: strings.Repeat("b", 64)}))
	if _, _, err := c.e.writeContext(ctx, opcode.MSGMoveStop, wire, c.e.transport.snapshot()); err != nil {
		t.Fatal("STOP after the acknowledged unroot refused", err)
	}
	if p, why := c.e.s.bodyInputReport(modsession.WithSettledBodySource(context.Background()), ""); p == nil || why != "" {
		t.Fatal("acknowledged unroot still strands new stopped selection", why)
	}
}

// While still rooted the ROOT ACK is not a ground source: speed orders wait
// for the unroot rather than reporting a rooted frame.
func TestRootedBodyHoldsRateAcksUntilUnroot(t *testing.T) {
	c, conn, _ := rateTestSession(t, true)
	if err := canFlyPacket(t, c, opcode.SMSGForceMoveRoot, canFlyOrder(99, 17)); err != nil {
		t.Fatal(err)
	}
	c.observe(opcode.SMSGForceRunSpeedChange, rateTestOrder(99, opcode.SMSGForceRunSpeedChange, 18, 3.5))
	count := len(conn.frames)
	if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != count || len(c.e.rates.pending) != 1 {
		t.Fatal("rooted frame used as a rate source", err, conn.opcodes)
	}
}

// Each rate ACK repeats the realm's current body (the written UNROOT ACK frame)
// with its own counter and value; only the client clock may differ.
func checkRootRateACK(t *testing.T, wire []byte, counter uint32, v float32, body movementinfo.Info) {
	t.Helper()
	c := teleportCursor{body: wire}
	if c.guid() != 99 || c.u32() != counter {
		t.Fatal("wrong ACK identity or counter")
	}
	i, n, err := movementinfo.DecodePrefix(wire[c.offset:])
	c.take(n)
	if err != nil || c.u32() != math.Float32bits(v) || !c.complete() {
		t.Fatal("invalid rate ACK", i, err)
	}
	i.Time = body.Time
	if i != body {
		t.Fatal("rate ACK substituted coordinates or mode", i, body)
	}
}
