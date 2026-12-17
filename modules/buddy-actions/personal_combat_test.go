package buddyactions

import (
	"context"
	"encoding/binary"
	"testing"
	"time"

	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func personalPacket(t *testing.T, s *Service, op uint32, p []byte) {
	t.Helper()
	scope := clonePortalScope(s.summoning.visitScope)
	if op == opcode.SMSGLoginVerifyWorld || op == opcode.SMSGNewWorld {
		// Transport and Actions visits use independent revision counters.
		scope = &modv1.TransportScope{ConnectionId: "wire-A", SelfGuid: s.selfGUID, VisitBound: true,
			VisitRevision: 7 + s.encounterVisit.revision, MapId: binary.LittleEndian.Uint32(p)}
	} else if scope != nil {
		scope.MotionRevision++ // movement does not change the visit
	}
	if _, err := s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: op, Payload: p, TransportScope: scope}); err != nil {
		t.Fatal(err)
	}
}

func personalCombatRig(t *testing.T) (*Service, *fakeSession, func(time.Duration)) {
	t.Helper()
	s, f, advance := rig(t)
	s.sessionID = f.party.SessionId
	f.world.VisitRevision = 1
	personalPacket(t, s, opcode.SMSGLoginVerifyWorld, make([]byte, 20))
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
				personalPacket(t, s, opcode.SMSGAttackerstateupdate, p)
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
				personalPacket(t, s, opcode.SMSGNewWorld, make([]byte, 20))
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
	personalPacket(t, s, opcode.SMSGSpellnonmeleedamagelog, append(p, tail...))
	f.world.Self.Alive, f.world.Self.Health = false, 0
	if r := encounterTestRead(t, s, f).Recovery; r.DeathEpoch != 1 || r.DeathOverkillSourceGuid != 42 {
		t.Fatal("spell evidence", r)
	}
	kill := func(source, target uint64) {
		b := binary.LittleEndian.AppendUint64(nil, source)
		personalPacket(t, s, opcode.SMSGPartykilllog, binary.LittleEndian.AppendUint64(b, target))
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
	personalPacket(t, s, opcode.SMSGNewWorld, make([]byte, 20))
	f.world.VisitRevision++
	if r := encounterTestRead(t, s, f).Recovery; r.PersonalKillRevision != 0 || r.DeathOverkillSourceGuid != 0 {
		t.Fatal("credited across visits", r)
	}
}

func TestPersonalCombatRejectsUnboundOrForeignReceipts(t *testing.T) {
	for _, why := range []string{"absent", "unbound", "connection", "body", "same map previous visit", "map", "missing entry", "wrong entry self", "wrong entry map"} {
		t.Run(why, func(t *testing.T) {
			s, f, _ := personalCombatRig(t)
			scope := clonePortalScope(s.summoning.visitScope)
			switch why {
			case "absent":
				scope = nil
			case "unbound":
				scope.VisitBound = false
			case "connection":
				scope.ConnectionId = "wire-B"
			case "body":
				scope.SelfGuid = 99
			case "same map previous visit":
				scope.VisitRevision--
			case "map":
				scope.MapId++
			case "missing entry":
				s.summoning.visitScope = nil
			case "wrong entry self":
				scope.SelfGuid = 99
				s.summoning.visitScope = clonePortalScope(scope)
			case "wrong entry map":
				scope.MapId++
				s.summoning.visitScope = clonePortalScope(scope)
			}
			deliver := func(op uint32, p []byte) {
				if _, err := s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: op, Payload: p, TransportScope: scope}); err != nil {
					t.Fatal(err)
				}
			}
			hit := meleeDamageFixture(42, 1, 80, 0)
			hit[12] = 4
			deliver(opcode.SMSGAttackerstateupdate, hit)
			tail := make([]byte, 32)
			tail[0], tail[4], tail[8], tail[12] = 1, 90, 6, 4
			deliver(opcode.SMSGSpellnonmeleedamagelog, append(append(packedGUID(1), packedGUID(42)...), tail...))
			log := binary.LittleEndian.AppendUint64(nil, 1)
			deliver(opcode.SMSGPartykilllog, binary.LittleEndian.AppendUint64(log, 42))
			f.world.Self.Alive, f.world.Self.Health = false, 0
			r := encounterTestRead(t, s, f).Recovery
			if r.DeathEpoch != 1 || r.DeathOverkillSourceGuid != 0 || r.PersonalKillTargetGuid != 0 || r.PersonalKillRevision != 0 {
				t.Errorf("foreign attribution: death %d, source %d, kill %d", r.DeathEpoch, r.DeathOverkillSourceGuid, r.PersonalKillTargetGuid)
			}
		})
	}
}

func TestPersonalCombatSlowerAliveReadCannotReopenDeath(t *testing.T) {
	s, f, _ := personalCombatRig(t)
	f.world.ObservedPackets = 100
	hit := meleeDamageFixture(42, 1, 80, 0)
	hit[12] = 4
	personalPacket(t, s, opcode.SMSGAttackerstateupdate, hit)
	// The unlocked World read saw alive 100. During the Party callback the
	// ordinary Actions snapshot takes the mutex and observes dead 101.
	h := &encounterReadHook{fakeSession: f, module: "buddy-party"}
	var snapshotErr error
	h.hook = func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		f.world.Self.Alive, f.world.Self.Health, f.world.ObservedPackets = false, 0, 101
		_, snapshotErr = s.snapshot(context.Background())
	}
	s.session = h
	out := encounterTestRead(t, s, f)
	if h.finished != nil {
		<-h.finished
	}
	if !h.completed || snapshotErr != nil {
		t.Fatal("snapshot hook", snapshotErr)
	}
	s.session = f
	if out.Reason != "world_observation_superseded" || out.Recovery != nil || len(out.Players) != 0 {
		t.Errorf("returned stale composite: reason %q, epoch %d", out.Reason, out.GetRecovery().GetDeathEpoch())
	}
	// An older direct snapshot also cannot regress the life cursor.
	f.world.Self.Alive, f.world.Self.Health, f.world.ObservedPackets = true, 100, 100
	s.mu.Lock()
	_, err := s.snapshot(context.Background())
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if s.recovery.lastObservedAlive {
		t.Error("older snapshot reopened life")
	}
	f.world.Self.Alive, f.world.Self.Health, f.world.ObservedPackets = false, 0, 101
	if r := encounterTestRead(t, s, f).Recovery; r.DeathEpoch != 1 || r.DeathOverkillSourceGuid != 42 {
		t.Errorf("same death repeated: epoch %d source %d", r.DeathEpoch, r.DeathOverkillSourceGuid)
	}
	f.world.Self.Alive, f.world.Self.Health, f.world.ObservedPackets = true, 80, 102
	encounterTestRead(t, s, f)
	f.world.Self.Alive, f.world.Self.Health, f.world.ObservedPackets = false, 0, 101
	if stale := encounterTestRead(t, s, f); stale.Reason != "world_observation_superseded" ||
		!s.recovery.lastObservedAlive || s.recovery.state.DeathEpoch != 1 {
		t.Fatal("old death displaced observed revival")
	}
	f.world.VisitRevision++
	personalPacket(t, s, opcode.SMSGNewWorld, make([]byte, 20))
	f.world.Self.Alive, f.world.Self.Health, f.world.ObservedPackets = true, 90, 1
	if r := encounterTestRead(t, s, f).Recovery; !r.GetAliveObserved() || r.GetCombatVisitId() != 2 {
		t.Fatal("new visit refused", r)
	}
}
