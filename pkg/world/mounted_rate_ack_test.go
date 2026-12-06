package world

import (
	"context"
	"testing"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"github.com/agent-wow/agent-wow/pkg/movementflags"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// Exercise the World decoder, callback classification, final Core reservation
// and socket. MOUNTED and MOUNTDISPLAYID are the two values changed by the realm.
func TestMountAndDismountPreserveOnlyTheForcedRateAcknowledgment(t *testing.T) {
	for _, mode := range []string{"ground_stop", "ground_stride", "partial_pair", "control_bit", "changed_geometry", "control_after", "partial_write"} {
		t.Run(mode, func(t *testing.T) {
			c, conn, pos := rateTestSession(t, mode == "ground_stride")
			for i, speed := range []float32{14, 7} {
				original := c.e.lastWrittenPose.packet
				previousFrames := len(conn.frames)
				counter := uint32(4 + i)
				flags := uint32(8 | movementflags.Mounted)
				display := uint32(0x38f7)
				if i == 1 {
					flags, display = 8, 0
				}
				if mode == "control_bit" {
					flags |= 0x40000
				}
				// The order can reach the socket before the worker observes its matching
				// mount transition. Both original revisions must have complete receipts.
				c.observe(opcode.SMSGForceRunSpeedChange, rateTestOrder(99, opcode.SMSGForceRunSpeedChange, counter, speed))
				blocks := [][]byte{bodyValuesBlock(99, 0x3b, flags)}
				if mode != "partial_pair" {
					blocks = append(blocks, bodyValuesBlock(99, 0x45, display))
				}
				if mode == "changed_geometry" {
					blocks = append(blocks, bodyValuesBlock(99, 0x41, 0x40000000))
				}
				class, _ := c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, blocks...))
				if mode == "control_after" {
					c.observe(opcode.SMSGClientControlUpdate, append(scopePackedGUID(99), 0))
				}
				complete := mode == "ground_stop" || mode == "ground_stride" || mode == "partial_write"
				if complete && class != modcb.BodyUpdateMountState {
					t.Fatalf("paired fields classified as %q", class)
				}
				if mode == "partial_write" {
					conn.fail = true
				}
				err := c.e.flushMovementRates()
				if mode == "partial_write" {
					if err == nil || !c.e.rates.entered || len(c.e.rates.pending) != 1 {
						t.Fatal("partial ACK lost its original reservation", err)
					}
					conn.fail = false
					if c.e.flushMovementRates() != nil || len(conn.frames) != 2 {
						t.Fatal("entered ACK replayed")
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if !complete {
					if len(conn.frames) != 1 || len(c.e.rates.pending) != 1 {
						t.Fatal("unsafe update authorized ACK", mode, class, conn.opcodes)
					}
					return
				}
				if len(conn.frames) != previousFrames+1 || conn.opcodes[previousFrames] != opcode.CMSGForceRunSpeedChangeAck || len(c.e.rates.pending) != 0 {
					t.Fatal("physical ACK missing", class, c.e.rateAckDiagnostic(), conn.opcodes)
				}
				checkRateTestACK(t, conn.frames[previousFrames], counter, speed, pos)
				if reason := c.e.s.bodyProof(modsession.WithSelfBodyInput(context.Background()), original.TransportScope, c.e.transport.snapshot()); reason == "" {
					t.Fatal("old gameplay movement became reusable")
				}
				// A fresh normal intent works at mounted and dismounted pace.
				pos.Flags = 1
				wire, _ := movementinfo.MoverFrame(99, pos)
				if _, _, err := c.e.writeContext(modsession.WithBodyInput(context.Background()), opcode.MSGMoveStartForward, wire, c.e.transport.snapshot()); err != nil {
					t.Fatal("fresh movement blocked after speed ACK", err)
				}
			}
		})
	}
}
