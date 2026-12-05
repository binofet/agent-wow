package buddyactions

import (
	"context"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/emptypb"
)

func outsidePartyOwnerFixture(t *testing.T) (*Service, *fakeSession) {
	t.Helper()
	_, f, _ := rig(t)
	f.world.Self.Guid = 87
	f.world.Self.RaceKnown, f.world.Self.RaceId = true, 1
	f.world.Owner.RaceKnown, f.world.Owner.RaceId = true, 1
	f.world.Owner.Health = 20
	f.world.ObservedPackets = 13
	f.world.NearbyPlayers = []*worldv1.PlayerState{triagePlayer(f, 4, 65), triagePlayer(f, 5, 75)}
	f.party = &partyv1.StateResponse{SessionId: "gm-outside-party", Group: &partyv1.Group{}}
	s := NewService(f, 87)
	s.sessionID = f.party.SessionId
	s.applySpellbookLocked(map[uint32]bool{2050: true})
	s.UseHostStandingHealing()
	activateEncounterWriter(t, s, f)
	return s, f
}

func TestOutsidePartyGMProjectsOwnerIntoActualLuaHealing(t *testing.T) {
	s, f := outsidePartyOwnerFixture(t)
	view, e := s.EncounterObservation(context.Background(), &emptypb.Empty{})
	if e != nil {
		t.Fatal(e)
	}
	if view.GetParty().GetGroup().GetKnown() || view.GetParty().GetGroup().GetInGroup() || len(view.GetParty().GetGroup().GetMembers()) != 0 {
		t.Fatal("invented group membership", view.Party)
	}
	if view.Players["3"].GetGuid() != 3 || view.Players["4"].GetGuid() != 4 || view.Players["5"].GetGuid() != 5 || view.Players["87"].GetGuid() != 87 {
		t.Fatal("observed owner missing while companions remain", view.Players)
	}
	found := false
	for _, p := range view.GetHealing().GetPatients() {
		if p.Guid == 3 {
			found = true
		}
	}
	if !found {
		t.Fatal("native healing options lost the known friendly owner", view.Healing)
	}
	var source strings.Builder
	for _, module := range []struct{ name, file string }{{"encounter_tactics", "encounter-tactics.lua"}, {"encounter_spells", "encounter-spells.lua"}, {"encounter_healing", "healing.lua"}} {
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
	vm, e := behavior.NewSession(context.Background(), s.sessionID, withClassModules(source.String()))
	if e != nil {
		t.Fatal(e)
	}
	defer vm.Close()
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
	action, _ := d.Output["action"].(map[string]any)
	if action["capability"] != "heal" || action["targetGuid"] != "3" || action["spellId"] != float64(2050) {
		t.Fatal("actual shared session did not choose injured owner", d.Output)
	}
	if _, e = s.CastHeal(encounterHostContext(testEncounterKey, 1), &actionsv1.CastHealRequest{SessionId: s.sessionID, SelfGuid: 87, TargetGuid: 3, SpellId: 2050}); e != nil || healingCastTarget(f) != 3 || countPackets(f, opcode.CMSGCastSpell) != 1 {
		t.Fatal("exact ordinary heal did not reach owner", e, f.packets)
	}
}

func TestOutsidePartyOwnerProjectionRetainsObservedEligibility(t *testing.T) {
	for _, mode := range []string{"absent", "unknown map", "different map", "foreign race", "unknown race", "offline member", "wrong owner identity", "unknown health", "unknown position", "old moving pose", "visit changed"} {
		t.Run(mode, func(t *testing.T) {
			s, f := outsidePartyOwnerFixture(t)
			want := false
			switch mode {
			case "absent":
				f.world.Owner.Present = false
			case "unknown map":
				f.world.Owner.MapKnown = false
			case "different map":
				f.world.Owner.MapId++
			case "foreign race":
				f.world.Owner.RaceId = 2
			case "unknown race":
				f.world.Owner.RaceKnown = false
			case "offline member":
				f.party.Group = &partyv1.Group{Known: true, InGroup: true, GroupGuid: 7, LeaderGuid: 87, Members: []*partyv1.Member{{Guid: 87, Self: true, Online: true}, {Guid: 3, Online: false}}}
			case "wrong owner identity":
				f.world.Owner.Guid = 9
			case "unknown health":
				f.world.Owner.HealthKnown = false
				want = true
			case "unknown position":
				f.world.Owner.PositionKnown = false
				want = true
			case "old moving pose":
				f.world.Owner.MovementFlags = 1
				f.world.Owner.PositionAgeMs = 3000
				want = true
			case "visit changed":
				f.world.VisitRevision++
			}
			view, e := s.EncounterObservation(context.Background(), &emptypb.Empty{})
			if e != nil {
				t.Fatal(e)
			}
			if (view.Players["3"] != nil) != want {
				t.Fatal("owner projection invented or hid current facts", view.Players)
			}
			if mode == "unknown health" && view.Players["3"].HealthKnown {
				t.Fatal("invented health")
			}
			if mode == "unknown position" && view.Players["3"].PositionKnown {
				t.Fatal("invented pose")
			}
			if mode == "old moving pose" && (view.Players["3"].PositionAgeMs != 3000 || len(view.Healing.Patients) == 0 || view.Healing.Patients[0].Distance != nil) {
				t.Fatal("invented fresh range", view.Healing)
			}
			if countPackets(f, opcode.CMSGCastSpell) != 0 {
				t.Fatal("observation cast a spell")
			}
		})
	}
}
