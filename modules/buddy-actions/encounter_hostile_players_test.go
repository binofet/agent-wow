package buddyactions

import (
	"context"
	"testing"

	"google.golang.org/protobuf/types/known/emptypb"
)

func TestEncounterObservationListsOtherTeamPlayersApartFromPatients(t *testing.T) {
	s, f := outsidePartyOwnerFixture(t) // self and owner are human (Alliance)
	friend, enemy, unknown := f.world.NearbyPlayers[0], f.world.NearbyPlayers[1], triagePlayer(f, 6, 50)
	friend.RaceKnown, friend.RaceId = true, 3 // dwarf
	enemy.RaceKnown, enemy.RaceId = true, 2   // orc
	enemy.ClassKnown, enemy.ClassId = true, 1
	enemy.TargetKnown, enemy.TargetGuid = true, 87
	unknown.RaceKnown = false
	f.world.NearbyPlayers = append(f.world.NearbyPlayers, unknown)
	view, err := s.EncounterObservation(context.Background(), &emptypb.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	row := view.HostilePlayers["5"]
	if len(view.HostilePlayers) != 1 || row.GetGuid() != 5 || row.RaceId != 2 || row.ClassId != 1 ||
		!row.HealthKnown || row.Health != enemy.Health || !row.PositionKnown || row.X != enemy.X ||
		row.GetSelectedTargetGuid() != 87 || !row.GetAlive() {
		t.Fatalf("hostile players = %v", view.HostilePlayers)
	}
	// An enemy is never offered as a patient, and an unknown race is not called hostile.
	if view.Players["5"] != nil || view.Players["4"] == nil || view.HostilePlayers["6"] != nil {
		t.Fatalf("players = %v hostile = %v", view.Players, view.HostilePlayers)
	}
	for _, p := range view.GetHealing().GetPatients() {
		if p.Guid == 5 {
			t.Fatal("enemy offered as a healing patient")
		}
	}
	// Without an observed own race there is no team, so nobody is called hostile.
	f.world.Self.RaceKnown = false
	view, err = s.EncounterObservation(context.Background(), &emptypb.Empty{})
	if err != nil || len(view.HostilePlayers) != 0 {
		t.Fatalf("hostile without own team = %v, %v", view.GetHostilePlayers(), err)
	}
}
