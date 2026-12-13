package modrt

import (
	"bytes"
	"context"
	"encoding/binary"
	"strings"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/behavior"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// A minimal SMSG_PET_SPELLS for one summoned demon with an empty spell list.
func runtimePetBar(guid uint64) []byte {
	p := binary.LittleEndian.AppendUint64(nil, guid)
	p = binary.LittleEndian.AppendUint16(p, 17)
	p = binary.LittleEndian.AppendUint32(p, 0)
	p = append(p, 1, 1, 0, 0)
	p = append(p, make([]byte, 40)...)
	return append(p, 0, 0)
}

// Attached Lua presses pet-bar buttons through the real dispatcher, installed
// descriptors, native Actions service and scoped callback.
func TestAttachedLuaPetActionsWriteTheExactReservedPackets(t *testing.T) {
	m, native, cb := friendlyEncounterManager(t)
	policy := strings.Replace(idleInteractionPolicy, "action=frame.input.request", "action=frame.input.request, actionRequestId=frame.input.requestId", 1)
	p, err := m.StartPolicyWithOptions(context.Background(), policy, behavior.SessionOptions{ExecutionLimit: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	scope := &modv1.TransportScope{ConnectionId: "pet-fixture", SelfGuid: 22, VisitBound: true, VisitRevision: 9, MotionRevision: 21}
	native.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGNewWorld, Payload: make([]byte, 20), TransportScope: scope})
	cb.world.VisitRevision = 2
	const pet = uint64(0xf14000045e000017)
	native.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGPetSpells, Payload: runtimePetBar(pet)})
	type write struct {
		code uint32
		body []byte
	}
	var writes []write
	m.session.SendScopedPacket = func(ctx context.Context, code uint32, body []byte, scope *modv1.TransportScope) error {
		origin := modsession.WriteOriginFromContext(ctx)
		if origin.Writer != "lua" || origin.SessionID != friendlyEncounterSession || origin.Module != actionsModule || origin.ActionID == "" ||
			scope.GetConnectionId() != "pet-fixture" || scope.VisitRevision != 9 {
			t.Fatal("physical write lost provenance", origin, scope)
		}
		writes = append(writes, write{code, append([]byte(nil), body...)})
		return nil
	}
	step := func(fields map[string]any) *behavior.ActionReceipt {
		t.Helper()
		fields["capability"], fields["sessionId"], fields["selfGuid"], fields["visitId"], fields["petGuid"] = "pet_action", friendlyEncounterSession, "22", "2", "17383894580407042071"
		ctx := context.WithValue(context.Background(), policyEncounterVisitKey{}, policyEncounterObservation{visit: 2, sequence: "observed"})
		_, receipt, err := p.Step(ctx, map[string]any{"request": fields, "requestId": "pet/selected"}, nil)
		if receipt == nil || err != nil && receipt.Outcome != behavior.ActionNotDispatched {
			t.Fatalf("%v: %#v %v", fields, receipt, err)
		}
		return receipt
	}
	enemy := "17379391151924051969"
	r := step(map[string]any{"kind": "spell", "value": float64(6358), "targetGuid": enemy})
	if r.Outcome != behavior.ActionSettledUnverified || r.Payload["transport_written"] != true {
		t.Fatalf("seduction receipt %#v", r)
	}
	r = step(map[string]any{"kind": "autocast", "value": float64(6358), "enabled": false})
	if r.Outcome != behavior.ActionSettledUnverified || r.Payload["transport_written"] != true {
		t.Fatalf("autocast receipt %#v", r)
	}
	want := binary.LittleEndian.AppendUint64(nil, pet)
	want = binary.LittleEndian.AppendUint32(want, 6358|0xC1<<24)
	want = binary.LittleEndian.AppendUint64(want, 0xf130002c37000001)
	off := append(binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint64(nil, pet), 6358), 0)
	if len(writes) != 2 || writes[0].code != opcode.CMSGPetAction || !bytes.Equal(writes[0].body, want) ||
		writes[1].code != opcode.CMSGPetSpellAutocast || !bytes.Equal(writes[1].body, off) {
		t.Fatalf("writes %#v", writes)
	}
	// Malformed Lua input never reaches the module or the wire.
	for _, bad := range []map[string]any{
		{"kind": "command", "value": float64(2)},
		{"kind": "command", "value": float64(1), "targetGuid": enemy},
		{"kind": "spell", "value": 1.5, "targetGuid": enemy},
		{"kind": "teleport", "value": float64(1)},
		{"kind": "spell", "value": float64(6358), "targetGuid": "not-a-guid"},
	} {
		if r = step(bad); r.Outcome != behavior.ActionNotDispatched {
			t.Fatalf("accepted %v: %#v", bad, r)
		}
	}
	if len(writes) != 2 {
		t.Fatal("refused input reached the wire", len(writes))
	}
}
