package world

import (
	"context"
	"math"
	"testing"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

// Live 5d608814 (2026-12-08, own95 in map 429): after a corpse reclaim the
// stationary body stayed alive with maxHealth 2814->2384 and every movement
// press was refused with "pending=1 ack_entered=false
// source=pose_proof_own_restricted_field" until a GM teleport. AzerothCore
// Player::ResurrectPlayer(0.5, true) casts Resurrection Sickness (15007) in
// the same tick as the life values, so the one revival batch also carries the
// derived stat fields. None of them moves the measured point.
func sicknessRevival(t *testing.T, extra ...[]byte) []byte {
	t.Helper()
	blocks := [][]byte{
		bodyValuesBlock(99, 0x18, 1160), bodyValuesBlock(99, 0x19, 1130),
		bodyValuesBlock(99, 0x1c, 50), bodyValuesBlock(99, 0x20, 1960), bodyValuesBlock(99, 0x21, 1700),
		bodyValuesBlock(99, 0x4a, 0), bodyValuesBlock(99, 0x4f, 0), bodyValuesBlock(99, 0x52, 0), bodyValuesBlock(99, 0x96, 0),
		// UNIT_FIELD_STAT0..4, armor and attack power (synthetic values).
		bodyValuesBlock(99, 0x54, 12), bodyValuesBlock(99, 0x55, 9), bodyValuesBlock(99, 0x56, 30),
		bodyValuesBlock(99, 0x57, 41), bodyValuesBlock(99, 0x58, 38),
		bodyValuesBlock(99, 0x63, 210), bodyValuesBlock(99, 0x7b, 4),
		// A derived player field beyond the cached player prefix.
		bodyValuesBlock(99, 0x400, math.Float32bits(3.5)),
	}
	return compressedBodyUpdates(t, append(blocks, extra...)...)
}

func TestRateACKThroughReclaimRevivalWithResurrectionSickness(t *testing.T) {
	c, conn, pos := observedGhostAnimationBody(t)
	source := c.e.s.parsedOwnPose
	original := proto.Clone(source)
	oldReport := proto.Clone(c.e.s.ownMovementReportSnapshot)
	// Removing the ghost auras (20584, 8326) restores the rates.
	c.observe(opcode.SMSGForceRunSpeedChange, rateTestOrder(99, opcode.SMSGForceRunSpeedChange, 75, 7))
	if class, _ := c.observe(opcode.SMSGCompressedUpdateObject, sicknessRevival(t)); class != modcb.BodyUpdateLivingState {
		t.Fatal("reclaim revival with sickness stats lacked rate-only proof", class)
	}
	before := len(conn.frames)
	if err := c.e.flushMovementRates(); err != nil || len(c.e.rates.pending) != 0 || len(conn.frames) != before+1 {
		t.Fatal("sickness stat fields stranded the rate ACK", err, c.e.rateAckDiagnostic())
	}
	checkRateTestACK(t, conn.frames[before], 75, 7, pos)
	if source != c.e.s.parsedOwnPose || !proto.Equal(source, original) || !proto.Equal(oldReport, c.e.s.ownMovementReportSnapshot) {
		t.Fatal("revival proof fabricated a body image or gameplay report")
	}
	current := c.e.transport.snapshot()
	if c.e.s.bodyUpdates.receivedCoverage.covers(source.TransportScope, current) || c.e.s.bodyUpdates.impulseCoverage.covers(source.TransportScope, current) {
		t.Fatal("protocol-only revival proof leaked to gameplay/impulse coverage")
	}
	for _, ctx := range []context.Context{modsession.WithSelfBodyInput(context.Background()), modsession.WithSettledBodySource(context.Background())} {
		if report, _ := c.e.s.bodyInputReport(ctx, ""); report != nil {
			t.Fatal("rate ACK authorized an old gameplay movement", report)
		}
	}
}

// Stat fields are ordinary values. A movement constraint or a field outside
// the decoded build-12340 layout in the same batch keeps the rate order.
func TestSicknessRevivalRetainsMovementConstraintBarriers(t *testing.T) {
	for _, kind := range []string{"geometry", "control", "display", "undecoded_field"} {
		t.Run(kind, func(t *testing.T) {
			c, conn, _ := observedGhostAnimationBody(t)
			var extra []byte
			switch kind {
			case "geometry":
				extra = bodyValuesBlock(99, 0x41, 0)
			case "control":
				extra = bodyValuesBlock(99, 0x3b, 0x40000)
			case "display":
				extra = bodyValuesBlock(99, 0x43, 1234)
			case "undecoded_field":
				extra = bodyValuesBlock(99, 0x52e, 0)
			}
			c.observe(opcode.SMSGForceRunSpeedChange, rateTestOrder(99, opcode.SMSGForceRunSpeedChange, 75, 7))
			if class, _ := c.observe(opcode.SMSGCompressedUpdateObject, sicknessRevival(t, extra)); class == modcb.BodyUpdateLivingState {
				t.Fatal("constrained revival batch gained rate-only proof", class)
			}
			before, pending := len(conn.frames), c.e.rates.pending[0]
			if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != before || len(c.e.rates.pending) != 1 || c.e.rates.pending[0] != pending {
				t.Fatal("unsafe barrier lost original rate custody", err, c.e.rateAckDiagnostic())
			}
		})
	}
}
