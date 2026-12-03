package world

import (
	"context"
	"encoding/binary"
	"strings"
	"testing"
	"time"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/status"
)

const flightmasterTestGUID = uint64(0xf130000625000045)

func TestFlightmasterQueryScopeRequiresTheSameKnownPhysicalGroundStop(t *testing.T) {
	for _, change := range []string{"status", "menu", "paid hop", "gossip hello", "gossip zero option", "missing World confirmation", "new STOP at same coordinate",
		"new START", "new uncertain write", "own correction", "same map new visit", "active impulse",
		"not actually stationary", "activation packet", "missing GUID"} {
		t.Run(change, func(t *testing.T) {
			c := &scopeWriteConn{}
			e := scopedBodyEngine(t, c)
			body := ownReportPacket(t, 0)
			if change == "not actually stationary" {
				body = ownReportPacket(t, 1)
			}
			if _, _, err := e.writeContext(context.Background(), opcode.MSGMoveStop, body); err != nil {
				t.Fatal(err)
			}
			scope := e.transport.snapshot()
			ctx := modsession.WithFlightpathWorldCheck(context.Background(), func() bool { return true })
			payload := binary.LittleEndian.AppendUint64(nil, flightmasterTestGUID)
			code := uint32(opcode.CMSGTaxinodeStatusQuery)
			switch change {
			case "menu":
				code = opcode.CMSGTaxiqueryavailablenodes
			case "paid hop":
				code = opcode.CMSGActivatetaxi
				payload = binary.LittleEndian.AppendUint32(payload, 6)
				payload = binary.LittleEndian.AppendUint32(payload, 8)
			case "gossip hello":
				code = opcode.CMSGGossipHello
			case "gossip zero option":
				code = opcode.CMSGGossipSelectOption
				payload = binary.LittleEndian.AppendUint64(payload, 0)
			case "missing World confirmation":
				ctx = context.Background()
			case "new STOP at same coordinate":
				e.write(opcode.MSGMoveStop, body)
			case "new START":
				e.write(opcode.MSGMoveStartForward, ownReportPacket(t, 1))
			case "new uncertain write":
				c.fail = true
				if _, _, err := e.writeContext(context.Background(), opcode.MSGMoveStartForward, ownReportPacket(t, 1)); err == nil {
					t.Fatal("fixture did not fail")
				}
				c.fail = false
			case "own correction":
				e.observeTransportScope(opcode.SMSGMonsterMove, scopeSpline(99, 3, false, 12))
			case "same map new visit":
				e.observeTransportScope(opcode.SMSGNewWorld, positionBody(0, 1, 2, 3, .5))
			case "active impulse":
				e.impulse = &knockbackMotion{}
			case "activation packet":
				code = opcode.CMSGActivatetaxi
			case "missing GUID":
				payload = make([]byte, 8)
			}
			before := c.writes
			_, _, err := e.writeContext(ctx, code, payload, scope)
			if change == "status" || change == "menu" || change == "paid hop" || change == "gossip hello" || change == "gossip zero option" {
				if err != nil || c.writes != before+1 {
					t.Fatal(err, c.writes)
				}
			} else if !modcb.PacketWasNotDispatched(err) || c.writes != before {
				t.Fatal("stale proof reached game transport", change, err, c.writes)
			}
		})
	}
}

func TestFlightmasterSocketDrainsAlreadyReceivedTargetMovementOrDespawn(t *testing.T) {
	for _, pair := range []struct{ incoming, outgoing uint16 }{
		{opcode.SMSGMonsterMove, opcode.CMSGTaxinodeStatusQuery}, {opcode.SMSGDestroyObject, opcode.CMSGTaxinodeStatusQuery},
		{opcode.SMSGMonsterMove, opcode.CMSGActivatetaxi}, {opcode.SMSGDestroyObject, opcode.CMSGActivatetaxi},
		{opcode.SMSGDestroyObject, opcode.CMSGGossipHello}, {opcode.SMSGGossipComplete, opcode.CMSGGossipSelectOption},
	} {
		code := pair.incoming
		t.Run(opcode.WorldName(uint32(code))+"/"+opcode.WorldName(uint32(pair.outgoing)), func(t *testing.T) {
			c := &scopeWriteConn{}
			e := scopedBodyEngine(t, c)
			rt := &scopeObservedRuntime{observedRuntime: newObserved(), facts: make(chan *modv1.WorldPacket, 128)}
			e.s.modules, e.s.ctx, e.s.started = rt, context.Background(), time.Now()
			e.s.abort, e.s.startLogin, e.s.writes = make(chan struct{}), make(chan struct{}), make(chan writeRequest)
			if _, _, err := e.writeContext(context.Background(), opcode.MSGMoveStop, ownReportPacket(t, 0)); err != nil {
				t.Fatal(err)
			}
			stop := e.transport.snapshot()
			ready := make(chan packet, 1)
			payload := scopeSpline(flightmasterTestGUID, 1, false, 30)
			if code == opcode.SMSGDestroyObject {
				payload = append(binary.LittleEndian.AppendUint64(nil, flightmasterTestGUID), 0)
			}
			if code == opcode.SMSGGossipComplete {
				payload = nil
			}
			armed := true
			c.deadline = func() {
				if armed {
					armed = false
					ready <- packet{opcode: code, body: payload}
				}
			}
			done := make(chan error, 1)
			go func() { done <- e.loop(ready) }()
			t.Cleanup(func() {
				close(e.s.abort)
				<-done
				if e.pongTimer != nil {
					e.pongTimer.Stop()
				}
				rt.Stop()
				rt.Close()
			})
			ctx := modsession.WithFlightpathWorldCheck(context.Background(), func() bool { return len(rt.facts) == 0 })
			body := binary.LittleEndian.AppendUint64(nil, flightmasterTestGUID)
			if pair.outgoing == opcode.CMSGActivatetaxi {
				body = binary.LittleEndian.AppendUint32(body, 6)
				body = binary.LittleEndian.AppendUint32(body, 8)
			}
			if pair.outgoing == opcode.CMSGGossipSelectOption {
				body = binary.LittleEndian.AppendUint64(body, 0)
			}
			req := writeRequest{ctx: ctx, op: uint32(pair.outgoing), body: body, transportScope: stop, reply: make(chan error, 1)}
			e.s.writes <- req
			select {
			case err := <-req.reply:
				if !modcb.PacketWasNotDispatched(err) || c.writes != 1 {
					t.Fatal("old NPC snapshot survived final physical drain", err, c.writes)
				}
			case <-time.After(time.Second):
				t.Fatal("socket did not finish the query")
			}
			select {
			case p := <-rt.facts:
				if p.Opcode != uint32(code) || p.TransportScope.MotionRevision != stop.MotionRevision {
					t.Fatal("fixture did not isolate NPC-only change", p, stop)
				}
			default:
				t.Fatal("received NPC change never reached the ordered queue")
			}
		})
	}
}

func TestFreeFlightmasterUsesOriginalReceivedBodyAtSocket(t *testing.T) {
	c, conn := newBodyContinuitySession(t)
	c.observe(opcode.SMSGLoginVerifyWorld, positionBody(1, 8, 9, 10, 0))
	c.observe(opcode.SMSGUpdateObject, bodyPlayerCreate(23, 4, 5, 6, 0))
	_, own := c.observe(opcode.SMSGUpdateObject, bodyPlayerCreate(99, 8, 9, 10, 0))
	c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(23, 0x18, 75)))
	ctx := modsession.WithFlightpathWorldCheck(context.Background(), func() bool { return true })
	npc := binary.LittleEndian.AppendUint64(nil, flightmasterTestGUID)
	buy := binary.LittleEndian.AppendUint32(append([]byte(nil), npc...), 6)
	buy = binary.LittleEndian.AppendUint32(buy, 8)
	if _, _, err := c.e.writeContext(ctx, opcode.CMSGActivatetaxi, buy, own.TransportScope); !modcb.PacketWasNotDispatched(err) || conn.writes != 0 {
		t.Fatal("received body authorized a fare", err)
	}
	if _, _, err := c.e.writeContext(ctx, opcode.CMSGTaxinodeStatusQuery, npc, own.TransportScope); err != nil || conn.writes != 1 {
		t.Fatal("stationary received body did not reach free query", err, conn.opcodes)
	}
	c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x18, 0), bodyValuesBlock(99, 0x18, 100)))
	if _, _, err := c.e.writeContext(ctx, opcode.CMSGTaxiqueryavailablenodes, npc, own.TransportScope); !modcb.PacketWasNotDispatched(err) || conn.writes != 1 {
		t.Fatal("disproved old source authorized free discovery", err, conn.opcodes)
	}
}

func TestGossipUsesReceivedStationaryBodyAfterPostureChange(t *testing.T) {
	for _, tc := range []struct{ change, refusal string }{
		{"hello", ""}, {"select", ""}, {"new pose", "stationary_source_changed"},
		{"client starts moving", "newer_client_movement"}, {"restricted posture", "own_restricted_stand_state"},
		{"control loss", "own_motion_or_control"}, {"positive control", "own_motion_or_control"}, {"channel active", "own_"}, {"pending speed order", "own_movement_rate_ack_pending"},
		{"unobserved update", modcb.BodyUpdateMissing}, {"menu replaced", "world_or_menu_changed"},
	} {
		t.Run(tc.change, func(t *testing.T) {
			c, conn := newBodyContinuitySession(t)
			c.observe(opcode.SMSGLoginVerifyWorld, positionBody(1, 8, 9, 10, 0))
			_, received := c.observe(opcode.SMSGUpdateObject, bodyPlayerCreate(99, 8, 9, 10, 0))
			c.observe(opcode.SMSGStandstateUpdate, []byte{1})
			if c.e.ownMovementReport != nil || c.e.s.parsedOwnPose == nil {
				t.Fatal("expected a received body with no preceding client movement")
			}
			op := uint32(opcode.CMSGGossipHello)
			body := binary.LittleEndian.AppendUint64(nil, flightmasterTestGUID)
			switch tc.change {
			case "select":
				op = opcode.CMSGGossipSelectOption
				body = binary.LittleEndian.AppendUint64(body, 0)
			case "new pose":
				c.observe(opcode.SMSGUpdateObject, bodyPlayerCreate(99, 16, 9, 10, 0))
			case "client starts moving":
				if _, _, err := c.e.writeContext(context.Background(), opcode.MSGMoveStartForward, ownReportPacket(t, 1)); err != nil {
					t.Fatal(err)
				}
			case "restricted posture":
				c.observe(opcode.SMSGStandstateUpdate, []byte{7})
			case "control loss":
				c.observe(opcode.SMSGClientControlUpdate, []byte{1, 99, 0})
			case "positive control":
				c.observe(opcode.SMSGClientControlUpdate, []byte{1, 99, 1})
			case "channel active":
				c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x14, 123), bodyValuesBlock(99, 0x15, 0), bodyValuesBlock(99, 0x16, 32783)))
			case "pending speed order":
				c.observe(opcode.SMSGForceSwimSpeedChange, rateTestOrder(99, opcode.SMSGForceSwimSpeedChange, 31, 6.25))
			case "unobserved update":
				c.e.observeTransportScope(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x18, 0)))
			}
			ctx := modsession.WithFlightpathWorldCheck(context.Background(), func() bool { return tc.change != "menu replaced" })
			before := conn.writes
			_, _, err := c.e.writeContext(ctx, op, body, received.TransportScope)
			if tc.refusal == "" {
				if err != nil || conn.writes != 1 || conn.opcodes[0] != op || c.e.ownMovementReport != nil {
					t.Fatal("classified posture lost the stationary gossip source", err, conn.opcodes)
				}
			} else if !modcb.PacketWasNotDispatched(err) || conn.writes != before || !strings.HasPrefix(status.Convert(err).Message(), "gossip before write: "+tc.refusal) {
				t.Fatal("gossip used a superseded or unresolved observation", err, conn.opcodes)
			}
			if tc.change == "control loss" || tc.change == "positive control" {
				bit := "0"
				if tc.change == "positive control" {
					bit = "1"
				}
				want := "gossip before write: own_motion_or_control producer_op=0x159 producer=control same_self=true enabled=" + bit
				text := status.Convert(err).Message()
				if text != want || len(text) > 200 || strings.Contains(text, received.TransportScope.ConnectionId) {
					t.Fatal("lost/redacted actual bounded producer", text)
				}
			}

		})
	}
}
