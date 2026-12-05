package world

import (
	"context"
	"strings"
	"testing"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

func TestRealmRateAckAfterLateClassificationOfWrittenMovement(t *testing.T) {
	for _, test := range []string{"complete", "missing", "duplicate", "self_health", "posture", "control", "final_control", "partial"} {
		t.Run(test, func(t *testing.T) {
			c, conn, pos := rateTestSession(t, true)
			original := c.e.lastWrittenPose.packet
			copied := proto.Clone(original).(*modv1.WorldPacket)
			block := bodyValuesBlock(42, 0x18, 75)
			if test == "self_health" {
				block = bodyValuesBlock(99, 0x18, 0)
			}
			body := compressedBodyUpdates(t, block)
			if _, err := c.e.handlePacket(packet{opcode: opcode.SMSGCompressedUpdateObject, body: body}); err != nil {
				t.Fatal(err)
			}
			object := &modv1.WorldPacket{Opcode: opcode.SMSGCompressedUpdateObject, Payload: body, TransportScope: c.e.transport.snapshot()}
			if test == "duplicate" {
				// A second actual object revision stays unclassified. Replaying
				// the first callback must never supply the missing receipt.
				if _, err := c.e.handlePacket(packet{opcode: opcode.SMSGCompressedUpdateObject, body: body}); err != nil {
					t.Fatal(err)
				}
			}
			owner, _ := movementinfo.MoverFrame(3, movementinfo.Info{X: 45, Y: 14, Z: 3})
			c.observe(opcode.MSGMoveHeartbeat, owner)
			const count = 13
			for n := uint32(1); n <= count; n++ {
				c.observe(opcode.SMSGForceRunSpeedChange, rateTestOrder(99, opcode.SMSGForceRunSpeedChange, n, float32(4+n)))
			}
			if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != 1 || len(c.e.rates.pending) != count || c.e.rates.entered {
				t.Fatal("unclassified revision allowed a rate ACK", err, c.e.rateAckDiagnostic(), conn.opcodes)
			}
			if test != "missing" {
				class := c.deliver(object)
				if test != "self_health" && class != modcb.BodyUpdateHarmless {
					t.Fatal("foreign values did not classify as harmless", class)
				}
			}
			switch test {
			case "duplicate":
				c.deliver(object)
			case "posture":
				c.observe(opcode.SMSGStandstateUpdate, []byte{1})
			case "control":
				c.observe(opcode.SMSGClientControlUpdate, append(scopePackedGUID(99), 0))
			case "final_control":
				c.e.beforeScopedWrite = func() error {
					c.e.beforeScopedWrite = nil
					c.observe(opcode.SMSGClientControlUpdate, append(scopePackedGUID(99), 0))
					return nil
				}
			case "partial":
				conn.fail = true
				if err := c.e.flushMovementRates(); err == nil || !c.e.rates.entered || len(conn.frames) != 2 {
					t.Fatal("ambiguous original ACK lost physical custody", err, c.e.rateAckDiagnostic())
				}
				conn.fail = false
				if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != 2 || len(c.e.rates.pending) != count {
					t.Fatal("ambiguous original ACK replayed or skipped", err, c.e.rateAckDiagnostic())
				}
				return
			}
			if err := c.e.flushMovementRates(); err != nil {
				t.Fatal(err)
			}
			if test != "complete" {
				if len(conn.frames) != 1 || c.e.rates.entered || len(c.e.rates.pending) != count {
					t.Fatal("incomplete or unsafe source cleared orders", c.e.rateAckDiagnostic(), conn.opcodes)
				}
				return
			}
			if len(conn.frames) != 1+count || len(c.e.rates.pending) != 0 {
				t.Fatal("complete independent classifications left rate ACKs pending", c.e.rateAckDiagnostic(), conn.opcodes)
			}
			for n := 1; n <= count; n++ {
				if conn.opcodes[n] != opcode.CMSGForceRunSpeedChangeAck {
					t.Fatal("unexpected frame", conn.opcodes[n])
				}
				checkRateTestACK(t, conn.frames[n], uint32(n), float32(4+n), pos)
			}
			if !proto.Equal(c.e.ownMovementReport, copied) || c.e.s.ownMovementAttemptSnapshot != strings.Repeat("a", 64) {
				t.Fatal("rate ACK replaced the original movement receipt")
			}
			pos.Flags = 0
			stop, _ := movementinfo.MoverFrame(99, pos)
			if _, _, err := c.e.writeContext(modsession.WithBodyInput(context.Background()), opcode.MSGMoveStop, stop, c.e.transport.snapshot()); err != nil || conn.opcodes[len(conn.opcodes)-1] != opcode.MSGMoveStop {
				t.Fatal("current normal STOP could not resume after all exact ACKs", err)
			}
		})
	}
}
