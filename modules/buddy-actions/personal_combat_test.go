package buddyactions

import (
	"encoding/binary"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func personalCombatRig(t *testing.T) (*Service, *fakeSession, func(time.Duration)) {
	t.Helper()
	s, f, advance := rig(t)
	s.sessionID = f.party.SessionId
	f.world.VisitRevision = 1
	encounterTestPacket(t, s, opcode.SMSGLoginVerifyWorld, make([]byte, 20))
	if encounterTestRead(t, s, f).GetRecovery().GetCombatVisitId() != 1 {
		t.Fatal("no personal combat visit")
	}
	return s, f, advance
}

func TestPersonalCombatOverkillNeedsOneObservedDeath(t *testing.T) {
	for _, tt := range []struct {
		name   string
		source uint64
		excess uint32
		want   uint64
	}{
		{"duplicate", 42, 4, 42}, {"exact or nonlethal", 42, 0, 0},
		{"invalid", 42, 90, 0}, {"pet", 0xf140000000000012, 4, 0},
		{"self", 1, 4, 0}, {"conflict", 42, 4, 0},
		{"stale", 42, 4, 0}, {"new visit", 42, 4, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, f, advance := personalCombatRig(t)
			hit := func(source uint64) {
				p := meleeDamageFixture(source, 1, 80, 0)
				binary.LittleEndian.PutUint32(p[8+len(packedGUID(source))+len(packedGUID(1)):], tt.excess)
				encounterTestPacket(t, s, opcode.SMSGAttackerstateupdate, p)
			}
			hit(tt.source)
			switch tt.name {
			case "duplicate":
				hit(tt.source)
			case "stale":
				advance(4 * time.Second)
			case "conflict":
				hit(43)
			case "new visit":
				encounterTestPacket(t, s, opcode.SMSGNewWorld, make([]byte, 20))
				f.world.VisitRevision++
			}
			if before := encounterTestRead(t, s, f).Recovery; before.DeathEpoch != 0 || before.DeathOverkillSourceGuid != 0 {
				t.Fatal("damage alone became a death", before)
			}
			f.world.Self.Alive, f.world.Self.Health = false, 0
			for i := 0; i < 2; i++ {
				r := encounterTestRead(t, s, f).Recovery
				if r.DeathEpoch != 1 || r.DeathOverkillSourceGuid != tt.want || r.CombatVisitId != f.world.VisitRevision {
					t.Fatal("death evidence", r)
				}
				hit(77)
			}
			f.world.Self.Alive, f.world.Self.Health = true, 70
			encounterTestRead(t, s, f)
			f.world.Self.Alive, f.world.Self.Health = false, 0
			if r := encounterTestRead(t, s, f).Recovery; r.DeathEpoch != 2 || r.DeathOverkillSourceGuid != 0 {
				t.Fatal("carried a hit into the next death", r)
			}
		})
	}
}

func TestPersonalCombatSpellAndPersonalKillOnly(t *testing.T) {
	s, f, _ := personalCombatRig(t)
	p := append(packedGUID(1), packedGUID(42)...)
	tail := make([]byte, 32)
	tail[0], tail[4], tail[8], tail[12] = 1, 90, 6, 4
	encounterTestPacket(t, s, opcode.SMSGSpellnonmeleedamagelog, append(p, tail...))
	f.world.Self.Alive, f.world.Self.Health = false, 0
	if r := encounterTestRead(t, s, f).Recovery; r.DeathEpoch != 1 || r.DeathOverkillSourceGuid != 42 {
		t.Fatal("spell evidence", r)
	}
	kill := func(source, target uint64) {
		b := binary.LittleEndian.AppendUint64(nil, source)
		encounterTestPacket(t, s, opcode.SMSGPartykilllog, binary.LittleEndian.AppendUint64(b, target))
	}
	kill(3, 42)
	kill(0xf140000000000012, 42)
	kill(1, 0)
	if r := encounterTestRead(t, s, f).Recovery; r.PersonalKillRevision != 0 {
		t.Fatal("false personal credit", r)
	}
	kill(1, 42)
	kill(3, 44)
	if r := encounterTestRead(t, s, f).Recovery; r.PersonalKillRevision != 1 || r.PersonalKillTargetGuid != 42 {
		t.Fatal("personal kill", r)
	}
	encounterTestPacket(t, s, opcode.SMSGNewWorld, make([]byte, 20))
	f.world.VisitRevision++
	if r := encounterTestRead(t, s, f).Recovery; r.PersonalKillRevision != 0 || r.DeathOverkillSourceGuid != 0 {
		t.Fatal("credited across visits", r)
	}
}
