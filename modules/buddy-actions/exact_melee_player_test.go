package buddyactions

import (
	"encoding/binary"
	"testing"

	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestExactMeleeStartsOnObservedLivingPlayer(t *testing.T) {
	s, f, request, _ := exactMeleeFixture(t)
	const rival = uint64(4242)
	f.world.RequestedCreature = nil
	f.world.NearbyPlayers = []*worldv1.PlayerState{{
		Guid: rival, Present: true, MapKnown: true, MapId: f.world.Self.MapId, PositionKnown: true, X: 3,
		AliveKnown: true, Alive: true, HealthKnown: true, Health: 700, MaxHealth: 900, RaceKnown: true, RaceId: 2,
	}}
	request.TargetGuid = rival
	st, err := s.Melee(exactMeleeContext(), request)
	op := st.GetLastMeleeOperation()
	if err != nil || len(f.packets) != 1 || f.packets[0].Opcode != opcode.CMSGAttackswing ||
		binary.LittleEndian.Uint64(f.packets[0].Payload) != rival || !st.GetAutoAttackRequested() ||
		op.GetTargetGuid() != rival || !op.GetTransportWritten() {
		t.Fatalf("player melee start = %v, %v, packets %v", st, err, f.packets)
	}
}

func TestExactMeleePlayerStartNeedsAnObservedLivingOtherBody(t *testing.T) {
	for name, change := range map[string]func(*worldv1.PlayerState, *uint64){
		"absent":   func(p *worldv1.PlayerState, _ *uint64) { p.Present = false },
		"dead":     func(p *worldv1.PlayerState, _ *uint64) { p.Alive, p.Health = false, 0 },
		"unlisted": func(_ *worldv1.PlayerState, target *uint64) { *target = 4243 },
	} {
		t.Run(name, func(t *testing.T) {
			s, f, request, _ := exactMeleeFixture(t)
			rival := &worldv1.PlayerState{Guid: 4242, Present: true, MapKnown: true, MapId: f.world.Self.MapId,
				AliveKnown: true, Alive: true, HealthKnown: true, Health: 700, MaxHealth: 900}
			f.world.RequestedCreature, f.world.NearbyPlayers = nil, []*worldv1.PlayerState{rival}
			request.TargetGuid = 4242
			change(rival, &request.TargetGuid)
			if _, err := s.Melee(exactMeleeContext(), request); status.Code(err) != codes.FailedPrecondition || len(f.packets) != 0 {
				t.Fatalf("start = %v, packets %v", err, f.packets)
			}
		})
	}
	s, f, request, _ := exactMeleeFixture(t)
	request.TargetGuid = s.selfGUID
	if _, err := s.Melee(exactMeleeContext(), request); status.Code(err) != codes.InvalidArgument || len(f.packets) != 0 {
		t.Fatalf("self target = %v, packets %v", err, f.packets)
	}
}
