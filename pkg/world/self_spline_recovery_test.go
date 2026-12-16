package world

import (
	"context"
	"encoding/binary"
	"math"
	"testing"
	"time"

	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// A public 3.3.5a SMSG_MONSTER_MOVE for the given mover. kind 1 is STOP and
// carries no tail; otherwise a linear path ends at the last point.
func selfMonsterMove(guid uint64, start [3]float32, id uint32, kind byte, flags, duration uint32, path ...[3]float32) []byte {
	b := append(scopePackedGUID(guid), 0)
	for _, v := range start {
		b = binary.LittleEndian.AppendUint32(b, math.Float32bits(v))
	}
	b = binary.LittleEndian.AppendUint32(b, id)
	b = append(b, kind)
	if kind == 1 {
		return b
	}
	b = binary.LittleEndian.AppendUint32(b, flags)
	b = binary.LittleEndian.AppendUint32(b, duration)
	b = binary.LittleEndian.AppendUint32(b, uint32(len(path)))
	if len(path) == 0 {
		return b
	}
	for _, v := range path[len(path)-1] {
		b = binary.LittleEndian.AppendUint32(b, math.Float32bits(v))
	}
	for range path[:len(path)-1] {
		b = binary.LittleEndian.AppendUint32(b, 0) // midpoint nodes
	}
	return b
}

func rootOrder(op uint16, counter uint32) (uint16, []byte) {
	return op, binary.LittleEndian.AppendUint32(scopePackedGUID(99), counter)
}

func controlUpdate(allowed byte) []byte { return append(scopePackedGUID(99), allowed) }

var fearEnd = [3]float32{-80.25, -430.5, -4.25}

// The 23:41 live sequence up to the moment control returns. The rate order
// (and the ROOT, when rooted) are held because the realm spline owns the body.
func fearedSession(t *testing.T, duration uint32, rooted bool) (*bodyContinuitySession, *rateTestConn, *time.Time) {
	t.Helper()
	c, conn, pos := rateTestSession(t, false)
	now := time.Now()
	c.e.latches.clock = func() time.Time { return now }
	knockbackToWorld(t, c, opcode.SMSGClientControlUpdate, controlUpdate(0))
	knockbackToWorld(t, c, opcode.SMSGMonsterMove, selfMonsterMove(99, [3]float32{pos.X, pos.Y, pos.Z}, 7, 0, 0, duration, fearEnd))
	if !c.e.transport.scope.GetSplineActive() || c.e.selfSpline == nil || !c.e.selfSpline.measured || c.e.selfSpline.recoverAt != nil {
		t.Fatal("self fear spline not tracked, or armed while control is with the realm")
	}
	knockbackToWorld(t, c, opcode.SMSGForceRunSpeedChange, rateTestOrder(99, opcode.SMSGForceRunSpeedChange, 41, 3.5))
	before := len(conn.frames)
	if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != before || len(c.e.rates.pending) != 1 {
		t.Fatal("rate order answered while the realm spline owns the body", err, c.e.rateAckDiagnostic())
	}
	knockbackToWorld(t, c, opcode.SMSGClientControlUpdate, controlUpdate(1))
	if rooted {
		op, body := rootOrder(opcode.SMSGForceMoveRoot, 42)
		knockbackToWorld(t, c, op, body)
		if len(conn.frames) != before || len(c.e.selfSpline.held) != 1 {
			t.Fatal("ROOT was answered without a MovementInfo, or not held", conn.opcodes)
		}
	}
	if c.e.selfSpline.recoverAt == nil {
		t.Fatal("restored control did not arm the recovery")
	}
	return c, conn, &now
}

func expireSelfSpline(c *bodyContinuitySession, now *time.Time) {
	c.e.selfSpline.at = time.Now().Add(-5 * time.Second)
	*now = now.Add(5 * time.Second)
}

func recoveryWrites(t *testing.T, conn *rateTestConn, count int, want ...uint32) {
	t.Helper()
	got := conn.opcodes[len(conn.opcodes)-(len(conn.frames)-count):]
	if len(got) != len(want) {
		t.Fatal("unexpected recovery writes", got)
	}
	for n := range want {
		if got[n] != want[n] {
			t.Fatal("unexpected recovery writes", got)
		}
	}
}

func checkTerminalStop(t *testing.T, wire []byte, flags uint32) movementinfo.Info {
	t.Helper()
	stop, ok := movementinfo.OwnFrame(wire, 99)
	if !ok || stop.X != fearEnd[0] || stop.Y != fearEnd[1] || stop.Z != fearEnd[2] || stop.Flags != flags || stop.JumpPresent {
		t.Fatal("terminal frame is not a STOP at the realm's endpoint", stop)
	}
	return stop
}

// Same as checkRateTestACK, but the ACK may share the source's clock tick.
func checkSplineRateAck(t *testing.T, wire []byte, counter uint32, v float32, pos movementinfo.Info) {
	t.Helper()
	c := teleportCursor{body: wire}
	if c.guid() != 99 || c.u32() != counter {
		t.Fatal("speed ACK counter was synthesized or advanced")
	}
	i, n, err := movementinfo.DecodePrefix(wire[c.offset:])
	c.take(n)
	if err != nil || c.u32() != math.Float32bits(v) || !c.complete() {
		t.Fatal("invalid speed ACK", i, err)
	}
	pos.Time = i.Time
	if i != pos {
		t.Fatal("speed ACK substituted coordinates or mode", i, pos)
	}
}

func checkRootAck(t *testing.T, wire []byte, counter uint32, flags uint32) movementinfo.Info {
	t.Helper()
	cur := teleportCursor{body: wire}
	if cur.guid() != 99 || cur.u32() != counter {
		t.Fatal("root ACK counter was synthesized or advanced")
	}
	i, ok := movementinfo.ReadRootAcknowledgement(wire, 99)
	if !ok || i.X != fearEnd[0] || i.Y != fearEnd[1] || i.Z != fearEnd[2] || i.Flags != flags {
		t.Fatal("root ACK left the terminal frame", i)
	}
	return i
}

// Live 23:41: speed orders, control lost, fear spline, control back, ROOT,
// later UNROOT. The rooted terminal STOP releases the spline, the held ROOT
// and the later UNROOT are answered with their exact counters, and the speed
// order is answered from the UNROOT ACK as for any other root.
func TestFearSplineFinishesAtEndpointAndAnswersHeldOrders(t *testing.T) {
	c, conn, now := fearedSession(t, 20, true)
	count := len(conn.frames)
	if err := c.e.recoverStalledSelfSpline(); err != nil || len(conn.frames) != count {
		t.Fatal("recovered before the advertised duration and grace", err, conn.opcodes)
	}
	expireSelfSpline(c, now)
	if err := c.e.recoverStalledSelfSpline(); err != nil {
		t.Fatal(err)
	}
	recoveryWrites(t, conn, count, opcode.MSGMoveStop, opcode.CMSGForceMoveRootAck)
	checkTerminalStop(t, conn.frames[count], 0x800)
	checkRootAck(t, conn.frames[count+1], 42, 0x800)
	if c.e.transport.scope.GetSplineActive() || c.e.selfSpline != nil {
		t.Fatal("spline still owns the body")
	}
	if r := c.e.ownMovementReport; r.GetOpcode() != opcode.MSGMoveStop {
		t.Fatal("terminal STOP is not the engine's own ACK source")
	}
	checkRecoveredPoseNotObserved(t, c, "self_spline_recovery_endpoint", fearEnd)
	op, body := rootOrder(opcode.SMSGForceMoveUnroot, 43)
	knockbackToWorld(t, c, op, body)
	if len(conn.frames) != count+3 || conn.opcodes[len(conn.opcodes)-1] != opcode.CMSGForceMoveUnrootAck {
		t.Fatal("UNROOT after recovery was not acknowledged", conn.opcodes)
	}
	unrooted := checkRootAck(t, conn.frames[count+2], 43, 0)
	if err := c.e.flushMovementRates(); err != nil || len(c.e.rates.pending) != 0 || len(conn.frames) != count+4 {
		t.Fatal("held speed order not answered after UNROOT", err, c.e.rateAckDiagnostic())
	}
	checkSplineRateAck(t, conn.frames[count+3], 41, 3.5, unrooted)
	// Nothing is ever written twice.
	if err := c.e.recoverStalledSelfSpline(); err != nil || len(conn.frames) != count+4 {
		t.Fatal("recovery wrote again", err, conn.opcodes)
	}
	// World independently infers the same endpoint once the duration passed.
	time.Sleep(30 * time.Millisecond)
	w, err := c.w.Snapshot(context.Background(), &worldv1.SnapshotRequest{})
	if err != nil {
		t.Fatal(err)
	}
	self := w.GetSelf()
	if !self.GetPositionKnown() || !self.GetPositionInferred() || self.GetX() != fearEnd[0] || self.GetY() != fearEnd[1] {
		t.Fatal("World does not report the inferred endpoint", self.GetPositionKnown(), self.GetPositionInferred(), self.GetX(), self.GetY())
	}
	// Still a computed point after the UNROOT and speed ACKs.
	checkRecoveredPoseNotObserved(t, c, "self_spline_recovery_endpoint", fearEnd)
}

// The recovery's STOP is a computed point the realm has not echoed. Modules
// never read it as an own movement report (which go_to settlement and range
// checks treat as the body's written pose), World keeps the position inferred
// until a realm frame arrives, and movement health names its own source.
func checkRecoveredPoseNotObserved(t *testing.T, c *bodyContinuitySession, source string, point [3]float32) {
	t.Helper()
	c.e.publishTransportScope()
	if r := c.e.s.OwnMovementReport(); r != nil {
		t.Fatal("recovery STOP published as an observed own movement report", r.GetOpcode())
	}
	if got := c.e.writtenFrameSource(c.e.lastWrittenPose.packet); got != source {
		t.Fatal("recovery STOP frame source", got, "want", source)
	}
	w, err := c.w.Snapshot(context.Background(), &worldv1.SnapshotRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if self := w.GetSelf(); self.GetPositionKnown() && !self.GetPositionInferred() && self.GetX() == point[0] && self.GetY() == point[1] {
		t.Fatal("World reports the recovery point as a received position", self.GetX(), self.GetY())
	}
}

// Without a ROOT the same STOP is a plain ground frame and answers the held
// speed order at once.
func TestFearSplineUnrootedAnswersSpeedOrderFromTerminalStop(t *testing.T) {
	c, conn, now := fearedSession(t, 20, false)
	count := len(conn.frames)
	expireSelfSpline(c, now)
	if err := c.e.recoverStalledSelfSpline(); err != nil {
		t.Fatal(err)
	}
	recoveryWrites(t, conn, count, opcode.MSGMoveStop, uint32(opcode.CMSGForceRunSpeedChangeAck))
	stop := checkTerminalStop(t, conn.frames[count], 0)
	checkSplineRateAck(t, conn.frames[count+1], 41, 3.5, stop)
	if len(c.e.rates.pending) != 0 || c.e.transport.scope.GetSplineActive() {
		t.Fatal("speed order or spline still held", c.e.rateAckDiagnostic())
	}
	if err := c.e.recoverStalledSelfSpline(); err != nil || len(conn.frames) != count+2 {
		t.Fatal("recovery wrote again", err, conn.opcodes)
	}
}

func TestFearSplineRecoveryRefusals(t *testing.T) {
	for _, tc := range []string{"control_lost", "within_duration", "stop_header", "newer_spline", "new_world", "logout"} {
		t.Run(tc, func(t *testing.T) {
			c, conn, now := fearedSession(t, 60000, true)
			switch tc {
			case "control_lost":
				knockbackToWorld(t, c, opcode.SMSGClientControlUpdate, controlUpdate(0))
				expireSelfSpline(c, now)
				if c.e.selfSpline.recoverAt != nil {
					t.Fatal("recovery armed while control is with the realm")
				}
			case "within_duration":
				// The 60 s spline is still running; its deadline holds.
			case "stop_header":
				expireSelfSpline(c, now)
				knockbackToWorld(t, c, opcode.SMSGMonsterMove, selfMonsterMove(99, fearEnd, 8, 1, 0, 0))
				if c.e.selfSpline != nil || c.e.transport.scope.GetSplineActive() {
					t.Fatal("STOP header did not end the tracked spline")
				}
			case "newer_spline":
				expireSelfSpline(c, now)
				knockbackToWorld(t, c, opcode.SMSGMonsterMove, selfMonsterMove(99, fearEnd, 9, 0, 0, 60000, [3]float32{1, 2, 3}))
				if c.e.selfSpline == nil || time.Since(c.e.selfSpline.at) > time.Second || !c.e.selfSpline.controlLost {
					t.Fatal("newer spline did not restart the deadline with its control history")
				}
			case "new_world":
				expireSelfSpline(c, now)
				knockbackToWorld(t, c, opcode.SMSGNewWorld, positionBody(429, 1, 2, 3, 0))
			case "logout":
				expireSelfSpline(c, now)
				c.e.logout = &logoutOperation{done: make(chan struct{})}
			}
			before := len(conn.frames)
			if err := c.e.recoverStalledSelfSpline(); err != nil || len(conn.frames) != before {
				t.Fatal("recovery wrote for a body it must not move", err, conn.opcodes[before:])
			}
			for _, f := range conn.opcodes[before:] {
				if f == opcode.MSGMoveStop {
					t.Fatal("extra terminal frame", conn.opcodes)
				}
			}
		})
	}
}

// Without a fully parsed tail the duration and endpoint are unknown: the
// bounded deadline applies and the body stays at the realm's own start point.
func TestFearSplineUnmeasuredFallsBackToHeaderStart(t *testing.T) {
	c, conn, pos := rateTestSession(t, false)
	knockbackToWorld(t, c, opcode.SMSGClientControlUpdate, controlUpdate(0))
	start := [3]float32{pos.X + 2, pos.Y, pos.Z}
	wire := selfMonsterMove(99, start, 7, 0, 0, 1500, fearEnd)
	knockbackToWorld(t, c, opcode.SMSGMonsterMove, wire[:24]) // header and flags only
	r := c.e.selfSpline
	if r == nil || r.measured || r.due != selfSplineUnmeasuredRecovery {
		t.Fatal("truncated tail was treated as measured", r)
	}
	knockbackToWorld(t, c, opcode.SMSGClientControlUpdate, controlUpdate(1))
	before := len(conn.frames)
	r.at = time.Now().Add(-selfSplineUnmeasuredRecovery + time.Second)
	if err := c.e.recoverStalledSelfSpline(); err != nil || len(conn.frames) != before {
		t.Fatal("unmeasured spline recovered before its bound", err)
	}
	r.at = time.Now().Add(-selfSplineUnmeasuredRecovery)
	if err := c.e.recoverStalledSelfSpline(); err != nil || len(conn.frames) != before+1 {
		t.Fatal("unmeasured spline never recovered", err, conn.opcodes)
	}
	stop, ok := movementinfo.OwnFrame(conn.frames[before], 99)
	if !ok || stop.X != start[0] || stop.Y != start[1] || stop.Z != start[2] || stop.Flags != 0 {
		t.Fatal("fallback left the realm's proven start point", stop)
	}
	checkRecoveredPoseNotObserved(t, c, "self_spline_recovery_start", start)
}

// A flying, parabolic, animated or transport spline has no resting ground
// point: a ground STOP anywhere on it could leave the body mid-air or off the
// transport. The recovery is never armed, whatever the control history.
func TestFearSplineNonGroundSplineNeverRecovers(t *testing.T) {
	for _, flags := range []uint32{0x2000, 0x800, 0x200000, 0x02000000} {
		c, conn, pos := rateTestSession(t, false)
		knockbackToWorld(t, c, opcode.SMSGClientControlUpdate, controlUpdate(0))
		knockbackToWorld(t, c, opcode.SMSGMonsterMove, selfMonsterMove(99, [3]float32{pos.X, pos.Y, pos.Z}, 7, 0, flags, 20, fearEnd))
		if !c.e.transport.scope.GetSplineActive() || c.e.selfSpline != nil {
			t.Fatalf("flags %#x: non-ground spline armed a recovery", flags)
		}
		knockbackToWorld(t, c, opcode.SMSGClientControlUpdate, controlUpdate(1))
		before := len(conn.frames)
		if err := c.e.recoverStalledSelfSpline(); err != nil || len(conn.frames) != before {
			t.Fatalf("flags %#x: recovery wrote %v %v", flags, err, conn.opcodes[before:])
		}
	}
}

func TestFearSplineHeaderParsesLinearAndCatmullRomEndpoints(t *testing.T) {
	start := [3]float32{10, 20, 30}
	_, end, facing, facingKnown, d, dk, ek, _, _ := parseSelfSplineHeader(selfMonsterMove(99, start, 1, 0, 0x1000, 900, [3]float32{11, 21, 30}, [3]float32{14, 20, 30}))
	if !dk || d != 900 || !ek || end != [3]float32{14, 20, 30} || !facingKnown {
		t.Fatal("linear tail", end, d, dk, ek)
	}
	_ = facing
	b := append(scopePackedGUID(99), 0)
	for _, v := range start {
		b = binary.LittleEndian.AppendUint32(b, math.Float32bits(v))
	}
	b = binary.LittleEndian.AppendUint32(b, 1)
	b = append(b, 0)
	b = binary.LittleEndian.AppendUint32(b, 0x40000)
	b = binary.LittleEndian.AppendUint32(b, 700)
	b = binary.LittleEndian.AppendUint32(b, 2)
	for _, v := range []float32{12, 20, 30, 12, 25, 30} {
		b = binary.LittleEndian.AppendUint32(b, math.Float32bits(v))
	}
	_, end, facing, facingKnown, d, dk, ek, _, _ = parseSelfSplineHeader(b)
	if !dk || d != 700 || !ek || end != [3]float32{12, 25, 30} || !facingKnown || math.Abs(float64(facing)-math.Pi/2) > 1e-6 {
		t.Fatal("catmullrom tail", end, facing, d, dk, ek)
	}
	// A flying (airborne) path has no resting ground endpoint.
	b = selfMonsterMove(99, start, 1, 0, 0x2000, 700)
	if _, _, _, _, _, _, ek, _, _ = parseSelfSplineHeader(append(b[:len(b)-4], 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0)); ek {
		t.Fatal("flying spline endpoint treated as ground")
	}
}
