package world

import (
	"context"
	"strings"
	"testing"

	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// Live DMW 2026-12-15 20:23: a realm run-speed order arrived while the tank's
// own jump was in the air. The order cannot be answered from an airborne
// frame, and the rest of the jump was held for the order, so the body never
// landed and every later order and knockback was withheld. A launched jump
// completes; the order is then answered from the landed frame.
func TestRealmRateOrderDoesNotHoldTheLaunchedJumpsLanding(t *testing.T) {
	for _, tc := range []string{"lands then answers", "new input still held", "different launch still held", "water-walk order still holds"} {
		t.Run(tc, func(t *testing.T) {
			c, conn, pos := rateTestSession(t, false)
			ctx := modsession.WithBodyInput(modsession.WithWriteOrigin(context.Background(), modsession.WriteOrigin{MovementAttempt: strings.Repeat("b", 64)}))
			write := func(op uint32, i movementinfo.Info) error {
				t.Helper()
				wire, err := movementinfo.MoverFrame(99, i)
				if err != nil {
					t.Fatal(err)
				}
				_, _, err = c.e.writeContext(ctx, op, wire, c.e.transport.snapshot())
				return err
			}
			launch := movementinfo.Jump{Velocity: 7.955547, SinAngle: 0, CosAngle: 1, XYSpeed: 7}
			air := pos
			air.Time, air.Flags, air.JumpPresent, air.Jump = pos.Time+10, 0x1001, true, launch
			if err := write(opcode.MSGMoveJump, air); err != nil {
				t.Fatal("jump launch", err)
			}
			c.observe(opcode.SMSGForceRunSpeedChange, rateTestOrder(99, opcode.SMSGForceRunSpeedChange, 7, 3.5))
			if err := c.e.flushMovementRates(); err != nil || len(c.e.rates.pending) != 1 {
				t.Fatal("airborne frame answered the order", err, conn.opcodes)
			}
			switch tc {
			case "water-walk order still holds":
				// The jump-tail exemption covers only the rate order.
				c.e.waterWalk.pending = append(c.e.waterWalk.pending, waterWalkPending{})
				mid := air
				mid.Time, mid.FallTime, mid.X, mid.Z = pos.Time+260, 250, pos.X+1.75, pos.Z+1.5
				if err := write(opcode.MSGMoveHeartbeat, mid); err == nil || !strings.Contains(err.Error(), "water-walking") {
					t.Fatal("jump tail written past an unanswered water-walk order", err, conn.opcodes)
				}
				return
			case "new input still held":
				ground := pos
				ground.Time, ground.Flags = pos.Time+20, 1
				if err := write(opcode.MSGMoveStartForward, ground); err == nil {
					t.Fatal("new ground input passed the unanswered order", conn.opcodes)
				}
				return
			case "different launch still held":
				other := air
				other.Time, other.FallTime, other.Jump.XYSpeed = pos.Time+60, 50, 3.5
				if err := write(opcode.MSGMoveHeartbeat, other); err == nil {
					t.Fatal("a different trajectory passed the unanswered order", conn.opcodes)
				}
				return
			}
			mid := air
			mid.Time, mid.FallTime, mid.X, mid.Z = pos.Time+260, 250, pos.X+1.75, pos.Z+1.5
			if err := write(opcode.MSGMoveHeartbeat, mid); err != nil {
				t.Fatal("in-flight sample of the launched jump held for the order", err)
			}
			land := pos
			land.Time, land.Flags, land.FallTime, land.X = pos.Time+760, 1, 750, pos.X+5.25
			if err := write(opcode.MSGMoveFallLand, land); err != nil {
				t.Fatal("landing of the launched jump held for the order", err)
			}
			stop := land
			stop.Time, stop.Flags, stop.FallTime = pos.Time+770, 0, 0
			if err := write(opcode.MSGMoveStop, stop); err != nil {
				t.Fatal("STOP at the landing held for the order", err)
			}
			before := len(conn.frames)
			if err := c.e.flushMovementRates(); err != nil || len(c.e.rates.pending) != 0 || len(conn.frames) != before+1 {
				t.Fatal("landed body did not answer the order", err, conn.opcodes, c.e.rateAckDiagnostic())
			}
			checkRateTestACK(t, conn.frames[before], 7, 3.5, stop)
		})
	}
}
