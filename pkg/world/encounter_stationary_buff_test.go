package world

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"github.com/agent-wow/agent-wow/pkg/spellcatalog"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// Full canonical composition, with only the test clock supplied by the caller.
func formationPolicySource(t *testing.T) string {
	t.Helper()
	formation, err := os.ReadFile("../../behaviors/follow-formation.lua")
	if err != nil {
		t.Fatal(err)
	}
	source := "local encounter_formation=(function()\n" + string(formation) + "\nend)()\n" + readEncounterBundle(t)
	source = strings.Replace(source, "local function decide(frame)", "local function decide(frame)\n if frame.input.testInstantProof then return {eligible=stationary_instant_buff(frame.input.observation,frame.input.action)} end\n frame.clock.monotonicMs=frame.input.testMonotonicMs", 1)
	return withClassModules(source)
}

func stationaryBuffPolicy(t *testing.T) *fallbackPolicyTest {
	t.Helper()
	host, err := behavior.NewSession(context.Background(), fallbackSession, formationPolicySource(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	return &fallbackPolicyTest{t: t, host: host}
}

func stationaryBuffObservation(t *testing.T, party bool) *actionsv1.EncounterObservationResponse {
	t.Helper()
	obs := standingHealObservation()
	obs.Healing = nil
	obs.MeleeKnown = true
	obs.VisitId = 4
	obs.MapId = proto.Uint32(1)
	self, leader := obs.Players["4"], obs.Players["3"]
	for _, p := range obs.Players {
		p.MapId = proto.Uint32(1)
		p.PositionKnown = true
		p.MovementKnown = true
		p.CombatKnown = true
		p.HealthKnown = true
		p.Health = 2557
		p.MaxHealth = 2557
		p.PowerKnown = true
		p.Power = 4561
		p.MaxPower = 4561
		p.PositionRevision = 13
		p.X = 10
		p.Y = 10
		p.Z = 10
	}
	self.ClassKnown, self.ClassId = true, 5
	leader.ClassKnown, leader.ClassId = true, 1
	leader.X = 15
	// Actual retained post-recovery mechanics; GUIDs and coordinates are synthetic.
	id := uint32(10951)
	if party {
		id = 10937
	}
	row, ok := spellcatalog.Default().Lookup(id)
	if !ok || row.CastMs != 0 {
		t.Fatal("fixture must use known instant native buff", id, row.CastMs)
	}
	spell := &actionsv1.EncounterSpell{Known: true, Ready: true, Available: true, MetadataKnown: true, Capability: "buff", FamilyId: row.Family, Rank: row.Rank, Level: row.Level, CastTimeMs: row.CastMs, Cost: 10, PowerType: 0, TargetRule: row.Capability().Target, MaxRange: row.MaxFriendly, MinRange: row.MinFriendly, FamilySet: row.FamilySet, FamilyFlags: row.FamilyFlags[:]}
	obs.Spells = map[string]*actionsv1.EncounterSpell{fallbackGUID(uint64(id)): spell}
	obs.Support = &actionsv1.EncounterSupport{AuraSpells: map[uint32]*actionsv1.EncounterSpell{id: spell}, PlayerAuras: []*actionsv1.PlayerAuras{{TargetGuid: 4, Complete: true, Revision: 409}, {TargetGuid: 3, Complete: true, Revision: 409}}}
	if party {
		obs.Support.PlayerAuras[0].Auras = []*actionsv1.ObservedAura{{SpellId: id, Positive: true}}
	}
	obs.Navigation = &actionsv1.NavigationObservation{OwnerGuid: 3, FollowOwner: proto.Clone(leader).(*actionsv1.EncounterPlayer), FollowFormationSupported: true, GroundNavigationConfigured: true}
	return obs
}

func stationaryBuffDecision(t *testing.T, p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse, sparse bool, now int) behavior.Decision {
	t.Helper()
	raw, err := (protojson.MarshalOptions{EmitUnpopulated: !sparse}).Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err = json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	seq, err := p.host.Enqueue(behavior.Event{Kind: "encounter_observation", Value: v})
	if err != nil {
		t.Fatal(err)
	}
	d, err := p.host.Decide(context.Background(), map[string]any{"kind": "encounter", "observationSequence": fallbackGUID(seq), "testMonotonicMs": now})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestEncounterStationaryInstantBuffSurvivesFormationArbitration(t *testing.T) {
	for _, party := range []bool{false, true} {
		for _, sparse := range []bool{false, true} {
			name := "self_inner_fire"
			if party {
				name = "party_fortitude"
			}
			if sparse {
				name += "_native_sparse_zeroes"
			}
			t.Run(name, func(t *testing.T) {
				p, o := stationaryBuffPolicy(t), stationaryBuffObservation(t, party)
				for _, now := range []int{1000, 2000} {
					d := stationaryBuffDecision(t, p, o, sparse, now)
					a, _ := d.Output["action"].(map[string]any)
					goal, _ := d.Output["followFormation"].(map[string]any)
					target, spell := "4", float64(10951)
					if party {
						target, spell = "3", 10937
					}
					if a["capability"] != "buff" || a["targetGuid"] != target || a["spellId"] != spell || a["needsApproach"] != false {
						t.Fatal("stationary instant proposal lost in final arbitration", d.Output)
					}
					phase := "formation_reaction_delay"
					if now == 2000 {
						phase = "following_formation"
					}
					if goal["phase"] != phase {
						t.Fatal("fixture did not retain unsettled formation", goal)
					}
				}
			})
		}
	}
}

func TestEncounterStationaryInstantBuffKeepsTravelAndSafetyPriority(t *testing.T) {
	for _, mode := range []string{"moving_leader", "moving_caster", "unknown_leader_movement", "missing_leader", "cast_bar", "needs_approach", "portal", "combat", "pending"} {
		t.Run(mode, func(t *testing.T) {
			p, o := stationaryBuffPolicy(t), stationaryBuffObservation(t, mode == "needs_approach")
			self, leader := o.Players["4"], o.Players["3"]
			switch mode {
			case "moving_leader":
				leader.Moving = true
				o.Navigation.FollowOwner.Moving = true
			case "moving_caster":
				self.Moving = true
			case "unknown_leader_movement":
				leader.MovementKnown = false // The independently observed follow-owner projection remains known.
			case "missing_leader":
				delete(o.Players, "3")
			case "cast_bar":
				o.Spells["10951"].CastTimeMs = 1500
			case "needs_approach":
				o.Spells["10937"].MaxRange = 2
			case "portal":
				o.Navigation.Portal = &actionsv1.PortalFollowObservation{WitnessRevision: 9, SourceVisitId: 4, OwnerGuid: 3, SourceMapId: 1, DestinationMapId: 429, TriggerId: 3186, Ground: &actionsv1.PortalPoint{X: 15, Y: 10, Z: 10}, Start: &actionsv1.ClientPosition{Known: true, MapKnown: true, MapId: 1, Revision: 13, X: 10, Y: 10, Z: 10}, CatchingUp: true, OwnerAbsent: true, SightingAgeKnown: true, SightingAgeMs: 1000, DisappearanceAgeKnown: true, DisappearanceAgeMs: 3000}
			case "combat":
				self.InCombat = true
			case "pending":
				d := stationaryBuffDecision(t, p, o, false, 1000)
				if d.Output["action"] == nil {
					t.Fatal("fixture needs a reserved original action")
				}
				if _, err := p.host.ReserveAction(d); err != nil {
					t.Fatal(err)
				}
			}
			d := stationaryBuffDecision(t, p, o, false, 2000)
			a, _ := d.Output["action"].(map[string]any)
			if a["capability"] == "buff" {
				t.Fatal("instant exception bypassed travel/safety priority", mode, d.Output)
			}
			if mode == "portal" && d.Output["portalCatchup"] == nil {
				t.Fatal("fixture failed to propose real portal catchup", d.Output)
			}
		})
	}
}

// Unknown caster motion prevents the exception even though the ordinary
// formation producer itself cannot create a current goal for that caster.
func TestEncounterStationaryInstantBuffRequiresCasterMovementProof(t *testing.T) {
	p, o := stationaryBuffPolicy(t), stationaryBuffObservation(t, false)
	o.Players["4"].MovementKnown = false
	raw, err := protojson.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	var view map[string]any
	if err = json.Unmarshal(raw, &view); err != nil {
		t.Fatal(err)
	}
	d, err := p.host.Decide(context.Background(), map[string]any{"testInstantProof": true, "observation": view, "action": map[string]any{"capability": "buff", "needsApproach": false, "spellId": 10951}})
	if err != nil || d.Output["eligible"] != false {
		t.Fatal("missing movement proof authorized the exception", d.Output, err)
	}
}
