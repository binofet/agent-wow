package world

import (
	"context"
	"encoding/binary"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"testing"
	"time"
)

func TestDelayedHarmlessObjectAfterCapabilityACKKeepsReceivedPose(t *testing.T) {
	c, sock := newBodyContinuitySession(t)
	c.e.s.started = time.Now().Add(-time.Second)
	canFlyPacket(t, c, opcode.SMSGLoginVerifyWorld, positionBody(429, 10, 20, 30, 0))
	canFlyPacket(t, c, opcode.SMSGUpdateObject, bodyPlayerCreate(99, 10, 20, 30, 0))
	original := c.e.s.parsedOwnPose
	if original == nil {
		t.Fatal("no real source")
	}
	body := compressedBodyUpdates(t, bodyValuesBlock(42, 0x18, 75))
	if _, err := c.e.handlePacket(packet{opcode: opcode.SMSGCompressedUpdateObject, body: body}); err != nil {
		t.Fatal(err)
	}
	pending := &modv1.WorldPacket{Opcode: opcode.SMSGCompressedUpdateObject, Payload: body, TransportScope: c.e.transport.snapshot()}
	if _, err := c.e.handlePacket(packet{opcode: opcode.SMSGMoveUnsetCanFly, body: canFlyOrder(99, 17)}); err != nil {
		t.Fatal(err)
	}
	if err := c.e.flushCanFlyClears(); err != nil {
		t.Fatal(err)
	}
	if len(sock.opcodes) != 1 || sock.opcodes[0] != opcode.CMSGMoveSetCanFlyAck {
		t.Fatal("no actual ACK")
	}
	changed := make(chan struct{})
	c.e.s.bodyUpdates.changed = changed
	classification := c.deliver(pending)
	select {
	case <-changed:
	default:
		t.Fatal("late positive classification did not wake the existing owner")
	}
	ctx := modsession.WithFlightpathWorldCheck(context.Background(), func() bool { return true })
	_, _, err := c.e.writeContext(ctx, opcode.CMSGGossipHello, binary.LittleEndian.AppendUint64(nil, flightmasterTestGUID), original.TransportScope)
	u := &c.e.s.bodyUpdates
	t.Logf("World=%s source=%d object=%d current=%d through=%d from=%d barrier=%d", classification, original.TransportScope.MotionRevision, pending.TransportScope.MotionRevision, c.e.transport.scope.MotionRevision, u.through, u.settled.from, u.settled.barrier)
	if err != nil {
		t.Fatal("every later frame positively harmless but fresh HELLO refused", err)
	}
}

func TestReceivedPoseLatePositiveCoverageCannotInventMissingOrUnsafeReceipts(t *testing.T) {
	for _, kind := range []string{"missing", "duplicate", "reordered", "life_restore", "control_loss", "new_pose", "new_visit"} {
		t.Run(kind, func(t *testing.T) {
			c, sock := newBodyContinuitySession(t)
			c.e.s.started = time.Now().Add(-time.Second)
			canFlyPacket(t, c, opcode.SMSGLoginVerifyWorld, positionBody(429, 10, 20, 30, 0))
			canFlyPacket(t, c, opcode.SMSGUpdateObject, bodyPlayerCreate(99, 10, 20, 30, 0))
			original := c.e.s.parsedOwnPose
			body := compressedBodyUpdates(t, bodyValuesBlock(42, 0x18, 75))
			if kind == "life_restore" {
				body = compressedBodyUpdates(t, bodyValuesBlock(99, 0x18, 0), bodyValuesBlock(99, 0x18, 100))
			}
			var waiting []*modv1.WorldPacket
			n := 1
			if kind == "duplicate" || kind == "reordered" {
				n = 2
			}
			for range n {
				if _, err := c.e.handlePacket(packet{opcode: opcode.SMSGCompressedUpdateObject, body: body}); err != nil {
					t.Fatal(err)
				}
				waiting = append(waiting, &modv1.WorldPacket{Opcode: opcode.SMSGCompressedUpdateObject, Payload: body, TransportScope: c.e.transport.snapshot()})
			}
			if _, err := c.e.handlePacket(packet{opcode: opcode.SMSGMoveUnsetCanFly, body: canFlyOrder(99, 17)}); err != nil {
				t.Fatal(err)
			}
			if err := c.e.flushCanFlyClears(); err != nil {
				t.Fatal(err)
			}
			if len(sock.opcodes) != 1 || sock.opcodes[0] != opcode.CMSGMoveSetCanFlyAck {
				t.Fatal("original exact protocol ACK missing", sock.opcodes)
			}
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
			switch kind {
			case "control_loss":
				canFlyPacket(t, c, opcode.SMSGClientControlUpdate, append(scopePackedGUID(99), 0))
			case "new_pose":
				canFlyPacket(t, c, opcode.SMSGUpdateObject, bodyPlayerCreate(99, 15, 20, 30, 0))
			case "new_visit":
				canFlyPacket(t, c, opcode.SMSGNewWorld, positionBody(429, 10, 20, 30, 0))
			}
			ctx := modsession.WithFlightpathWorldCheck(context.Background(), func() bool { return true })
			_, _, err := c.e.writeContext(ctx, opcode.CMSGGossipHello, binary.LittleEndian.AppendUint64(nil, flightmasterTestGUID), original.TransportScope)
			if !modcb.PacketWasNotDispatched(err) {
				t.Fatal("missing/unsafe/changed source admitted", kind, err)
			}
			for _, op := range sock.opcodes {
				if op == opcode.CMSGGossipHello {
					t.Fatal("HELLO physically written", kind)
				}
			}
		})
	}
}

func TestReceivedPoseSeveralInterleavedProtocolACKsRetainOnlyCompleteCoverage(t *testing.T) {
	c, sock := newBodyContinuitySession(t)
	c.e.s.started = time.Now().Add(-time.Second)
	canFlyPacket(t, c, opcode.SMSGLoginVerifyWorld, positionBody(429, 10, 20, 30, 0))
	canFlyPacket(t, c, opcode.SMSGUpdateObject, bodyPlayerCreate(99, 10, 20, 30, 0))
	original := c.e.s.parsedOwnPose
	var waiting []*modv1.WorldPacket
	for i := uint32(0); i < 3; i++ {
		body := compressedBodyUpdates(t, bodyValuesBlock(42, 0x18, 75+i))
		if _, err := c.e.handlePacket(packet{opcode: opcode.SMSGCompressedUpdateObject, body: body}); err != nil {
			t.Fatal(err)
		}
		waiting = append(waiting, &modv1.WorldPacket{Opcode: opcode.SMSGCompressedUpdateObject, Payload: body, TransportScope: c.e.transport.snapshot()})
		if _, err := c.e.handlePacket(packet{opcode: opcode.SMSGMoveUnsetCanFly, body: canFlyOrder(99, 17+i)}); err != nil {
			t.Fatal(err)
		}
		if err := c.e.flushCanFlyClears(); err != nil {
			t.Fatal(err)
		}
	}
	if len(sock.opcodes) != 3 {
		t.Fatal("three distinct protocol orders did not write exactly once", sock.opcodes)
	}
	ctx := modsession.WithFlightpathWorldCheck(context.Background(), func() bool { return true })
	request := binary.LittleEndian.AppendUint64(nil, flightmasterTestGUID)
	for i, p := range waiting {
		if result := c.deliver(p); result != modcb.BodyUpdateHarmless {
			t.Fatal(result)
		}
		_, _, err := c.e.writeContext(ctx, opcode.CMSGGossipHello, request, original.TransportScope)
		if i < 2 && !modcb.PacketWasNotDispatched(err) {
			t.Fatal("an unclassified hole was invented", i, err)
		}
		if i == 2 && err != nil {
			t.Fatal("complete three-order evidence discarded", err)
		}
	}
	if len(sock.opcodes) != 4 || sock.opcodes[3] != opcode.CMSGGossipHello {
		t.Fatal("unexpected physical replay", sock.opcodes)
	}
}
