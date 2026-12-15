package buddyworld

import (
	"context"
	"encoding/binary"
	"testing"
	"time"

	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func TestPartyMembersCarryTheLatestCoarseLocationOnlyWhenRequested(t *testing.T) {
	s := NewService(1)
	now := time.Unix(1000, 0)
	s.now = func() time.Time { return now }
	scope := &modv1.TransportScope{ConnectionId: "mage", SelfGuid: 1, VisitBound: true, VisitRevision: 8, MotionRevision: 1}
	deliver := func(op uint32, payload []byte) {
		t.Helper()
		if _, err := s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: op, Payload: payload, TransportScope: scope}); err != nil {
			t.Fatal(err)
		}
	}
	view := func(request *worldv1.SnapshotRequest) []*worldv1.PartyMemberLocation {
		t.Helper()
		r, err := s.Snapshot(context.Background(), request)
		if err != nil {
			t.Fatal(err)
		}
		return r.PartyMembers
	}
	// Member 5 out of sight: zone 12, then a later position-only delta.
	located := func(guid byte, x, y int16) []byte {
		b := binary.LittleEndian.AppendUint32([]byte{1, guid}, 1<<7|1<<8)
		b = binary.LittleEndian.AppendUint16(b, 12)
		b = binary.LittleEndian.AppendUint16(b, uint16(x))
		return binary.LittleEndian.AppendUint16(b, uint16(y))
	}
	deliver(opcode.SMSGLoginVerifyWorld, login())
	// Third-party reports do not advance this body's motion revision.
	deliver(opcode.SMSGPartyMemberStats, located(5, -8902, -181))
	deliver(opcode.SMSGPartyMemberStats, located(1, 0, 0)) // Self: never listed.
	now = now.Add(3 * time.Second)
	x, y := int16(-8890), int16(-170)
	moved := binary.LittleEndian.AppendUint32([]byte{1, 5}, 1<<8)
	moved = binary.LittleEndian.AppendUint16(moved, uint16(x))
	moved = binary.LittleEndian.AppendUint16(moved, uint16(y))
	deliver(opcode.SMSGPartyMemberStats, moved)
	now = now.Add(time.Second)
	if rows := view(&worldv1.SnapshotRequest{}); len(rows) != 0 {
		t.Fatal("party members in a snapshot that did not ask", rows)
	}
	for _, request := range []*worldv1.SnapshotRequest{{IncludePartyMembers: true}, {IncludePartyMembers: true, RequestedOnly: true}} {
		rows := view(request)
		if len(rows) != 1 || rows[0].Guid != 5 || !rows[0].PositionKnown || rows[0].X != -8890 || rows[0].Y != -170 ||
			rows[0].PositionAgeMs != 1000 || !rows[0].ZoneKnown || rows[0].ZoneId != 12 || rows[0].ZoneAgeMs != 4000 || rows[0].StatusKnown {
			t.Fatal("latest coarse location with per-part ages", request, rows)
		}
	}
	deliver(opcode.SMSGGroupDestroyed, nil)
	if rows := view(&worldv1.SnapshotRequest{IncludePartyMembers: true}); len(rows) != 0 {
		t.Fatal("members kept after leaving the group", rows)
	}
}
