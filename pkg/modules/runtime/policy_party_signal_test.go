package modrt

import (
	"bytes"
	"context"
	"encoding/binary"
	"strings"
	"testing"
	"time"

	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// Attached Lua sends a raid mark and a party addon message through the real
// dispatcher, installed descriptors, native Actions service and scoped callback.
func TestAttachedLuaPartySignalsWriteTheExactReservedPackets(t *testing.T) {
	m, native, cb := friendlyEncounterManager(t)
	const requestID = "party-signal/selected-action"
	policy := strings.Replace(idleInteractionPolicy, "action=frame.input.request", "action=frame.input.request, actionRequestId=frame.input.requestId", 1)
	p, err := m.StartPolicyWithOptions(context.Background(), policy, behavior.SessionOptions{ExecutionLimit: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	scope := &modv1.TransportScope{ConnectionId: "party-fixture", SelfGuid: 22, VisitBound: true, VisitRevision: 9, MotionRevision: 21}
	native.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGNewWorld, Payload: make([]byte, 20), TransportScope: scope})
	cb.world.VisitRevision = 2
	cb.party = &partyv1.StateResponse{SessionId: friendlyEncounterSession, Group: &partyv1.Group{Known: true, InGroup: true, GroupGuid: 77, LeaderGuid: 22,
		Members: []*partyv1.Member{{Guid: 22, Online: true, Self: true}, {Guid: 42, Online: true}}}}
	enemy := uint64(0xf130002c37000001)
	cb.world.NearbyCreatures = append(cb.world.NearbyCreatures, &worldv1.CreatureState{Guid: enemy, Present: true, MapKnown: true, PositionKnown: true})
	type write struct {
		code uint32
		body []byte
	}
	var writes []write
	m.session.SendScopedPacket = func(ctx context.Context, code uint32, body []byte, scope *modv1.TransportScope) error {
		origin := modsession.WriteOriginFromContext(ctx)
		if origin.Writer != "lua" || origin.SessionID != friendlyEncounterSession || origin.Module != actionsModule || origin.ActionID == "" ||
			scope.GetConnectionId() != "party-fixture" || scope.VisitRevision != 9 {
			t.Fatal("physical write lost provenance", origin, scope)
		}
		writes = append(writes, write{code, append([]byte(nil), body...)})
		return nil
	}
	step := func(capability string, fields map[string]any) *behavior.ActionReceipt {
		t.Helper()
		fields["capability"], fields["sessionId"], fields["selfGuid"], fields["visitId"], fields["expectedGroupGuid"] = capability, friendlyEncounterSession, "22", "2", "77"
		ctx := context.WithValue(context.Background(), policyEncounterVisitKey{}, policyEncounterObservation{visit: 2, sequence: "observed"})
		_, receipt, err := p.Step(ctx, map[string]any{"request": fields, "requestId": requestID}, nil)
		if receipt == nil || err != nil && receipt.Outcome != behavior.ActionNotDispatched {
			t.Fatalf("%s: %#v %v", capability, receipt, err)
		}
		return receipt
	}
	r := step("set_raid_mark", map[string]any{"icon": float64(8), "targetGuid": "17379391151924051969"})
	if r.Outcome != behavior.ActionSettledUnverified || r.Payload["transport_written"] != true || r.Payload["policy_request_id"] != requestID {
		t.Fatalf("mark receipt %#v", r)
	}
	r = step("send_party_message", map[string]any{"body": "pull|p1|hold|59,399,-4"})
	if r.Outcome != behavior.ActionSettledUnverified || r.Payload["transport_written"] != true {
		t.Fatalf("message receipt %#v", r)
	}
	if len(writes) != 2 || writes[0].code != opcode.MSGRaidTargetUpdate || !bytes.Equal(writes[0].body, binary.LittleEndian.AppendUint64([]byte{7}, enemy)) ||
		writes[1].code != opcode.CMSGMessagechat || !bytes.HasSuffix(writes[1].body, []byte("WBPARTY1\tpull|p1|hold|59,399,-4\x00")) {
		t.Fatalf("writes %#v", writes)
	}
	// Malformed Lua input never reaches the module or the wire.
	for _, bad := range []map[string]any{{"icon": float64(9), "targetGuid": "1"}, {"icon": float64(8), "targetGuid": "22"}, {"icon": 1.5, "targetGuid": "0"}} {
		r = step("set_raid_mark", bad)
		if r.Outcome != behavior.ActionNotDispatched {
			t.Fatalf("accepted %v: %#v", bad, r)
		}
	}
	r = step("send_party_message", map[string]any{"body": "line\nbreak"})
	if r.Outcome != behavior.ActionNotDispatched || len(writes) != 2 {
		t.Fatalf("accepted control byte %#v %d", r, len(writes))
	}
}
