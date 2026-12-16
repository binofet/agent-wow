package world

import (
	"testing"

	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

var stopPoint = [3]float32{-78.5, -428.25, -4.25}

func stopHeader() []byte { return selfMonsterMove(99, stopPoint, 8, 1, 0, 0) }

func checkStopAt(t *testing.T, wire []byte, flags uint32) {
	t.Helper()
	i, ok := movementinfo.OwnFrame(wire, 99)
	if !ok || i.X != stopPoint[0] || i.Y != stopPoint[1] || i.Z != stopPoint[2] || i.Flags != flags || i.JumpPresent {
		t.Fatal("terminal frame is not a STOP at the realm's stop point", i)
	}
}

// Live DMW 2026-12-16 02:13:46-02:22, tank guid 91: 30 s after a recovered
// fear a second self spline was ended by the realm's own STOP header. The
// header began a new spline revision, so no own pose matched the scope:
// speed orders stayed pending ("source=own_source_scope_mismatch") and every
// movement was refused until a restart. Once control is the client's, one
// STOP is written at the realm's stop point and the held orders answered.
func TestRealmStopHeaderReleasesTheBodyAtItsStopPoint(t *testing.T) {
	for _, rooted := range []bool{false, true} {
		c, conn, _ := fearedSession(t, 60000, rooted)
		count := len(conn.frames)
		knockbackToWorld(t, c, opcode.SMSGMonsterMove, stopHeader())
		if c.e.transport.scope.GetSplineActive() || c.e.selfSpline == nil || !c.e.selfSpline.stopped {
			t.Fatal("realm STOP header not tracked for recovery")
		}
		if err := c.e.recoverStalledSelfSpline(); err != nil {
			t.Fatal(err)
		}
		if rooted {
			recoveryWrites(t, conn, count, opcode.MSGMoveStop, opcode.CMSGForceMoveRootAck)
			checkStopAt(t, conn.frames[count], 0x800)
		} else {
			recoveryWrites(t, conn, count, opcode.MSGMoveStop, uint32(opcode.CMSGForceRunSpeedChangeAck))
			checkStopAt(t, conn.frames[count], 0)
			if len(c.e.rates.pending) != 0 {
				t.Fatal("speed order still pending", c.e.rateAckDiagnostic())
			}
		}
		if got := c.e.writtenFrameSource(c.e.lastWrittenPose.packet); got != "self_spline_recovery_stop_point" {
			t.Fatal("recovery STOP frame source", got)
		}
		if err := c.e.recoverStalledSelfSpline(); err != nil || c.e.selfSpline != nil {
			t.Fatal("recovery still pending after its write", err)
		}
		if _, _, reason := c.e.rateBodySourceReason(); !rooted && reason != "ready" {
			t.Fatal("no own source after the recovery", reason)
		}
	}
}

// The STOP header arrives while the realm still holds control (stun after
// fear): nothing is written until control returns, then the same STOP.
func TestRealmStopHeaderWaitsForControl(t *testing.T) {
	c, conn, _ := fearedSession(t, 60000, false)
	knockbackToWorld(t, c, opcode.SMSGClientControlUpdate, controlUpdate(0))
	knockbackToWorld(t, c, opcode.SMSGMonsterMove, stopHeader())
	count := len(conn.frames)
	if err := c.e.recoverStalledSelfSpline(); err != nil || len(conn.frames) != count || c.e.selfSpline == nil {
		t.Fatal("wrote while the realm holds control", err, conn.opcodes[count:])
	}
	knockbackToWorld(t, c, opcode.SMSGClientControlUpdate, controlUpdate(1))
	// Returned control arms it at once; the owner loop may already have run it.
	if err := c.e.recoverStalledSelfSpline(); err != nil {
		t.Fatal(err)
	}
	recoveryWrites(t, conn, count, opcode.MSGMoveStop, uint32(opcode.CMSGForceRunSpeedChangeAck))
	checkStopAt(t, conn.frames[count], 0)
}

// An own movement write after the STOP header already gives the body a
// source in the new scope: the recovery never writes over it.
func TestRealmStopHeaderSupersededByOwnWrite(t *testing.T) {
	c, conn, _ := fearedSession(t, 60000, false)
	knockbackToWorld(t, c, opcode.SMSGMonsterMove, stopHeader())
	// An own write records its pose in the new scope.
	c.e.s.mu.Lock()
	c.e.lastWrittenPose.packet = &modv1.WorldPacket{Opcode: uint32(opcode.MSGMoveStartForward), TransportScope: c.e.transport.snapshot()}
	c.e.s.mu.Unlock()
	count := len(conn.frames)
	if err := c.e.recoverStalledSelfSpline(); err != nil || len(conn.frames) != count || c.e.selfSpline != nil {
		t.Fatal("recovery wrote after an own write superseded it", err, conn.opcodes[count:])
	}
}

// A self spline the realm cuts short while control was never withdrawn (a
// Charge or jump): a real client with control and nothing pending writes
// nothing after the STOP header.
func controlledSplineStopped(t *testing.T) (*bodyContinuitySession, *rateTestConn) {
	t.Helper()
	c, conn, pos := rateTestSession(t, false)
	knockbackToWorld(t, c, opcode.SMSGMonsterMove, selfMonsterMove(99, [3]float32{pos.X, pos.Y, pos.Z}, 7, 0, 0, 60000, fearEnd))
	knockbackToWorld(t, c, opcode.SMSGMonsterMove, stopHeader())
	return c, conn
}

func TestRealmStopHeaderWithControlAndNothingPendingWritesNothing(t *testing.T) {
	c, conn := controlledSplineStopped(t)
	count := len(conn.frames)
	r := c.e.selfSpline
	if r != nil && (r.controlLost || r.recoverAt != nil) {
		t.Fatal("STOP header with control never lost armed a recovery")
	}
	if err := c.e.recoverStalledSelfSpline(); err != nil || len(conn.frames) != count {
		t.Fatal("wrote after a STOP header with control never lost", err, conn.opcodes[count:])
	}
}

func TestRealmStopHeaderWithControlAnswersAWaitingRootOrder(t *testing.T) {
	c, conn := controlledSplineStopped(t)
	count := len(conn.frames)
	op, body := rootOrder(opcode.SMSGForceMoveRoot, 42)
	knockbackToWorld(t, c, op, body)
	if c.e.selfSpline == nil || len(c.e.selfSpline.held) != 1 || c.e.selfSpline.recoverAt == nil {
		t.Fatal("ROOT after the STOP header not held for an own source")
	}
	if err := c.e.recoverStalledSelfSpline(); err != nil {
		t.Fatal(err)
	}
	recoveryWrites(t, conn, count, opcode.MSGMoveStop, opcode.CMSGForceMoveRootAck)
}
