package world

import (
	"context"
	"encoding/binary"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"strings"
	"testing"
)

func TestStationaryNewSelectionAfterActualStunRootLifecycle(t *testing.T) {
	for _, adverse := range []string{"", "stunned", "still_rooted", "moving", "control_loss", "gap", "displaced", "mixed_unsafe", "stale_unroot", "counter_wrap", "landed_elapsed_time", "falling"} {
		t.Run(adverse, func(t *testing.T) {
			c, conn, pose := rateTestSession(t, adverse == "moving")
			if adverse == "landed_elapsed_time" {
				pose.Time, pose.FallTime = 200, 850
				wire, err := movementinfo.MoverFrame(99, pose)
				if err != nil {
					t.Fatal(err)
				}
				if _, _, err := c.e.writeContext(modsession.WithBodyInput(context.Background()), opcode.MSGMoveStop, wire, c.e.transport.snapshot()); err != nil {
					t.Fatal(err)
				}
			}
			if adverse == "falling" {
				pose.Flags = 0x1000
				pose.FallTime = 850
				pose.JumpPresent = true
				pose.Jump = movementinfo.Jump{CosAngle: 1, Velocity: 7.95}
				wire, err := movementinfo.MoverFrame(99, pose)
				if err != nil {
					t.Fatal(err)
				}
				c.observe(opcode.MSGMoveHeartbeat, wire)
			}
			ctx := modsession.WithSettledBodySource(context.Background())
			c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x3b, 0xc0008)))
			order := func(op uint16, n uint32) {
				body := binary.LittleEndian.AppendUint32([]byte{1, 99}, n)
				if _, err := c.e.handlePacket(packet{opcode: op, body: body}); err != nil {
					t.Fatal(err)
				}
			}
			rootCounter := uint32(3)
			if adverse == "counter_wrap" {
				rootCounter = ^uint32(0)
			}
			order(opcode.SMSGForceMoveRoot, rootCounter)
			if p, why := c.e.s.bodyInputReport(ctx, ""); p != nil || why == "" {
				t.Fatal("active stun/root allowed new selection")
			}
			switch adverse {
			case "control_loss":
				c.observe(opcode.SMSGClientControlUpdate, []byte{1, 99, 0})
			case "gap":
				c.e.observeTransportScope(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x18, 100)))
			case "displaced":
				c.observe(opcode.SMSGMonsterMove, scopeSpline(99, 0, false, 10))
			}
			if adverse != "still_rooted" {
				n := uint32(4)
				if adverse == "counter_wrap" {
					n = 0
				}
				if adverse == "stale_unroot" {
					n = 2
				}
				order(opcode.SMSGForceMoveUnroot, n)
			}
			if adverse != "stunned" {
				flags := uint32(0x80008)
				if adverse == "mixed_unsafe" {
					flags |= 0x100000
				}
				c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x3b, flags)))
			}
			p, why := c.e.s.bodyInputReport(ctx, "")
			if adverse == "" || adverse == "counter_wrap" || adverse == "landed_elapsed_time" {
				if p == nil || why != "" {
					t.Fatal("normal ordered control return lost actual stationary source", why, c.e.rateAckDiagnostic())
				}
				// The original action remains invalid; a distinct selection owns its START.
				if old, r := c.e.s.bodyInputReport(modsession.WithSelfBodyInput(context.Background()), strings.Repeat("a", 64)); old != nil || r == "" {
					t.Fatal("old movement attempt revived", r)
				}
				fresh := modsession.WithBodyInput(modsession.WithWriteOrigin(context.Background(), modsession.WriteOrigin{MovementAttempt: strings.Repeat("b", 64)}))
				next, ok := movementinfo.OwnFrame(p.Payload, 99)
				if !ok {
					t.Fatal("lost exact prior frame")
				}
				next.Time++
				next.Flags |= 1
				start, err := movementinfo.MoverFrame(99, next)
				if err != nil {
					t.Fatal(err)
				}
				if _, _, err := c.e.writeContext(fresh, opcode.MSGMoveStartForward, start, c.e.transport.snapshot()); err != nil {
					t.Fatal("new START refused", err)
				}
				wantWrites := 4
				if adverse == "landed_elapsed_time" {
					wantWrites++
				}
				if len(conn.frames) != wantWrites {
					t.Fatal("unexpected physical writes", len(conn.frames))
				}
			} else if p != nil || why == "" {
				t.Fatal("adverse control history admitted", adverse, why)
			}
		})
	}
}

func TestUnconfirmedUnrootCannotRestoreStationarySelection(t *testing.T) {
	c, conn, _ := rateTestSession(t, false)
	c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x3b, 0xc0008)))
	order := func(op uint16, n uint32) error {
		_, err := c.e.handlePacket(packet{opcode: op, body: binary.LittleEndian.AppendUint32([]byte{1, 99}, n)})
		return err
	}
	if err := order(opcode.SMSGForceMoveRoot, 3); err != nil {
		t.Fatal(err)
	}
	conn.fail = true
	if err := order(opcode.SMSGForceMoveUnroot, 4); err == nil {
		t.Fatal("fixture did not enter partial write")
	}
	c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x3b, 0x80008)))
	if p, why := c.e.s.bodyInputReport(modsession.WithSettledBodySource(context.Background()), ""); p != nil || why == "" {
		t.Fatal("unconfirmed UNROOT allowed new selection", why)
	}
	if len(conn.frames) != 3 {
		t.Fatal("unexpected replay", len(conn.frames))
	}
}

func TestLateHarmlessWorldReceiptDoesNotStrandHandledStationaryControl(t *testing.T) {
	c, _, _ := rateTestSession(t, false)
	c.observe(opcode.SMSGUpdateObject, bodyPlayerCreate(42, 5, 6, 7, 0))
	c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x3b, 0xc0008)))
	queue := func(wire []byte) *modv1.WorldPacket {
		c.e.observeTransportScope(opcode.SMSGCompressedUpdateObject, wire)
		return &modv1.WorldPacket{Opcode: opcode.SMSGCompressedUpdateObject, Payload: wire, TransportScope: c.e.transport.snapshot()}
	}
	pending := queue(compressedBodyUpdates(t, bodyValuesBlock(42, 0x18, 90)))
	for _, op := range []uint16{opcode.SMSGForceMoveRoot, opcode.SMSGForceMoveUnroot} {
		if _, err := c.e.handlePacket(packet{opcode: op, body: binary.LittleEndian.AppendUint32([]byte{1, 99}, uint32(op))}); err != nil {
			t.Fatal(err)
		}
	}
	clear := queue(compressedBodyUpdates(t, bodyValuesBlock(99, 0x3b, 0x80008)))
	ctx := modsession.WithSettledBodySource(context.Background())
	if p, why := c.e.s.bodyInputReport(ctx, ""); p != nil || why == "" {
		t.Fatal("missing World receipt supplied position", why)
	}
	// The actual module worker delivers its object callbacks in receive order,
	// independently of the socket's already handled control acknowledgements.
	c.deliver(pending)
	if p, why := c.e.s.bodyInputReport(ctx, ""); p != nil || why == "" {
		t.Fatal("missing clear was inferred", why)
	}
	c.deliver(clear)
	if p, why := c.e.s.bodyInputReport(ctx, ""); p == nil || why != "" {
		t.Fatal("late positive harmless classification stranded new selection", why)
	}
	c.deliver(pending)
	if p, why := c.e.s.bodyInputReport(ctx, ""); p == nil || why != "" {
		t.Fatal("duplicate callback changed observed coverage", why)
	}
}

func TestOnlyCanonicalRootReturnQualifiesStationarySelection(t *testing.T) {
	for _, tc := range []struct {
		name  string
		guid  []byte
		fresh bool
	}{
		{"canonical", []byte{1, 99}, true},
		{"zero masked high byte", []byte{3, 99, 0}, false},
		{"truncated owner token", []byte{1}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, _ := rateTestSession(t, false)
			ctx := modsession.WithSettledBodySource(context.Background())
			c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x3b, 0xc0008)))
			order := func(op uint16, prefix []byte, n uint32) {
				b := binary.LittleEndian.AppendUint32(append([]byte{}, prefix...), n)
				if _, err := c.e.handlePacket(packet{opcode: op, body: b}); err != nil {
					t.Fatal(err)
				}
			}
			order(opcode.SMSGForceMoveRoot, []byte{1, 99}, 11)
			if rpt, why := c.e.s.bodyInputReport(ctx, ""); rpt != nil || why == "" {
				t.Fatal("input was released before UNROOT", why)
			}
			order(opcode.SMSGForceMoveUnroot, tc.guid, 12)
			c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x3b, 0x80008)))
			p, why := c.e.s.bodyInputReport(ctx, "")
			if tc.fresh {
				if p == nil || why != "" {
					t.Fatal("valid current UNROOT lost actual prior STOP", why)
				}
				return
			}
			if guid, n := movementinfo.CanonicalMover(tc.guid); n != 0 && guid == 99 {
				t.Fatal("fixture accidentally contains canonical self")
			}
			if p != nil || why == "" {
				t.Fatalf("noncanonical UNROOT %x supplied a new body input source, reason=%q", tc.guid, why)
			}
		})
	}
}
