package world

import (
	"context"
	"encoding/binary"
	"testing"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

func observedGhostAnimationBody(t *testing.T) (*bodyContinuitySession, *rateTestConn, movementinfo.Info) {
	t.Helper()
	c, conn, _ := rateTestSession(t, false) // Includes an actual accepted own STOP.
	// The retained mage93/warlock95 each entered a new outdoor visit and received
	// a complete stationary own CREATE while a ghost. Actor99 is synthetic; these
	// public coordinates and field values preserve the mage's received facts.
	c.observe(opcode.SMSGNewWorld, positionBody(1, -4590.41, 1632.08, 93.9738, 0))
	c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t,
		bodyPlayerCreate(99, -4590.41, 1632.08, 93.9738, 0)[4:],
		bodyValuesBlock(99, 0x18, 1), bodyValuesBlock(99, 0x20, 2320),
		bodyValuesBlock(99, 0x19, 2259), bodyValuesBlock(99, 0x1c, 50),
		bodyValuesBlock(99, 0x4a, 0x01000000), bodyValuesBlock(99, 0x4f, 0),
		bodyValuesBlock(99, 0x52, 0), bodyValuesBlock(99, 0x96, 16)))
	source, pos, reason := c.e.rateBodySourceReason()
	if reason != "ready" || source != c.e.s.parsedOwnPose || pos.Flags != 0 ||
		pos.X != -4590.41 || pos.Y != 1632.08 || pos.Z != 93.9738 {
		t.Fatal("actual stationary CREATE was not a measured current rate source", reason, pos)
	}
	return c, conn, pos
}

func ghostAnimationRevival(t *testing.T) []byte {
	t.Helper()
	// Complete own mage93 seq41954 (2026-12-07T08:53:08.801374383Z),
	// also witnessed with different vitals by own warlock95 seq43675.
	return compressedBodyUpdates(t,
		bodyValuesBlock(99, 0x18, 1160), bodyValuesBlock(99, 0x19, 2259),
		bodyValuesBlock(99, 0x1c, 50), bodyValuesBlock(99, 0x4a, 0),
		bodyValuesBlock(99, 0x4f, 0), bodyValuesBlock(99, 0x52, 0), bodyValuesBlock(99, 0x96, 0))
}

func TestRateACKAfterObservedGhostAnimationRevival(t *testing.T) {
	c, conn, pos := observedGhostAnimationBody(t)
	source := c.e.s.parsedOwnPose
	original := proto.Clone(source)
	oldReport := proto.Clone(c.e.s.ownMovementReportSnapshot)
	before := len(conn.frames)
	// The retained orders precede the revival batch. No actual ACK history is
	// inferred from the capture, which does not retain outgoing speed ACKs.
	c.observe(opcode.SMSGForceRunSpeedChange, rateTestOrder(99, opcode.SMSGForceRunSpeedChange, 75, 7.56))
	c.observe(opcode.SMSGForceSwimSpeedChange, rateTestOrder(99, opcode.SMSGForceSwimSpeedChange, 76, 4.7222223))
	wire := ghostAnimationRevival(t)
	c.e.observeTransportScope(opcode.SMSGCompressedUpdateObject, wire)
	packet := &modv1.WorldPacket{Opcode: opcode.SMSGCompressedUpdateObject, Payload: wire, TransportScope: c.e.transport.snapshot()}
	if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != before || len(c.e.rates.pending) != 2 {
		t.Fatal("unparsed revival bypassed original callback custody", err, c.e.rateAckDiagnostic())
	}
	if got := c.deliver(packet); got != modcb.BodyUpdateLivingState {
		t.Fatal("observed ghost animation revival lacked rate-only proof", got)
	}
	if err := c.e.flushMovementRates(); err != nil || len(c.e.rates.pending) != 0 || len(conn.frames) != before+2 {
		t.Fatal("normal revival stranded rate acknowledgements", err, c.e.rateAckDiagnostic())
	}
	checkRateTestACK(t, conn.frames[before], 75, 7.56, pos)
	checkRateTestACK(t, conn.frames[before+1], 76, 4.7222223, pos)
	if source != c.e.s.parsedOwnPose || !proto.Equal(source, original) || !proto.Equal(oldReport, c.e.s.ownMovementReportSnapshot) {
		t.Fatal("revival or rate ACK fabricated a new body image, clock or gameplay report")
	}
	current := c.e.transport.snapshot()
	if c.e.s.bodyUpdates.receivedCoverage.covers(source.TransportScope, current) || c.e.s.bodyUpdates.impulseCoverage.covers(source.TransportScope, current) {
		t.Fatal("protocol-only revival proof leaked to gameplay/impulse coverage")
	}
	for _, ctx := range []context.Context{modsession.WithSelfBodyInput(context.Background()), modsession.WithSettledBodySource(context.Background())} {
		if report, _ := c.e.s.bodyInputReport(ctx, ""); report != nil {
			t.Fatal("rate acknowledgement authorized an old gameplay movement", report)
		}
	}
	c.deliver(packet)
	if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != before+2 {
		t.Fatal("duplicate callback replayed an ACK", err)
	}
	// A distinct current movement input uses the latest scope and the measured
	// coordinates after ACK drain; it does not reuse the revoked old input.
	next := pos
	next.Flags = 1
	next.Time++
	nextWire, err := movementinfo.MoverFrame(99, next)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = c.e.writeContext(modsession.WithBodyInput(context.Background()), opcode.MSGMoveStartForward, nextWire, c.e.transport.snapshot()); err != nil || len(conn.frames) != before+3 || conn.opcodes[len(conn.opcodes)-1] != opcode.MSGMoveStartForward {
		t.Fatal("rate ACK drain did not permit distinct current movement", err, conn.opcodes)
	}

}

func TestGhostAnimationRateProofPreservesSplitScopeAndUnknownBarriers(t *testing.T) {
	for _, kind := range []string{"animation_first_packet", "ghost_first_packet", "control_loss", "root", "geometry", "missing_callback", "new_visit", "different_body", "entered_unknown"} {
		t.Run(kind, func(t *testing.T) {
			c, conn, _ := observedGhostAnimationBody(t)
			if kind == "animation_first_packet" {
				c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x4a, 0)))
				c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x18, 1160), bodyValuesBlock(99, 0x96, 0)))
			} else if kind == "ghost_first_packet" {
				c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x18, 1160), bodyValuesBlock(99, 0x96, 0)))
				c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x4a, 0)))
			} else {
				c.observe(opcode.SMSGCompressedUpdateObject, ghostAnimationRevival(t))
				switch kind {
				case "control_loss":
					c.observe(opcode.SMSGClientControlUpdate, []byte{1, 99, 0})
				case "root":
					c.observe(opcode.SMSGForceMoveRoot, binary.LittleEndian.AppendUint32(scopePackedGUID(99), 74))
				case "geometry":
					c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x41, 0)))
				case "missing_callback":
					c.e.observeTransportScope(opcode.SMSGUpdateObject, nil)
				case "new_visit":
					c.observe(opcode.SMSGNewWorld, positionBody(1, -4590.41, 1632.08, 93.9738, 0))
				case "different_body":
					c.e.s.state.Character.GUID = 100
				}
			}
			before := len(conn.frames)
			c.observe(opcode.SMSGForceSwimSpeedChange, rateTestOrder(99, opcode.SMSGForceSwimSpeedChange, 79, 5.6666665))
			if kind == "entered_unknown" {
				c.e.rates.entered = true
			}
			pending := c.e.rates.pending[0]
			if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != before || len(c.e.rates.pending) != 1 || c.e.rates.pending[0] != pending || c.e.rates.entered != (kind == "entered_unknown") {
				t.Fatal("unsafe or uncertain rate custody was bypassed", err, c.e.rateAckDiagnostic())
			}
		})
	}
}
