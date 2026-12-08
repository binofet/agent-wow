package world

import (
	"context"
	"encoding/binary"
	"testing"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

// Live c0ba07f4 (2026-12-08): after a body died and was revived in place
// (GM .revive or a self-resurrection, neither of which teleports), every
// voluntary movement press was refused for minutes with
// "pending=1 ack_entered=false source=pose_proof_own_restricted_field".
// AzerothCore Unit::setDeathState(JustDied) only changes values (health and
// power to zero); Player::KillPlayer roots in place. Neither moves the point.
func deathInPlaceBatch(t *testing.T) []byte {
	t.Helper()
	return compressedBodyUpdates(t, bodyValuesBlock(99, 0x18, 0), bodyValuesBlock(99, 0x19, 0))
}

func inPlaceRevivalBatch(t *testing.T) []byte {
	t.Helper()
	return compressedBodyUpdates(t, bodyValuesBlock(99, 0x18, 50), bodyValuesBlock(99, 0x19, 0))
}

// Player::KillPlayer sends SendMoveRoot(true); ResurrectPlayer unroots.
// The engine acknowledges each from the exact stationary STOP frame.
func rootControl(t *testing.T, c *bodyContinuitySession, op uint16, counter uint32) {
	t.Helper()
	if _, err := c.e.handlePacket(packet{opcode: op, body: binary.LittleEndian.AppendUint32(scopePackedGUID(99), counter)}); err != nil {
		t.Fatal(err)
	}
}

func TestRateACKThroughStationaryDeathAndInPlaceRevival(t *testing.T) {
	for _, rooted := range []bool{false, true} {
		name := map[bool]string{false: "values_only", true: "rooted"}[rooted]
		t.Run(name, func(t *testing.T) {
			c, conn, pos := rateTestSession(t, false)
			source := c.e.lastWrittenPose.packet
			prior := proto.Clone(c.e.ownMovementReport)
			if rooted {
				rootControl(t, c, opcode.SMSGForceMoveRoot, 40)
			}
			if class, _ := c.observe(opcode.SMSGCompressedUpdateObject, deathInPlaceBatch(t)); class != modcb.BodyUpdateDeathState {
				t.Fatal("stationary death batch lacked its rate-only classification", class)
			}
			// Death removes auras; a removed speed effect restores the rate.
			count := len(conn.frames)
			c.observe(opcode.SMSGForceRunSpeedChange, rateTestOrder(99, opcode.SMSGForceRunSpeedChange, 41, 7))
			if err := c.e.flushMovementRates(); err != nil {
				t.Fatal(err)
			}
			if len(c.e.rates.pending) != 0 || len(conn.frames) <= count {
				t.Fatal("dead stationary body stranded its rate order", c.e.rateAckDiagnostic())
			}
			// The ACK echoes the measured STOP frame exactly; no mode bit is synthesized.
			checkRateTestACK(t, conn.frames[len(conn.frames)-1], 41, 7, pos)
			if rooted {
				rootControl(t, c, opcode.SMSGForceMoveUnroot, 42)
			}
			if class, _ := c.observe(opcode.SMSGCompressedUpdateObject, inPlaceRevivalBatch(t)); class != modcb.BodyUpdateLivingState {
				t.Fatal("in-place revival lacked living classification", class)
			}
			count = len(conn.frames)
			c.observe(opcode.SMSGForceSwimSpeedChange, rateTestOrder(99, opcode.SMSGForceSwimSpeedChange, 43, 4.7222223))
			if err := c.e.flushMovementRates(); err != nil {
				t.Fatal(err)
			}
			if len(c.e.rates.pending) != 0 || len(conn.frames) != count+1 {
				t.Fatal("in-place revival after a stationary death stranded the rate ACK", c.e.rateAckDiagnostic())
			}
			checkRateTestACK(t, conn.frames[count], 43, 4.7222223, pos)
			if c.e.lastWrittenPose.packet != source || !proto.Equal(prior, c.e.ownMovementReport) {
				t.Fatal("rate proof fabricated or replaced the measured source/gameplay report")
			}
			current := c.e.transport.snapshot()
			if c.e.s.bodyUpdates.receivedCoverage.covers(source.TransportScope, current) || c.e.s.bodyUpdates.impulseCoverage.covers(source.TransportScope, current) {
				t.Fatal("protocol-only death proof leaked into gameplay/impulse coverage")
			}
			for _, ctx := range []context.Context{modsession.WithSelfBodyInput(context.Background()), modsession.WithSettledBodySource(context.Background())} {
				if report, _ := c.e.s.bodyInputReport(ctx, ""); report != nil {
					t.Fatal("death proof authorized the old gameplay STOP", report)
				}
			}
		})
	}
}

// A death batch carries only the life transition. Any other restricted change,
// a missing World callback or a different body keeps
// the original rate order in custody.
func TestDeathRateProofRetainsOtherBarriers(t *testing.T) {
	for _, kind := range []string{"geometry", "mount", "control", "missing_object", "different_body", "still_alive"} {
		t.Run(kind, func(t *testing.T) {
			c, conn, _ := rateTestSession(t, false)
			batch := deathInPlaceBatch(t)
			switch kind {
			case "geometry":
				batch = compressedBodyUpdates(t, bodyValuesBlock(99, 0x18, 0), bodyValuesBlock(99, 0x41, 0x40000000))
			case "mount":
				batch = compressedBodyUpdates(t, bodyValuesBlock(99, 0x18, 0), bodyValuesBlock(99, 0x45, 0x38f7))
			case "control":
				batch = compressedBodyUpdates(t, bodyValuesBlock(99, 0x18, 0), bodyValuesBlock(99, 0x3b, 8|0x40000))
			case "still_alive":
				batch = compressedBodyUpdates(t, bodyValuesBlock(99, 0x18, 0), bodyValuesBlock(99, 0x18, 1), bodyValuesBlock(99, 0x41, 0x40000000))
			}
			switch kind {
			case "missing_object":
				c.e.observeTransportScope(opcode.SMSGCompressedUpdateObject, batch)
			case "different_body":
				c.observe(opcode.SMSGCompressedUpdateObject, batch)
				c.e.s.state.Character.GUID = 100
			default:
				if class, _ := c.observe(opcode.SMSGCompressedUpdateObject, batch); class == modcb.BodyUpdateDeathState {
					t.Fatal("mixed death batch gained rate-only proof", class)
				}
			}
			count := len(conn.frames)
			c.observe(opcode.SMSGForceRunSpeedChange, rateTestOrder(99, opcode.SMSGForceRunSpeedChange, 41, 7))
			pending := c.e.rates.pending[0]
			if err := c.e.flushMovementRates(); err != nil {
				t.Fatal(err)
			}
			if len(conn.frames) != count || len(c.e.rates.pending) != 1 || c.e.rates.pending[0] != pending {
				t.Fatal("unsafe barrier lost original rate custody", c.e.rateAckDiagnostic())
			}
		})
	}
}

// The ROOT credit is limited to the exact stationary STOP. A later received
// displacement, or a newer measured pose than that STOP, keeps the barrier.
func TestDeathRateRootCreditRetainsLaterBarriers(t *testing.T) {
	for _, kind := range []string{"displaced_after_root", "newer_parsed_pose"} {
		t.Run(kind, func(t *testing.T) {
			c, conn, _ := rateTestSession(t, false)
			if kind == "newer_parsed_pose" {
				c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyPlayerCreate(99, 1, 2, 3, 0)[4:]))
			}
			rootControl(t, c, opcode.SMSGForceMoveRoot, 40)
			if kind == "displaced_after_root" {
				c.observe(opcode.SMSGMonsterMove, scopeSpline(99, 0, true, 10))
			}
			c.observe(opcode.SMSGCompressedUpdateObject, deathInPlaceBatch(t))
			count := len(conn.frames)
			c.observe(opcode.SMSGForceRunSpeedChange, rateTestOrder(99, opcode.SMSGForceRunSpeedChange, 41, 7))
			if err := c.e.flushMovementRates(); err != nil {
				t.Fatal(err)
			}
			if len(conn.frames) != count || len(c.e.rates.pending) != 1 {
				t.Fatal("root credit bridged an unproven revision", c.e.rateAckDiagnostic())
			}
		})
	}
}
