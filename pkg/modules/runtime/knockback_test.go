package modrt

import (
	"context"
	"encoding/binary"
	"math"
	"testing"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
)

func TestKnockbackReportIsBoundToNativeCallerAndActualOrder(t *testing.T) {
	m := catalogManager(t, 4, "aw-4")
	scope := &modv1.TransportScope{ConnectionId: "actual", SelfGuid: 4, VisitBound: true, VisitRevision: 8, MotionRevision: 22}
	body := make([]byte, 22)
	body[0], body[1] = 1, 4
	binary.LittleEndian.PutUint32(body[6:], math.Float32bits(1))
	received := &modv1.WorldPacket{Opcode: opcode.SMSGMoveKnockBack, Payload: body, TransportScope: scope}
	m.session.KnockbackReport = func(p *modv1.WorldPacket, land bool) *modv1.WorldPacket {
		if !proto.Equal(p, received) {
			return nil
		}
		op := uint32(opcode.CMSGMoveKnockBackAck)
		if land {
			op = opcode.MSGMoveFallLand
		}
		return &modv1.WorldPacket{Opcode: op, TransportScope: scope, Payload: []byte{1}}
	}
	for _, mode := range []string{"actions", "world", "trade", "wrong_guid", "stale", "unbound", "truncated", "closing"} {
		p := proto.Clone(received).(*modv1.WorldPacket)
		caller := actionsModule
		switch mode {
		case "world":
			caller = "buddy-world"
		case "trade":
			caller = "buddy-trade"
		case "wrong_guid":
			p.Payload[1] = 5
		case "stale":
			p.TransportScope.MotionRevision--
		case "unbound":
			p.TransportScope.VisitBound = false
		case "truncated":
			p.Payload = p.Payload[:21]
		case "closing":
			m.closing = true
		}
		request, _ := anypb.New(p)
		out, err := m.invokeModule(context.Background(), caller, &modv1.InvokeModuleRequest{Module: "session", Method: modcb.KnockbackReportMethod, Request: request})
		if mode == "actions" || mode == "world" {
			result := &modv1.WorldPacket{}
			if err != nil || out.Result.UnmarshalTo(result) != nil || (result.Opcode == opcode.MSGMoveFallLand) != (mode == "world") {
				t.Fatal(mode, err, result)
			}
		} else if err == nil || mode == "trade" && status.Code(err) != codes.PermissionDenied {
			t.Fatal(mode, err)
		}
	}
}

func TestStandingPlacementReportUsesExistingPrivateForcedMotionReader(t *testing.T) {
	m := catalogManager(t, 4, "aw-4")
	scope := &modv1.TransportScope{ConnectionId: "observed-connection", SelfGuid: 4, VisitRevision: 8, VisitBound: true, MotionRevision: 22}
	wire := make([]byte, 36)
	wire[0], wire[1], wire[2] = 1, 4, 7
	order := &modv1.WorldPacket{Opcode: opcode.MSGMoveTeleportAck, Payload: wire, TransportScope: scope}
	m.session.KnockbackReport = func(in *modv1.WorldPacket, land bool) *modv1.WorldPacket {
		if !proto.Equal(in, order) {
			return nil
		}
		op := uint32(opcode.MSGMoveTeleportAck)
		if land {
			op = opcode.MSGMoveFallLand
		}
		return &modv1.WorldPacket{Opcode: op, TransportScope: scope}
	}
	read := func(caller string, packet *modv1.WorldPacket) (uint32, error) {
		req, err := anypb.New(packet)
		if err != nil {
			t.Fatal(err)
		}
		response, err := m.invokeModule(context.Background(), caller, &modv1.InvokeModuleRequest{Module: "session", Method: modcb.KnockbackReportMethod, Request: req})
		if err != nil {
			return 0, err
		}
		var result modv1.WorldPacket
		if err := response.GetResult().UnmarshalTo(&result); err != nil {
			t.Fatal(err)
		}
		return result.Opcode, nil
	}
	for caller, want := range map[string]uint32{actionsModule: opcode.MSGMoveTeleportAck, "buddy-world": opcode.MSGMoveFallLand} {
		if got, err := read(caller, order); err != nil || got != want {
			t.Fatal(caller, got, err)
		}
	}
	foreign := proto.Clone(order).(*modv1.WorldPacket)
	foreign.Opcode = opcode.MSGMoveTeleport
	if _, err := read(actionsModule, foreign); err == nil {
		t.Fatal("observer broadcast was accepted as own order")
	}
	if _, err := read("buddy-party", order); status.Code(err) != codes.PermissionDenied {
		t.Fatal("unexpected foreign caller result", err)
	}
}
