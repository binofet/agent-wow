package world

import (
	"context"
	"encoding/binary"
	"math"
	"testing"
	"time"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementflags"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
)

func TestLoginMountCollisionHeightBeforeRun(t *testing.T) {
	c, base := newBodyContinuitySession(t)
	conn := &rateTestConn{scopeWriteConn: base}
	c.e.s.conn = worldconn.New(conn)
	c.e.s.started = time.Now().Add(-time.Second)
	for _, p := range []struct {
		op   uint16
		body []byte
	}{
		{opcode.SMSGLoginVerifyWorld, positionBody(0, 10, 20, 30, 0)},
		{opcode.SMSGUpdateObject, bodyPlayerCreate(99, 10, 20, 30, 0)},
		{opcode.SMSGMoveUnsetCanFly, canFlyOrder(99, 1)},
	} {
		if err := canFlyPacket(t, c, p.op, p.body); err != nil {
			t.Fatal(err)
		}
	}
	if len(conn.opcodes) != 1 || conn.opcodes[0] != opcode.CMSGMoveSetCanFlyAck || c.e.ownMovementReport != nil {
		t.Fatal("expected only a written can-fly clear at login", conn.opcodes)
	}
	pos, known := movementinfo.ReadWaterWalkAcknowledgement(conn.frames[0], 99)
	if !known || pos.X != 10 || pos.Y != 20 || pos.Z != 30 {
		t.Fatal("wrong first physical body", pos)
	}
	pos.Time = 0
	height := rateTestOrder(99, opcode.SMSGMoveSetCollisionHgt, 2, 2.375)
	run := rateTestOrder(99, opcode.SMSGForceRunSpeedChange, 3, 14)
	c.observe(opcode.SMSGMoveSetCollisionHgt, height)
	c.observe(opcode.SMSGForceRunSpeedChange, run)
	pair := compressedBodyUpdates(t, bodyValuesBlock(99, 0x3b, 8|movementflags.Mounted), bodyValuesBlock(99, 0x45, 0x38da))
	c.e.observeTransportScope(opcode.SMSGCompressedUpdateObject, pair)
	p := &modv1.WorldPacket{Opcode: opcode.SMSGCompressedUpdateObject, Payload: pair, TransportScope: c.e.transport.snapshot()}
	if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != 1 {
		t.Fatal("incomplete World callback produced an ACK", err, conn.opcodes)
	}
	if got := c.deliver(p); got != modcb.BodyUpdateMountState {
		t.Fatal("missing paired mount classification", got)
	}
	if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != 3 ||
		conn.opcodes[1] != opcode.CMSGMoveSetCollisionHgtAck || conn.opcodes[2] != opcode.CMSGForceRunSpeedChangeAck || len(c.e.rates.pending) != 0 {
		t.Fatal("expected height and then run ACK", err, conn.opcodes, c.e.rateAckDiagnostic())
	}
	checkRateTestACK(t, conn.frames[1], 2, 2.375, pos)
	checkRateTestACK(t, conn.frames[2], 3, 14, pos)
	if c.e.ownMovementReport != nil {
		t.Fatal("protocol ACK became an ordinary movement report")
	}
	c.observe(opcode.SMSGMoveSetCollisionHgt, height)
	c.observe(opcode.SMSGForceRunSpeedChange, run)
	if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != 3 {
		t.Fatal("duplicate measurement orders were replayed", err, conn.opcodes)
	}
	pos.Flags = 1
	wire, err := movementinfo.MoverFrame(99, pos)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = c.e.writeContext(modsession.WithBodyInput(context.Background()), opcode.MSGMoveStartForward, wire, c.e.transport.snapshot()); err != nil {
		t.Fatal("subsequent fresh movement refused", err)
	}
}

func TestCollisionHeightNeedsExactOrderAndCurrentBody(t *testing.T) {
	for _, mode := range []string{"foreign", "noncanonical", "truncated", "trailing", "nonfinite", "negative", "control_loss", "partial", "shared_counter"} {
		t.Run(mode, func(t *testing.T) {
			c, conn, _ := rateTestSession(t, false)
			wire := rateTestOrder(99, opcode.SMSGMoveSetCollisionHgt, 4, 2.5)
			switch mode {
			case "foreign":
				wire = rateTestOrder(42, opcode.SMSGMoveSetCollisionHgt, 4, 2.5)
			case "noncanonical":
				wire = append([]byte{3, 99, 0}, wire[2:]...)
			case "truncated":
				wire = wire[:len(wire)-1]
			case "trailing":
				wire = append(wire, 1)
			case "nonfinite":
				binary.LittleEndian.PutUint32(wire[len(wire)-4:], math.Float32bits(float32(math.Inf(1))))
			case "negative":
				binary.LittleEndian.PutUint32(wire[len(wire)-4:], math.Float32bits(-1))
			case "shared_counter":
				c.observe(opcode.SMSGForceRunSpeedChange, rateTestOrder(99, opcode.SMSGForceRunSpeedChange, 4, 7))
				if err := c.e.flushMovementRates(); err != nil {
					t.Fatal(err)
				}
			}
			c.observe(opcode.SMSGMoveSetCollisionHgt, wire)
			count := len(conn.frames)
			if mode == "control_loss" {
				c.e.beforeScopedWrite = func() error {
					c.e.beforeScopedWrite = nil
					c.observe(opcode.SMSGClientControlUpdate, []byte{1, 99, 0})
					return nil
				}
			}
			conn.fail = mode == "partial"
			err := c.e.flushMovementRates()
			if mode == "partial" {
				if err == nil || !c.e.rates.entered || len(c.e.rates.pending) != 1 || len(conn.frames) != count+1 {
					t.Fatal("lost ambiguous height ACK", err, conn.opcodes)
				}
				conn.fail = false
				c.observe(opcode.SMSGForceRunSpeedChange, rateTestOrder(99, opcode.SMSGForceRunSpeedChange, 5, 14))
				if err = c.e.flushMovementRates(); err != nil || len(conn.frames) != count+1 || len(c.e.rates.pending) != 2 {
					t.Fatal("retried or overtook ambiguous height ACK", err)
				}
				return
			}
			if err != nil || len(conn.frames) != count || (len(c.e.rates.pending) != 0) != (mode == "control_loss") {
				t.Fatal("unexpected height admission", err, conn.opcodes, c.e.rateAckDiagnostic())
			}
		})
	}
}

func TestHeightAndTimeBroadcastsKeepForeignMotionSeparate(t *testing.T) {
	peer := uint64(0x0102)
	broadcast, err := movementinfo.MoverFrame(peer, movementinfo.Info{X: 6, Y: 7, Z: 8})
	if err != nil {
		t.Fatal(err)
	}
	broadcast = binary.LittleEndian.AppendUint32(broadcast, math.Float32bits(2.5))
	for _, tc := range []struct {
		op   uint16
		body []byte
	}{
		{opcode.MSGMoveTimeSkipped, binary.LittleEndian.AppendUint32(scopePackedGUID(peer), 17)},
		{opcode.SMSGMoveSetCollisionHgt, rateTestOrder(peer, opcode.SMSGMoveSetCollisionHgt, 19, 2.5)},
		{opcode.MSGMoveSetCollisionHgt, broadcast},
	} {
		if !transportClearlyForeign(tc.op, tc.body, 99) || transportClearlyForeign(tc.op, tc.body, peer) ||
			transportClearlyForeign(tc.op, tc.body, 0) || transportClearlyForeign(tc.op, tc.body[:len(tc.body)-1], 99) ||
			transportClearlyForeign(tc.op, append(append([]byte(nil), tc.body...), 0), 99) {
			t.Fatal("wrong subject or incomplete packet accepted", tc.op)
		}
		p := socketBodyUpdateProducer(tc.op, tc.body, peer)
		if !p.subjectKnown || !p.sameSelf || socketBodyUpdateProducer(tc.op, tc.body[:len(tc.body)-1], 99).subjectKnown {
			t.Fatal("incorrect subject diagnostic", tc.op, p)
		}
	}
	if !ownsMovementMeasurementAck(opcode.CMSGMoveSetCollisionHgtAck) ||
		ownsMovementMeasurementAck(opcode.SMSGMoveSetCollisionHgt) || ownsMovementMeasurementAck(opcode.MSGMoveSetCollisionHgt) {
		t.Fatal("height ACK ownership changed")
	}
}
