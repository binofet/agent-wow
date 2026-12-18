package buddyactions

import (
	"context"
	"strings"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/encoding/protojson"
)

func incomingMeleeRig(t *testing.T) (*Service, *fakeSession, func(time.Duration)) {
	t.Helper()
	s, f, advance := personalCombatRig(t)
	f.world.Self.RaceKnown, f.world.Self.RaceId = true, 1
	for _, id := range []uint64{42, 43} {
		p := triagePlayer(f, id, 65)
		p.RaceKnown, p.RaceId = true, 2
		f.world.NearbyPlayers = append(f.world.NearbyPlayers, p)
	}
	return s, f, advance
}

func TestIncomingMeleePerOpponentAge(t *testing.T) {
	s, f, advance := incomingMeleeRig(t)
	row := func(id string) *actionsv1.EncounterPlayer {
		t.Helper()
		p := encounterTestRead(t, s, f).HostilePlayers[id]
		if p == nil {
			t.Fatal("missing hostile", id)
		}
		return p
	}
	if row("42").MeleeHitSelfAgeMs != nil {
		t.Fatal("invented hit")
	}
	personalPacket(t, s, opcode.SMSGAttackerstateupdate, meleeDamageFixture(42, 1, 17, 0))
	first := row("42")
	wire, err := protojson.Marshal(first)
	if err != nil || !strings.Contains(string(wire), `"meleeHitSelfAgeMs":"0"`) || first.SelectedTargetGuid != nil || row("43").MeleeHitSelfAgeMs != nil {
		t.Fatalf("age zero must be explicit and local to the attacker, got %s, %v", wire, err)
	}
	advance(320 * time.Millisecond)
	personalPacket(t, s, opcode.SMSGAttackerstateupdate, meleeDamageFixture(43, 1, 5, 0))
	advance(20 * time.Millisecond)
	if a, b := row("42"), row("43"); a.GetMeleeHitSelfAgeMs() != 340 || b.GetMeleeHitSelfAgeMs() != 20 || first.GetMeleeHitSelfAgeMs() != 0 {
		t.Fatal("independent hit clocks", a, b)
	}
	personalPacket(t, s, opcode.SMSGAttackerstateupdate, meleeDamageFixture(42, 1, 7, 0))
	advance(4 * time.Second)
	if got := row("42").GetMeleeHitSelfAgeMs(); got != 4000 {
		t.Fatal("age after next hit", got)
	}
	advance(-5 * time.Second)
	if row("42").MeleeHitSelfAgeMs != nil {
		t.Fatal("clock reversal fabricated current hit")
	}
}

func TestIncomingMeleeRequiresDirectScopedDamage(t *testing.T) {
	s, f, _ := incomingMeleeRig(t)
	hit := meleeDamageFixture(42, 1, 17, 0)
	otherScope := clonePortalScope(s.summoning.visitScope)
	otherScope.VisitRevision++
	for _, scope := range []*modv1.TransportScope{nil, otherScope} {
		if _, err := s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGAttackerstateupdate, Payload: hit, TransportScope: scope}); err != nil {
			t.Fatal(err)
		}
	}
	for _, b := range [][]byte{hit[:len(hit)-1], meleeDamageFixture(42, 1, 0, 0), meleeDamageFixture(42, 1, 1, 0x10), meleeDamageFixture(42, 3, 4, 0), meleeDamageFixture(1, 42, 3, 0)} {
		personalPacket(t, s, opcode.SMSGAttackerstateupdate, b)
	}
	tail := make([]byte, 32)
	tail[0], tail[4], tail[12] = 1, 40, 4
	personalPacket(t, s, opcode.SMSGSpellnonmeleedamagelog, append(append(packedGUID(1), packedGUID(42)...), tail...))
	if p := encounterTestRead(t, s, f).HostilePlayers["42"]; p == nil || p.MeleeHitSelfAgeMs != nil {
		t.Fatal("false melee proof", p)
	}
}

func TestIncomingMeleeRetiresOnDeathAndVisit(t *testing.T) {
	s, f, _ := incomingMeleeRig(t)
	hit := func() { personalPacket(t, s, opcode.SMSGAttackerstateupdate, meleeDamageFixture(42, 1, 17, 0)) }
	check := func(expect bool) {
		t.Helper()
		p := encounterTestRead(t, s, f).HostilePlayers["42"]
		if p == nil || (p.MeleeHitSelfAgeMs != nil) != expect {
			t.Fatalf("expected hit=%v, got %v", expect, p)
		}
	}
	hit()
	check(true)
	f.world.Self.Health, f.world.Self.Alive = 0, false
	check(false)
	hit()
	f.world.Self.Health, f.world.Self.Alive = 100, true
	check(false)
	hit()
	check(true)
	personalPacket(t, s, opcode.SMSGNewWorld, make([]byte, 20))
	f.world.VisitRevision++
	check(false)
	hit()
	check(true)
	f.world.NearbyPlayers[0].RaceId = 1
	if p := encounterTestRead(t, s, f).Players["42"]; p != nil && p.MeleeHitSelfAgeMs != nil {
		t.Fatal("hit on friendly row")
	}
}

func TestIncomingMeleeRetainsMostRecentDistinctAttackers(t *testing.T) {
	var hits incomingMelee
	now := time.Unix(1000, 0)
	for id := 1; id <= len(hits); id++ {
		hits.record(uint64(id), now)
	}
	hits.record(1, now.Add(time.Second))
	hits.record(100, now)
	if hits.age(2, now) != nil || hits.age(100, now) == nil {
		t.Fatal("unexpected eviction")
	}
	if age := hits.age(1, now.Add(2*time.Second)); age == nil || *age != 1000 {
		t.Fatal("repeat hit did not refresh attacker")
	}
}
