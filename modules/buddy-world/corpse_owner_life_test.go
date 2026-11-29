package buddyworld

import (
	"context"
	"encoding/binary"
	"testing"

	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func TestPartyRevivalRetiresOnlyTheObservedCorpse(t *testing.T) {
	s := NewService(1)
	const first = uint64(0xf101000000000001)
	scope := &modv1.TransportScope{ConnectionId: "priest", SelfGuid: 1, VisitBound: true, VisitRevision: 8, MotionRevision: 1}
	deliver := func(op uint32, payload []byte) []*worldv1.CorpseState {
		t.Helper()
		_, err := s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: op, Payload: payload, TransportScope: scope})
		if err != nil {
			t.Fatal(err)
		}
		view, err := s.Snapshot(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		return view.PlayerCorpses
	}
	status := func(guid byte, flags uint16) []byte {
		b := binary.LittleEndian.AppendUint32([]byte{1, guid}, 1)
		return binary.LittleEndian.AppendUint16(b, flags)
	}
	deliver(opcode.SMSGLoginVerifyWorld, login())
	deliver(opcode.SMSGPartyMemberStatsFull, groupFullFixture(5, 1))
	scope.MotionRevision++
	rows := deliver(opcode.SMSGUpdateObject, corpseFixture(first, 5, 4))
	if len(rows) != 1 || rows[0].OwnerObservedAliveAfterCreation {
		t.Fatal("life preceding this corpse was reused", rows)
	}
	for _, data := range [][]byte{status(7, 1), status(5, 5), status(5, 9), status(5, 0), append(status(5, 1), 0xff)} {
		rows = deliver(opcode.SMSGPartyMemberStats, data)
		if rows[0].OwnerObservedAliveAfterCreation {
			t.Fatal("unknown, ghost, dead or unrelated member treated as living", rows)
		}
	}
	// Other members' group reports need not advance the controlled character's motion clock.
	rows = deliver(opcode.SMSGPartyMemberStatsFull, groupFullFixture(5, 1))
	if !rows[0].OwnerObservedAliveAfterCreation || !rows[0].Present || rows[0].Flags != 4 {
		t.Fatal("later positive life missing or raw corpse changed", rows)
	}
	deliver(opcode.SMSGPartyMemberStats, status(5, 5))
	scope.MotionRevision++
	rows = deliver(opcode.SMSGUpdateObject, corpseFixture(first+1, 5, 4))
	if len(rows) != 2 || !rows[0].OwnerObservedAliveAfterCreation || rows[1].OwnerObservedAliveAfterCreation {
		t.Fatal("different death inherited old life", rows)
	}
}

func TestCorpseRetainsOnlyLaterObservedLivingPlayerVitals(t *testing.T) {
	s := NewService(1)
	const corpse = uint64(0xf101000000000001)
	packet(t, s, opcode.SMSGLoginVerifyWorld, login())
	packet(t, s, opcode.SMSGUpdateObject, objectFixture(5, 4, vitalFields()))
	packet(t, s, opcode.SMSGUpdateObject, corpseFixture(corpse, 5, 4))
	check := func(r *worldv1.SnapshotResponse, retired bool) {
		t.Helper()
		if len(r.PlayerCorpses) != 1 || r.PlayerCorpses[0].OwnerObservedAliveAfterCreation != retired {
			t.Fatal("corpse life witness", r.PlayerCorpses)
		}
	}
	check(packet(t, s, opcode.SMSGUpdateObject, deltaFixture(5, map[int]uint32{unitPower1: 15})), false)
	// A valid life update followed by a malformed block is not a committed observation.
	bad := deltaFixture(5, map[int]uint32{unitHealth: 60})
	binary.LittleEndian.PutUint32(bad, 2)
	check(packet(t, s, opcode.SMSGUpdateObject, append(bad, 0xff)), false)
	check(packet(t, s, opcode.SMSGUpdateObject, deltaFixture(5, map[int]uint32{unitHealth: 60, playerFlags: 0x10})), false)
	check(packet(t, s, opcode.SMSGUpdateObject, deltaFixture(5, map[int]uint32{playerFlags: 0})), true)
	check(packet(t, s, opcode.SMSGDestroyObject, binary.LittleEndian.AppendUint64(nil, 5)), true)
}
