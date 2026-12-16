package buddyactions

import (
	"context"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/emptypb"
)

// The encounter session as the bundle composes it for combat, with or without
// behaviors/encounter-players.lua.
func encounterPlayersSession(t *testing.T, sessionID string, withPlayers bool, more ...struct{ name, file string }) *behavior.Session {
	t.Helper()
	modules := append([]struct{ name, file string }{{"encounter_tactics", "encounter-tactics.lua"},
		{"encounter_spells", "encounter-spells.lua"}, {"encounter_healing", "healing.lua"}}, more...)
	if withPlayers {
		modules = append([]struct{ name, file string }{{"encounter_players", "encounter-players.lua"}}, modules...)
	}
	var source strings.Builder
	for _, module := range modules {
		b, e := os.ReadFile("../../behaviors/" + module.file)
		if e != nil {
			t.Fatal(e)
		}
		source.WriteString("local " + module.name + "=(function()\n" + string(b) + "\nend)()\n")
	}
	b, e := os.ReadFile("../../behaviors/encounter-session.lua")
	if e != nil {
		t.Fatal(e)
	}
	source.Write(b)
	vm, e := behavior.NewSession(context.Background(), sessionID, withClassModules(source.String()))
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { vm.Close() })
	return vm
}

func encounterPlayersDecide(t *testing.T, vm *behavior.Session, s *Service) map[string]any {
	t.Helper()
	view, e := s.EncounterObservation(context.Background(), &emptypb.Empty{})
	if e != nil {
		t.Fatal(e)
	}
	wire, e := (protojson.MarshalOptions{EmitUnpopulated: true}).Marshal(view)
	if e != nil {
		t.Fatal(e)
	}
	var input map[string]any
	if e = json.Unmarshal(wire, &input); e != nil {
		t.Fatal(e)
	}
	seq, e := vm.Enqueue(behavior.Event{Kind: "encounter_observation", Value: input})
	if e != nil {
		t.Fatal(e)
	}
	d, e := vm.Decide(context.Background(), map[string]any{"kind": "encounter", "observationSequence": strconv.FormatUint(seq, 10)})
	if e != nil {
		t.Fatal(e)
	}
	return d.Output
}

// A battleground body fights with the dungeon party's own combat: an enemy
// player (an orc) attacking this human priest is admitted as an encounter
// target, and the shared session and spell scorer choose the press at it.
func TestEncounterSessionFightsAnEnemyPlayerThroughTheSharedClassLibrary(t *testing.T) {
	s, f := outsidePartyOwnerFixture(t)
	f.world.Owner.Health = f.world.Owner.MaxHealth // nobody needs a heal
	for _, p := range f.world.NearbyPlayers {
		p.Health = p.MaxHealth
	}
	f.world.Self.ClassKnown, f.world.Self.ClassId = true, 5
	f.world.Self.UnitFlagsKnown, f.world.Self.UnitFlags = true, f.world.Self.UnitFlags|0x80000
	enemy := f.world.NearbyPlayers[1]
	enemy.RaceKnown, enemy.RaceId = true, 2 // orc: the other team
	enemy.ClassKnown, enemy.ClassId = true, 1
	enemy.TargetKnown, enemy.TargetGuid = true, 87
	enemy.UnitFlagsKnown, enemy.UnitFlags = true, enemy.UnitFlags|0x80000
	s.applySpellbookLocked(map[uint32]bool{2050: true, 585: true}) // Lesser Heal, Smite
	out := encounterPlayersDecide(t, encounterPlayersSession(t, s.sessionID, true), s)
	action, _ := out["action"].(map[string]any)
	if action["capability"] != "offense" || action["targetGuid"] != "5" || action["spellId"] != float64(585) {
		t.Fatal("the shared session did not fight the enemy player", out)
	}
	// Without the module the same observation has no target to fight.
	out = encounterPlayersDecide(t, encounterPlayersSession(t, s.sessionID, false), s)
	if action, _ := out["action"].(map[string]any); action != nil && action["targetGuid"] == "5" {
		t.Fatal("an enemy player was a target without encounter-players", out)
	}
}

// A dungeon or questing observation has no hostile players: the session's
// decision with the module composed is exactly the decision without it.
func TestEncounterPlayersLeavesAnObservationWithoutEnemyPlayersUnchanged(t *testing.T) {
	s, _ := outsidePartyOwnerFixture(t)
	with := encounterPlayersDecide(t, encounterPlayersSession(t, s.sessionID, true), s)
	without := encounterPlayersDecide(t, encounterPlayersSession(t, s.sessionID, false), s)
	a, _ := json.Marshal(with)
	b, _ := json.Marshal(without)
	if string(a) != string(b) {
		t.Fatalf("decision changed without enemy players:\nwith    %s\nwithout %s", a, b)
	}
}

// The battleground's hand-off: an `engage` command names an enemy player that
// has not attacked anyone yet, and the shared session fights it.
func TestEngageCommandHandsAnEnemyPlayerToTheSharedSession(t *testing.T) {
	s, f := outsidePartyOwnerFixture(t)
	f.world.Owner.Health = f.world.Owner.MaxHealth
	for _, p := range f.world.NearbyPlayers {
		p.Health = p.MaxHealth
	}
	f.world.Self.ClassKnown, f.world.Self.ClassId = true, 5
	enemy := f.world.NearbyPlayers[1]
	enemy.RaceKnown, enemy.RaceId = true, 2
	enemy.ClassKnown, enemy.ClassId = true, 1
	s.applySpellbookLocked(map[uint32]bool{2050: true, 585: true})
	vm := encounterPlayersSession(t, s.sessionID, true, struct{ name, file string }{"encounter_commands", "encounter-commands.lua"})
	if out := encounterPlayersDecide(t, vm, s); out["action"] != nil {
		if a, _ := out["action"].(map[string]any); a["targetGuid"] == "5" {
			t.Fatal("an enemy nobody chose was attacked", out)
		}
	}
	if _, e := vm.Enqueue(behavior.Event{Kind: "command", Value: map[string]any{"task": "engage", "id": "bg:5:1", "targetGuid": "5", "force": true}}); e != nil {
		t.Fatal(e)
	}
	out := encounterPlayersDecide(t, vm, s)
	action, _ := out["action"].(map[string]any)
	if action["capability"] != "offense" || action["targetGuid"] != "5" || action["spellId"] != float64(585) {
		t.Fatal("the engaged enemy player was not fought by the shared session", out)
	}
}
