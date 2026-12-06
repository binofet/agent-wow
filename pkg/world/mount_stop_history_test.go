package world

import (
	"context"
	"strings"
	"testing"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"github.com/agent-wow/agent-wow/pkg/movementflags"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

// A player stops, sits to drink, then summons a mount from the same point.
// The realm can send its speed order and the later mount VALUES in one drain.
func TestFreshMountedTripAfterStationaryPosture(t *testing.T) {
	for _, mode := range []string{"posture_before_mount", "posture_after_mount", "ack_precedes_mount", "moving", "missing_object", "control_loss", "active_channel", "entered_unknown"} {
		t.Run(mode, func(t *testing.T) {
			c, conn, pos := rateTestSession(t, mode == "moving")
			stop := c.e.ownMovementReport
			posture := func() {
				c.observe(opcode.SMSGStandstateUpdate, []byte{1})
				c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x4a, 1)))
				c.observe(opcode.SMSGStandstateUpdate, []byte{0})
			}
			if mode != "posture_after_mount" {
				posture()
			}
			if mode == "missing_object" {
				c.e.observeTransportScope(opcode.SMSGCompressedUpdateObject,
					compressedBodyUpdates(t, bodyValuesBlock(42, 0x18, 80)))
			}
			c.observe(opcode.SMSGForceRunSpeedChange, rateTestOrder(99, opcode.SMSGForceRunSpeedChange, 4, 14))
			if mode == "ack_precedes_mount" {
				if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != 2 {
					t.Fatal("initial stationary rate was not received", c.e.rateAckDiagnostic(), err)
				}
			}
			class, _ := c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t,
				bodyValuesBlock(99, 0x3b, 8|movementflags.Mounted), bodyValuesBlock(99, 0x45, 0x38da)))
			if class != modcb.BodyUpdateMountState {
				t.Fatal("missing exact mount flag/display pair", class)
			}
			if mode == "posture_after_mount" {
				posture()
			}
			if mode == "control_loss" {
				c.observe(opcode.SMSGClientControlUpdate, append(scopePackedGUID(99), 0))
			}
			if mode == "active_channel" {
				c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t,
					bodyValuesBlock(99, 0x14, 123), bodyValuesBlock(99, 0x15, 0), bodyValuesBlock(99, 0x16, 32783)))
			}
			if mode != "ack_precedes_mount" {
				if source, err := modcb.ReadSettledBodySource(context.Background(), c, "new-trip", 99); source != nil || err == nil {
					t.Fatal("unacknowledged order supplied a new trip", source)
				}
			}
			if mode == "entered_unknown" {
				conn.fail = true
				if err := c.e.flushMovementRates(); err == nil || !c.e.rates.entered {
					t.Fatal("unknown physical ACK lost its original custody", c.e.rateAckDiagnostic(), err)
				}
				conn.fail = false
				if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != 2 || len(c.e.rates.pending) != 1 {
					t.Fatal("unknown original ACK replayed or discarded", conn.opcodes, err)
				}
				return
			}
			if err := c.e.flushMovementRates(); err != nil {
				t.Fatal(err)
			}
			observed, readErr := modcb.ReadSettledBodySource(context.Background(), c, "new-trip", 99)
			switch mode {
			case "moving", "missing_object", "control_loss":
				if len(conn.frames) != 1 || len(c.e.rates.pending) != 1 || observed != nil || readErr == nil {
					t.Fatal("unqualified body used for an ACK or trip", mode, conn.opcodes, observed, readErr)
				}
				return
			}
			if len(conn.frames) != 2 || conn.opcodes[1] != opcode.CMSGForceRunSpeedChangeAck || len(c.e.rates.pending) != 0 {
				t.Fatal("mount blocked acknowledged stationary body", c.e.rateAckDiagnostic(), conn.opcodes)
			}
			checkRateTestACK(t, conn.frames[1], 4, 14, pos)
			if mode == "active_channel" {
				if observed != nil || readErr == nil || !strings.Contains(readErr.Error(), modcb.BodyUpdateChannelActive) {
					t.Fatal("stationary speed acknowledgment admitted a trip during a channel", observed, readErr)
				}
				return
			}
			if readErr != nil || !proto.Equal(observed, stop) {
				t.Fatal("new trip lost its exact original stationary position", readErr)
			}
			if old, _ := c.e.s.bodyInputReport(modsession.WithSelfBodyInput(context.Background()), strings.Repeat("a", 64)); old != nil {
				t.Fatal("mount revived the previous movement attempt")
			}
			pos.Flags = 1
			pos.Time++
			next, _ := movementinfo.MoverFrame(99, pos)
			ctx := modsession.WithBodyInput(modsession.WithWriteOrigin(context.Background(), modsession.WriteOrigin{MovementAttempt: strings.Repeat("b", 64)}))
			if _, _, err := c.e.writeContext(ctx, opcode.MSGMoveStartForward, next, c.e.transport.snapshot()); err != nil || len(conn.frames) != 3 {
				t.Fatal("new scoped mounted START failed", mode, err)
			}
		})
	}
}
