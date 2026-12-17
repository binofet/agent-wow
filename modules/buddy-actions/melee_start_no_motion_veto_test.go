package buddyactions

import (
	"encoding/binary"
	"testing"

	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// AGENTS.md (6 Dec): Go must not refuse a Lua press because of movement or an
// ongoing cast. CMSG_ATTACKSWING carries no movement, and AzerothCore admits
// it regardless of motion. Live DMW 17 Dec 02:03-02:08 (release 21): the
// tank's motion stayed unconfirmed and every melee_start was refused before the
// wire, so a frozen tank also stopped swinging at the pack.
func TestMeleeStartIsSentWhileMotionUnconfirmedOrCastPending(t *testing.T) {
	for name, set := range map[string]func(*Service){
		"motion_unconfirmed": func(s *Service) { s.state.MotionUnconfirmed, s.state.Moving = true, true },
		"cast_pending":       func(s *Service) { s.state.CastPending = true },
	} {
		t.Run(name, func(t *testing.T) {
			s, f, request, _ := exactMeleeFixture(t)
			f.world.RequestedCreature.DynamicFlagsKnown = true
			f.world.NearbyCreatures = []*worldv1.CreatureState{f.world.RequestedCreature}
			set(s)
			if view := encounterTestRead(t, s, f).Targets[encounterGUID(request.TargetGuid)]; view == nil || !view.MeleeReady {
				t.Fatal("readiness withheld for", name, view)
			}
			st, err := s.Melee(exactMeleeContext(), request)
			if err != nil || len(f.packets) != 1 || f.packets[0].Opcode != opcode.CMSGAttackswing ||
				binary.LittleEndian.Uint64(f.packets[0].Payload) != request.TargetGuid || !st.GetLastMeleeOperation().GetTransportWritten() {
				t.Fatalf("melee start refused for %s: %v, %v, packets %v", name, st, err, f.packets)
			}
		})
	}
}

// WSG 17 Dec 01:24-01:51: Go set meleeReady on creature rows only, so a
// warrior at 0 rage never started a swing on an enemy player.
func TestHostilePlayerRowCarriesMeleeReadiness(t *testing.T) {
	s, f, _, _ := exactMeleeFixture(t)
	const rival = uint64(4242)
	f.world.Self.RaceKnown, f.world.Self.RaceId = true, 1 // human: Alliance
	f.world.NearbyPlayers = append(f.world.NearbyPlayers, &worldv1.PlayerState{
		Guid: rival, Present: true, MapKnown: true, MapId: f.world.Self.MapId, PositionKnown: true, X: 3,
		AliveKnown: true, Alive: true, HealthKnown: true, Health: 700, MaxHealth: 900, RaceKnown: true, RaceId: 2, // orc
	})
	row := encounterTestRead(t, s, f).HostilePlayers[encounterGUID(rival)]
	if row == nil || !row.MeleeReady {
		t.Fatal("enemy player row lacks melee readiness", row)
	}
	// The same rule as creature rows: no new start while one is requested.
	s.state.AutoAttackRequested = true
	if row := encounterTestRead(t, s, f).HostilePlayers[encounterGUID(rival)]; row == nil || row.MeleeReady {
		t.Fatal("readiness offered while an attack start is already requested", row)
	}
	s.state.AutoAttackRequested = false
	// A dead enemy is not a melee target.
	f.world.NearbyPlayers[len(f.world.NearbyPlayers)-1].Alive = false
	if row := encounterTestRead(t, s, f).HostilePlayers[encounterGUID(rival)]; row != nil && row.MeleeReady {
		t.Fatal("dead enemy player offered for melee", row)
	}
}
