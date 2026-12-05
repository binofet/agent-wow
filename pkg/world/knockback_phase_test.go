package world

import (
	"bytes"
	"math"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func TestKnockbackWireUsesWorldDirectionAndTwoMeasuredClocks(t *testing.T) {
	for _, mode := range []string{"side", "cap", "outward_normal", "after_apex", "wrong_facing"} {
		t.Run(mode, func(t *testing.T) {
			c, conn := newBodyContinuitySession(t)
			c.e.s.started = time.Now()
			knockbackToWorld(t, c, opcode.SMSGLoginVerifyWorld, positionBody(429, 5, 15, 3, 1))
			knockbackToWorld(t, c, opcode.SMSGUpdateObject, bodyPlayerCreate(99, 5, 15, 3, 1))
			order := knockbackToWorld(t, c, opcode.SMSGMoveKnockBack, impulseOrder(99, 7, .6, -.8, 10, -8))
			k := c.e.impulse
			original := bytes.Clone(c.e.s.readKnockback(order, false).GetPayload())
			if k == nil || len(original) != 52 || k.launch.Flags != 0x5001 {
				t.Fatal("missing admitted launch", conn.opcodes)
			}
			const end = uint32(1800)
			impact := movementinfo.KnockbackImpact{AtMs: 100, NormalX: -1, RestartFall: mode != "side"}
			if mode == "outward_normal" {
				impact.NormalX = 1
			}
			if mode == "after_apex" {
				impact.AtMs = 600
			}
			// Independent kinematics: only X momentum is removed. Falling
			// from the top restarts with zero vertical speed at its measured Z.
			const gravity = 19.29110527038574
			position := func(ms uint32) (float32, float32, float32) {
				s := float64(ms) / 1000
				at := float64(impact.AtMs) / 1000
				z := 3 + 8*s - gravity*s*s/2
				if s >= at && impact.RestartFall {
					z = 3 + 8*at - gravity*at*at/2 - gravity*(s-at)*(s-at)/2
				}
				return float32(5 + 6*min(s, at)), float32(15 - 8*s), float32(z)
			}
			x, y, z := position(end)
			contact := movementinfo.Info{Time: end, X: x, Y: y, Z: z, Orientation: 1}
			if mode == "wrong_facing" {
				contact.Orientation = .5
			}
			wire, err := movementinfo.MeasuredSlidingKnockbackContact(99, contact, impact)
			if err != nil {
				t.Fatal(err)
			}
			c.e.s.acceptKnockbackContact(order, wire)
			c.e.startKnockbackPlan()
			if mode != "side" && mode != "cap" {
				if k.contact != nil || conn.writes != 1 {
					t.Fatal("unqualified measurement advanced", mode, conn.opcodes)
				}
				return
			}
			if k.contact == nil {
				t.Fatal("measured phase refused")
			}
			before := k.airborne(50 * time.Millisecond)
			x, y, z = position(50)
			if before.Flags != 0x5001 || before.FallTime != 50 || before.Jump != k.launch.Jump || before.X != x || before.Y != y || math.Abs(float64(before.Z-z)) > 1e-5 {
				t.Fatal("earlier flight used future contact", before)
			}
			k.start = time.Now().Add(-250 * time.Millisecond)
			if err = c.e.advanceKnockback(); err != nil {
				t.Fatal(err)
			}
			i, ok := movementinfo.OwnFrame(c.e.ownMovementReport.GetPayload(), 99)
			age := i.Time - k.launch.Time
			x, y, z = position(age)
			wantFall, wantFlags, wantVertical := age, uint32(0x5001), float32(-8)
			if impact.RestartFall {
				wantFall -= impact.AtMs
				wantFlags |= 0x2000
				wantVertical = 0
			}
			if !ok || conn.opcodes[len(conn.opcodes)-1] != opcode.MSGMoveHeartbeat || age < 250 || age >= end ||
				i.FallTime != wantFall || i.Flags != wantFlags || math.Abs(float64(i.X-x))+math.Abs(float64(i.Y-y))+math.Abs(float64(i.Z-z)) > .0001 ||
				i.Jump.Velocity != wantVertical || math.Abs(float64(i.Jump.SinAngle)) > .00001 || i.Jump.CosAngle != -1 || math.Abs(float64(i.Jump.XYSpeed)-8) > .00001 {
				t.Fatal("wrong clock/impulse on physical heartbeat", i, age, conn.opcodes)
			}
			k.start = time.Now().Add(-2 * time.Second)
			if err = c.e.advanceKnockback(); err != nil {
				t.Fatal(err)
			}
			i, ok = movementinfo.OwnFrame(c.e.s.readKnockback(order, true).GetPayload(), 99)
			wantFall = end
			if impact.RestartFall {
				wantFall -= impact.AtMs
			}
			if !ok || i.Time-k.launch.Time != end || i.FallTime != wantFall || i.Flags != 0 || i.JumpPresent || conn.opcodes[len(conn.opcodes)-1] != opcode.MSGMoveFallLand ||
				!bytes.Equal(original, c.e.s.readKnockback(order, false).GetPayload()) {
				t.Fatal("terminal contact clock/ACK", i, conn.opcodes)
			}
		})
	}
}
