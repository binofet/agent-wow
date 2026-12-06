package buddyworld

import (
	"testing"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func TestConfiguredOwnerWorldTracksOnlyChosenOwnerAcrossVisits(t *testing.T) {
	s, err := NewServiceWithOwner(92, 91)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		packet(t, s, opcode.SMSGLoginVerifyWorld, login())
		packet(t, s, opcode.SMSGUpdateObject, createFixture(92, vitalFields()))
		packet(t, s, opcode.SMSGUpdateObject, createFixture(3, vitalFields()))
		packet(t, s, opcode.MSGMoveHeartbeat, independentMovement(t, 3, 300))
		before := packet(t, s, opcode.SMSGUpdateObject, createFixture(91, vitalFields()))
		if before.Owner.GetGuid() != 91 || before.Self.GetGuid() != 92 {
			t.Fatal("configured owner lost at visit binding", before)
		}
		r := packet(t, s, opcode.MSGMoveHeartbeat, independentMovement(t, 91, 9))
		if r.Owner.GetGuid() != 91 || !r.Owner.GetPresent() || r.Owner.GetX() != 9 || r.Self.GetGuid() != 92 {
			t.Fatal("owner91 observation not retained", r)
		}
		packet(t, s, opcode.MSGMoveHeartbeat, independentMovement(t, 3, 400))
		if got := s.state.players[1]; got.guid != 91 || got.x != 9 {
			t.Fatal("human3 replaced configured owner", got)
		}
	}
	legacy := NewService(1)
	if legacy.state.players[1].guid != 3 || NewIndependentService(91).state.players[1].guid != 0 {
		t.Fatal("default or independent binding changed")
	}
	for _, owner := range []uint64{0, 92, 1 << 48, 1 << 32} {
		if _, err := NewServiceWithOwner(92, owner); err == nil {
			t.Fatal("invalid configured owner accepted", owner)
		}
	}
}
