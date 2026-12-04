package world

import (
	"context"
	"fmt"
	"strings"
	"testing"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

func TestWrittenStopRateACKAfterLateHarmlessObjectAndPosture(t *testing.T) {
	for stand := byte(1); stand <= 6; stand++ {
		t.Run(fmt.Sprint(stand), func(t *testing.T) {
			c, conn, pos := rateTestSession(t, false)
			prior := proto.Clone(c.e.ownMovementReport).(*modv1.WorldPacket)
			source, _ := c.e.rateBodySource()
			if source != c.e.lastWrittenPose.packet {
				t.Fatal("fixture did not select physical written STOP")
			}
			body := compressedBodyUpdates(t, bodyValuesBlock(42, 0x18, 75))
			if _, err := c.e.handlePacket(packet{opcode: opcode.SMSGCompressedUpdateObject, body: body}); err != nil {
				t.Fatal(err)
			}
			pending := &modv1.WorldPacket{Opcode: opcode.SMSGCompressedUpdateObject, Payload: body, TransportScope: c.e.transport.snapshot()}
			c.observe(opcode.SMSGStandstateUpdate, []byte{stand})
			c.observe(opcode.SMSGForceSwimSpeedChange, rateTestOrder(99, opcode.SMSGForceSwimSpeedChange, 31, 6.25))
			if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != 1 {
				t.Fatal("unclassified object allowed ACK", err, conn.opcodes)
			}
			if class := c.deliver(pending); class != modcb.BodyUpdateHarmless {
				t.Fatal("not a real harmless object", class)
			}
			if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != 2 || len(c.e.rates.pending) != 0 {
				t.Fatal("late known harmless observation stranded written STOP", err, c.e.rateAckDiagnostic(), conn.opcodes)
			}
			checkRateTestACK(t, conn.frames[1], 31, 6.25, pos)
			if !proto.Equal(prior, c.e.ownMovementReport) {
				t.Fatal("ACK replaced original gameplay receipt")
			}
			if reason := c.e.s.bodyProof(modsession.WithSelfBodyInput(context.Background()), prior.TransportScope, c.e.transport.snapshot()); reason == "" {
				t.Fatal("posture ACK revived interrupted old input")
			}
		})
	}
}

func TestWrittenStopLatePostureCannotFillMissingOrUnsafeRevision(t *testing.T) {
	for _, kind := range []string{"missing", "duplicate", "reordered", "own_life", "control_loss", "new_visit", "invalid_posture"} {
		t.Run(kind, func(t *testing.T) {
			c, conn, _ := rateTestSession(t, false)
			var waiting []*modv1.WorldPacket
			count := 1
			if kind == "duplicate" || kind == "reordered" {
				count = 2
			}
			for range count {
				body := compressedBodyUpdates(t, bodyValuesBlock(42, 0x18, 75))
				if kind == "own_life" {
					body = compressedBodyUpdates(t, bodyValuesBlock(99, 0x18, 0), bodyValuesBlock(99, 0x18, 100))
				}
				if _, err := c.e.handlePacket(packet{opcode: opcode.SMSGCompressedUpdateObject, body: body}); err != nil {
					t.Fatal(err)
				}
				waiting = append(waiting, &modv1.WorldPacket{Opcode: opcode.SMSGCompressedUpdateObject, Payload: body, TransportScope: c.e.transport.snapshot()})
			}
			stand := byte(1)
			if kind == "invalid_posture" {
				stand = 7
			}
			c.observe(opcode.SMSGStandstateUpdate, []byte{stand})
			c.observe(opcode.SMSGForceSwimSpeedChange, rateTestOrder(99, opcode.SMSGForceSwimSpeedChange, 31, 6.25))
			switch kind {
			case "missing":
			case "duplicate":
				c.deliver(waiting[0])
				c.deliver(waiting[0])
			case "reordered":
				c.deliver(waiting[1])
				c.deliver(waiting[0])
			default:
				c.deliver(waiting[0])
			}
			if kind == "control_loss" {
				c.observe(opcode.SMSGClientControlUpdate, append(scopePackedGUID(99), 0))
			}
			if kind == "new_visit" {
				c.observe(opcode.SMSGNewWorld, positionBody(429, 10, 20, 30, 0))
			}
			if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != 1 {
				t.Fatal("unsafe or incomplete history emitted ACK", kind, err, conn.opcodes)
			}
			if kind != "new_visit" && !strings.Contains(c.e.rateAckDiagnostic(), "pending=1") {
				t.Fatal("pending order discarded", c.e.rateAckDiagnostic())
			}
		})
	}
}
