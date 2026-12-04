package world

import (
	"context"
	"encoding/binary"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
	"strings"
	"testing"
)

func TestWaterWalkingOrdersAutomaticallyReleaseRateAcks(t *testing.T) {
	for _, tc := range []struct {
		name   string
		op     uint16
		moving bool
	}{{"land stationary", opcode.SMSGMoveLandWalk, false}, {"land moving", opcode.SMSGMoveLandWalk, true}, {"water stationary", opcode.SMSGMoveWaterWalk, false}, {"water moving", opcode.SMSGMoveWaterWalk, true}} {
		t.Run(tc.name, func(t *testing.T) {
			c, conn, pos := rateTestSession(t, tc.moving)
			prior := proto.Clone(c.e.ownMovementReport)
			if err := canFlyPacket(t, c, tc.op, canFlyOrder(99, 17)); err != nil {
				t.Fatal(err)
			}
			c.observe(opcode.SMSGForceRunSpeedChange, rateTestOrder(99, opcode.SMSGForceRunSpeedChange, 18, 7))
			if err := c.e.flushMovementRates(); err != nil {
				t.Fatal(err)
			}
			if len(conn.frames) != 3 || conn.opcodes[1] != opcode.CMSGMoveWaterWalkAck || conn.opcodes[2] != opcode.CMSGForceRunSpeedChangeAck {
				t.Fatal("required mode/rate ACKs stranded", conn.opcodes, c.e.rateAckDiagnostic())
			}
			b := conn.frames[1]
			g, n := movementinfo.CanonicalMover(b)
			info, k, err := movementinfo.DecodePrefix(b[n+4:])
			if g != 99 || binary.LittleEndian.Uint32(b[n:]) != 17 || err != nil || n+4+k+4 != len(b) || binary.LittleEndian.Uint32(b[n+4+k:]) != 0 {
				t.Fatal("bad physical mode ACK")
			}
			if tc.op == opcode.SMSGMoveWaterWalk {
				pos.Flags |= 0x10000000
			} else {
				pos.Flags &^= 0x10000000
			}
			clock := info.Time
			info.Time = pos.Time
			if clock == pos.Time || info != pos {
				t.Fatal("mode ACK invented a pose", info, pos)
			}
			checkRateTestACK(t, conn.frames[2], 18, 7, pos)
			if !proto.Equal(c.e.ownMovementReport, prior) || len(c.e.rates.pending) != 0 {
				t.Fatal("replaced gameplay receipt or retained completed rate")
			}
		})
	}
}

func TestWaterWalkingGuardsAndUnknownCustody(t *testing.T) {
	for _, kind := range []string{"foreign", "malformed", "control", "root", "flight", "visit", "partial movement", "partial ACK"} {
		t.Run(kind, func(t *testing.T) {
			c, conn, pos := rateTestSession(t, false)
			mover := uint64(99)
			body := canFlyOrder(mover, 17)
			if kind == "foreign" {
				body = canFlyOrder(42, 17)
			}
			if kind == "malformed" {
				body = []byte{3, 99, 0, 17, 0, 0, 0}
			}
			if kind == "partial movement" {
				conn.fail = true
				b, _ := movementinfo.MoverFrame(99, pos)
				_, _, _ = c.e.writeContext(modsession.WithBodyInput(context.Background()), opcode.MSGMoveHeartbeat, b, c.e.transport.snapshot())
				conn.fail = false
			}
			if err := canFlyPacket(t, c, opcode.SMSGMoveLandWalk, body); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "control":
				if err := canFlyPacket(t, c, opcode.SMSGClientControlUpdate, []byte{1, 99, 0}); err != nil {
					t.Fatal(err)
				}
			case "root":
				if err := canFlyPacket(t, c, opcode.SMSGForceMoveRoot, canFlyOrder(99, 18)); err != nil {
					t.Fatal(err)
				}
			case "flight":
				if err := canFlyPacket(t, c, opcode.SMSGMoveSetCanFly, canFlyOrder(99, 18)); err != nil {
					t.Fatal(err)
				}
			case "visit":
				if err := canFlyPacket(t, c, opcode.SMSGTransferPending, binary.LittleEndian.AppendUint32(nil, 1)); err != nil {
					t.Fatal(err)
				}
			}
			c.observe(opcode.SMSGForceRunSpeedChange, rateTestOrder(99, opcode.SMSGForceRunSpeedChange, 19, 7))
			before := len(conn.frames)
			if kind == "partial ACK" {
				conn.fail = true
			}
			err := c.e.flushMovementRates()
			if kind == "foreign" {
				if err != nil || len(conn.frames) != before+1 || conn.opcodes[len(conn.opcodes)-1] != opcode.CMSGForceRunSpeedChangeAck {
					t.Fatal("foreign mode changed own ACK", err, conn.opcodes)
				}
				return
			}
			if kind == "partial ACK" {
				if err == nil || !c.e.waterWalk.entered || len(c.e.waterWalk.pending) != 1 {
					t.Fatal("partial ACK lost custody", err)
				}
				conn.fail = false
				written := len(conn.frames)
				if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != written || len(c.e.rates.pending) != 1 {
					t.Fatal("replayed entered ACK or passed it with a speed ACK", err)
				}
				return
			}
			if err != nil || len(conn.frames) != before {
				t.Fatal("unsafe mode wrote", kind, err, conn.opcodes)
			}
		})
	}
}

func TestWaterWalkFreshSettledSourceDoesNotRestoreOldInput(t *testing.T) {
	c, conn, pos := rateTestSession(t, false)
	prior := c.e.s.OwnMovementReport()
	if err := canFlyPacket(t, c, opcode.SMSGMoveLandWalk, canFlyOrder(99, 17)); err != nil {
		t.Fatal(err)
	}
	c.observe(opcode.SMSGForceRunSpeedChange, rateTestOrder(99, opcode.SMSGForceRunSpeedChange, 18, 7))
	if err := c.e.flushMovementRates(); err != nil {
		t.Fatal(err)
	}
	if got, why := c.e.s.bodyInputReport(modsession.WithSettledBodySource(context.Background()), ""); !proto.Equal(got, prior) || why != "" {
		t.Fatal("new stationary selection stranded", why)
	}
	if got, why := c.e.s.bodyInputReport(modsession.WithSelfBodyInput(context.Background()), strings.Repeat("a", 64)); got != nil || why == "" {
		t.Fatal("old input revived", why)
	}
	pos.Flags = 1
	body, _ := movementinfo.MoverFrame(99, pos)
	if _, _, err := c.e.writeContext(modsession.WithBodyInput(context.Background()), opcode.MSGMoveStartForward, body, c.e.transport.snapshot()); err != nil || len(conn.frames) != 4 {
		t.Fatal("fresh selection could not write", err, conn.opcodes)
	}
}

func TestWaterWalkDuplicatesAndLaterModeRemainOrdered(t *testing.T) {
	c, conn, pos := rateTestSession(t, false)
	for _, op := range []uint16{opcode.SMSGMoveWaterWalk, opcode.SMSGMoveLandWalk} {
		counter := uint32(17)
		if op == opcode.SMSGMoveLandWalk {
			counter = 19
		}
		if err := canFlyPacket(t, c, op, canFlyOrder(99, counter)); err != nil {
			t.Fatal(err)
		}
		c.observe(opcode.SMSGForceRunSpeedChange, rateTestOrder(99, opcode.SMSGForceRunSpeedChange, counter+1, 7))
		if err := c.e.flushMovementRates(); err != nil {
			t.Fatal(err)
		}
		before := len(conn.frames)
		if err := canFlyPacket(t, c, op, canFlyOrder(99, counter)); err != nil {
			t.Fatal(err)
		}
		if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != before {
			t.Fatal("replayed completed mode", err)
		}
	}
	if len(conn.frames) != 5 {
		t.Fatal("lost distinct later mode/rate", conn.opcodes)
	}
	checkRateTestACK(t, conn.frames[4], 20, 7, pos)
}

func TestChangedWaterModeCannotRestoreOriginalSettledReport(t *testing.T) {
	for _, enable := range []bool{false, true} {
		c, conn, pos := rateTestSession(t, false)
		op := uint16(opcode.SMSGMoveWaterWalk)
		if !enable {
			pos.Flags = 0x10000000
			body, _ := movementinfo.MoverFrame(99, pos)
			if _, _, err := c.e.writeContext(modsession.WithBodyInput(context.Background()), opcode.MSGMoveStop, body, c.e.transport.snapshot()); err != nil {
				t.Fatal(err)
			}
			op = opcode.SMSGMoveLandWalk
		}
		prior := c.e.s.OwnMovementReport()
		before := len(conn.frames)
		if err := canFlyPacket(t, c, op, canFlyOrder(99, 17)); err != nil {
			t.Fatal(err)
		}
		c.observe(opcode.SMSGForceRunSpeedChange, rateTestOrder(99, opcode.SMSGForceRunSpeedChange, 18, 7))
		if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != before+2 {
			t.Fatal("changed mode did not ACK from actual pose", err)
		}
		if p, why := c.e.s.bodyInputReport(modsession.WithSettledBodySource(context.Background()), ""); p != nil || why == "" {
			t.Fatal("changing mode restored original settled source", why)
		}
		if !proto.Equal(prior, c.e.ownMovementReport) {
			t.Fatal("changed mode rewrote gameplay receipt")
		}
	}
}

func TestWaterWalkHeldThroughRootAcknowledgesAfterCurrentUnroot(t *testing.T) {
	c, conn, _ := rateTestSession(t, false)
	if err := canFlyPacket(t, c, opcode.SMSGForceMoveRoot, canFlyOrder(99, 17)); err != nil {
		t.Fatal(err)
	}
	if err := canFlyPacket(t, c, opcode.SMSGMoveLandWalk, canFlyOrder(99, 18)); err != nil {
		t.Fatal(err)
	}
	c.observe(opcode.SMSGForceRunSpeedChange, rateTestOrder(99, opcode.SMSGForceRunSpeedChange, 19, 7))
	count := len(conn.frames)
	if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != count {
		t.Fatal("root did not hold mode ACK", err)
	}
	if err := canFlyPacket(t, c, opcode.SMSGForceMoveUnroot, canFlyOrder(99, 20)); err != nil {
		t.Fatal(err)
	}
	if err := c.e.flushMovementRates(); err != nil || len(c.e.waterWalk.pending) != 0 || len(c.e.rates.pending) != 0 {
		t.Fatal("current known root return stranded required ACKs", err, c.e.rateAckDiagnostic())
	}
	if p, why := c.e.s.bodyInputReport(modsession.WithSettledBodySource(context.Background()), ""); p == nil || why != "" {
		t.Fatal("fully acknowledged unchanged root/land mode stranded new stopped selection", why)
	}
}
