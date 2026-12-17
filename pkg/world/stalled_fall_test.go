package world

import (
	"context"
	"encoding/binary"
	"math"
	"strings"
	"testing"
	"time"

	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// fallingPlayerCreate is bodyPlayerCreate with the realm's retained airborne
// frame: forward+falling (0x1001) and its jump block, as the DMW tank's create
// block read after a reconnect (live 2026-12-15 20:32).
func fallingPlayerCreate(guid byte, x, y, z, o float32) []byte {
	b := binary.LittleEndian.AppendUint32(nil, 1)
	b = append(b, 3, 1, guid, 4, 0x20, 0)
	b = binary.LittleEndian.AppendUint32(b, 0x1001)
	b = append(b, 0, 0)
	b = binary.LittleEndian.AppendUint32(b, 123)
	for _, v := range []float32{x, y, z, o} {
		b = binary.LittleEndian.AppendUint32(b, math.Float32bits(v))
	}
	b = binary.LittleEndian.AppendUint32(b, 250)
	for _, v := range []float32{-7.955547, 0, 1, 7} {
		b = binary.LittleEndian.AppendUint32(b, math.Float32bits(v))
	}
	for _, v := range []float32{2.5, 7, 4.5, 4.7, 2.5, 7, 4.5, 3.14, 3.14} {
		b = binary.LittleEndian.AppendUint32(b, math.Float32bits(v))
	}
	b = append(b, 2)
	for _, v := range []uint32{1 << 0x18, (1 << (0x3b - 32)) | 1, 100, 100, 8} {
		b = binary.LittleEndian.AppendUint32(b, v)
	}
	return b
}

func dueStalledFall(t *testing.T, c *bodyContinuitySession) {
	t.Helper()
	if _, stalled := c.e.stalledFallDelay(time.Now()); !stalled {
		t.Fatal("airborne own frame not recognized as a stalled fall")
	}
	c.e.fall.since = time.Now().Add(-stalledFallGrace)
}

func TestReconnectedBodyLandsTheRealmsRetainedFall(t *testing.T) {
	c, conn := newBodyContinuitySession(t)
	c.e.s.started = time.Now().Add(-time.Second)
	c.w.ConfigureSession(knockbackTestClient{c, true})
	knockbackToWorld(t, c, opcode.SMSGLoginVerifyWorld, positionBody(429, -64.5, 185.7, -2.93, 0))
	knockbackToWorld(t, c, opcode.SMSGUpdateObject, fallingPlayerCreate(99, -64.5, 185.7, -2.93, 1.4))
	before, err := c.w.Snapshot(context.Background(), &worldv1.SnapshotRequest{})
	if err != nil || before.GetSelf().GetMovementFlags() != 0x1001 {
		t.Fatal("realm fall not observed", err, before.GetSelf())
	}
	knockbackToWorld(t, c, opcode.SMSGForceRunSpeedChange, rateTestOrder(99, opcode.SMSGForceRunSpeedChange, 3, 3.5))
	if err := c.e.flushMovementRates(); err != nil || len(c.e.rates.pending) != 1 {
		t.Fatal("airborne retained frame answered a realm order", err, conn.opcodes)
	}
	if _, stalled := c.e.stalledFallDelay(time.Now()); !stalled {
		t.Fatal("retained fall not tracked")
	}
	if err := c.e.landStalledFall(); err != nil || len(conn.opcodes) != 0 {
		t.Fatal("landed before the bound", err, conn.opcodes)
	}
	dueStalledFall(t, c)
	if err := c.e.landStalledFall(); err != nil || len(conn.opcodes) != 1 || conn.opcodes[0] != opcode.MSGMoveFallLand {
		t.Fatal("retained fall did not land", err, conn.opcodes)
	}
	land, ok := movementinfo.OwnFrame(c.e.ownMovementReport.GetPayload(), 99)
	if !ok || land.Flags != 0 || land.JumpPresent || land.X != -64.5 || land.Y != 185.7 || land.Z != -2.93 || land.FallTime < 250 {
		t.Fatal("landing is not the terminal frame at the realm's own pose", land)
	}
	if _, stalled := c.e.stalledFallDelay(time.Now()); stalled {
		t.Fatal("landed body still tracked as falling")
	}
	c.e.latches.rate.since = time.Now().Add(-ackResyncAfter)
	if err := c.e.flushMovementRates(); err != nil || len(c.e.rates.pending) != 0 || conn.opcodes[len(conn.opcodes)-1] != opcode.CMSGForceRunSpeedChangeAck {
		t.Fatal("landed body did not answer the held order", err, conn.opcodes, c.e.rateAckDiagnostic())
	}
	after, err := c.w.Snapshot(context.Background(), &worldv1.SnapshotRequest{})
	self := after.GetSelf()
	if err != nil || self.GetMovementFlags() != 0 || self.GetPositionInferred() || !self.GetPositionKnown() || self.GetX() != -64.5 || self.GetZ() != -2.93 {
		t.Fatal("World kept the stale realm fall after the client's landing", err, self)
	}
}

func TestAbandonedOwnJumpLandsAndAnAdvancingFallDoesNot(t *testing.T) {
	for _, tc := range []string{"abandoned", "advancing", "control_lost"} {
		t.Run(tc, func(t *testing.T) {
			c, conn, pos := rateTestSession(t, false)
			ctx := modsession.WithBodyInput(modsession.WithWriteOrigin(context.Background(), modsession.WriteOrigin{MovementAttempt: strings.Repeat("c", 64)}))
			air := pos
			air.Time, air.Flags, air.JumpPresent = pos.Time+10, 0x1001, true
			air.Jump = movementinfo.Jump{Velocity: 7.955547, CosAngle: 1, XYSpeed: 7}
			wire, _ := movementinfo.MoverFrame(99, air)
			if _, _, err := c.e.writeContext(ctx, opcode.MSGMoveJump, wire, c.e.transport.snapshot()); err != nil {
				t.Fatal(err)
			}
			written := len(conn.frames)
			dueStalledFall(t, c)
			switch tc {
			case "advancing":
				air.Time, air.FallTime, air.X = air.Time+50, 50, air.X+.35
				wire, _ = movementinfo.MoverFrame(99, air)
				if _, _, err := c.e.writeContext(ctx, opcode.MSGMoveHeartbeat, wire, c.e.transport.snapshot()); err != nil {
					t.Fatal(err)
				}
				c.e.stalledFallDelay(time.Now())
				if err := c.e.landStalledFall(); err != nil || len(conn.frames) != written+1 {
					t.Fatal("a fall still being written was landed for it", err, conn.opcodes)
				}
				return
			case "control_lost":
				knockbackToWorld(t, c, opcode.SMSGClientControlUpdate, []byte{1, 99, 0})
				if err := c.e.landStalledFall(); err != nil || len(conn.frames) != written {
					t.Fatal("landed a body whose control the realm took", err, conn.opcodes)
				}
				return
			}
			if err := c.e.landStalledFall(); err != nil || len(conn.frames) != written+1 || conn.opcodes[len(conn.opcodes)-1] != opcode.MSGMoveFallLand {
				t.Fatal("abandoned jump left airborne", err, conn.opcodes)
			}
			land, _ := movementinfo.OwnFrame(conn.frames[written], 99)
			if land.Flags != 0 || land.X != air.X || land.Y != air.Y || land.Z != air.Z {
				t.Fatal("landing moved the body", land, air)
			}
		})
	}
}
