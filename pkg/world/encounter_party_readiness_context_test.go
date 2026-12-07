package world

import (
	"context"
	"os/exec"
	"reflect"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// Reduced public leader facts from the retained 2026-12-07 18:22 observation:
// member 92 is ONLINE in the roster but ABSENT from players. It does not say
// that member is dead, on another map, or on a replaced character session.
func partyContextFixture(t *testing.T) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse, string) {
	t.Helper()
	raw, err := exec.Command("python3", "-B", "../../dev/encounter-bundle").Output()
	if err != nil {
		t.Fatal(err)
	}
	source := string(raw)
	host, err := behavior.NewSessionWithOptions(context.Background(), fallbackSession, source, behavior.SessionOptions{ExecutionLimit: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, waitTaskObservation()
	o.SelfGuid, o.MapId = 91, proto.Uint32(429)
	o.Party = &actionsv1.EncounterParty{Group: &partyv1.Group{Known: true, InGroup: true, GroupGuid: 2256303413312618503, LeaderGuid: 91}}
	o.Players = map[string]*actionsv1.EncounterPlayer{}
	for _, row := range []struct {
		id        uint64
		hp, power uint32
		class     uint32
	}{{91, 5321, 1000, 1}, {93, 2750, 4848, 8}, {94, 3201, 100, 4}, {95, 2814, 4348, 9}} {
		o.Players[fallbackGUID(row.id)] = &actionsv1.EncounterPlayer{Guid: row.id, Present: true, MapKnown: true, MapId: proto.Uint32(429), AliveKnown: true, Alive: proto.Bool(true),
			HealthKnown: true, Health: row.hp, MaxHealth: row.hp, PowerKnown: true, Power: row.power, MaxPower: row.power, ClassKnown: true, ClassId: row.class,
			CombatKnown: true, MovementKnown: true, PositionKnown: true, PositionRevision: 2, X: 101.15791, Y: 444.50616, Z: -4.399332}
	}
	for _, id := range []uint64{91, 92, 93, 95, 94} {
		o.Party.Group.Members = append(o.Party.Group.Members, &partyv1.Member{Guid: id, Online: true, Self: id == 91})
	}
	o.Players["91"].PowerType = 1
	o.Players["94"].PowerType = 3
	o.Targets = map[string]*actionsv1.EncounterCreature{fallbackGUID(fallbackNPC): {Guid: fallbackNPC, Present: true, MapKnown: true, MapId: proto.Uint32(429), AliveKnown: true, Alive: proto.Bool(true), HealthKnown: true, Health: 1000, MaxHealth: 1000, Entry: 11458, PositionKnown: true, PositionRevision: 2, X: 80, Y: 400, Z: -4, Attackable: true, FactionTemplateHostileToSelf: proto.Bool(true)}}
	o.NearbyCreaturesComplete = true
	o.TargetMovement = &actionsv1.TargetMovementState{VisitId: 1, Phase: "stopped", Ready: true}
	p.decide(observeSparseEncounter(t, p, o))
	v := ownerGoalCommand("goal_intent")
	v["selfGuid"] = "91"
	v["purpose"] = "Continue the instance while maintaining the required party"
	waitTaskCommand(t, p, v)
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	request := out["goalIntent"].(map[string]any)["plannerRequest"].(map[string]any)["id"]
	v = ownerGoalCommand("goal_plan")
	v["selfGuid"] = "91"
	v["plannerRequestId"] = request
	v["command"] = map[string]any{"task": "lead_objective", "id": "party-child", "sessionId": fallbackSession, "selfGuid": "91", "groupGuid": "2256303413312618503", "visitId": "1", "mapId": 429,
		"anchor": map[string]any{"x": 44, "y": 390, "z": -4}, "radiusYards": 100, "entries": []any{11469, 11470, 11471, 11472, 11473, 11475, 11458}, "minHealthPercent": 60, "minManaPercent": 30}
	waitTaskCommand(t, p, v)
	return p, o, source
}
func partyContext(out map[string]any) map[string]any {
	return out["leadObjective"].(map[string]any)["partyReadiness"].(map[string]any)
}
func TestOwnerGoalMissingRequiredMemberRequestsPlanOnce(t *testing.T) {
	p, o, source := partyContextFixture(t)
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	objective := out["leadObjective"].(map[string]any)
	goal := out["goalIntent"].(map[string]any)
	readiness, _ := objective["partyReadiness"].(map[string]any)
	if objective["phase"] != "waiting_for_party_readiness" || readiness == nil || readiness["requiresPlanner"] != true || goal["phase"] != "planning" || goal["plannerRequest"] == nil {
		t.Fatal("required online member disappeared but purpose silently remained playing", objective, goal)
	}
	member := readiness["members"].(map[string]any)["92"].(map[string]any)
	if member["reason"] != "member_observation_missing" || member["online"] != true || member["alive"] != nil || member["mapId"] != nil || out["action"] != nil {
		t.Fatal("leader absence invented death/map facts or dispatched a pull", member, out["action"])
	}
	request := goal["plannerRequest"]
	child := goal["child"]
	if _, err := p.host.Reload(context.Background(), source+"\n-- preserve readiness notice", p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		next := p.decide(observeSparseEncounter(t, p, o)).Output
		g := next["goalIntent"].(map[string]any)
		if !reflect.DeepEqual(g["plannerRequest"], request) || !reflect.DeepEqual(g["child"], child) || g["missionCompletionVerified"] != false || next["action"] != nil {
			t.Fatal("repeated observation/reload replayed or replaced child/notice", next)
		}
	}
}

func restorePartyMember(o *actionsv1.EncounterObservationResponse) *actionsv1.EncounterPlayer {
	p := proto.Clone(o.Players["93"]).(*actionsv1.EncounterPlayer)
	p.Guid = 92
	p.ClassId = 5
	o.Players["92"] = p
	return p
}
func TestOwnerGoalPartyContextUsesOnlyObservedFacts(t *testing.T) {
	for _, mode := range []string{"dead", "other_map", "life_unknown", "map_unknown", "not_present", "offline"} {
		t.Run(mode, func(t *testing.T) {
			p, o, _ := partyContextFixture(t)
			member := restorePartyMember(o)
			want := ""
			switch mode {
			case "dead":
				member.Alive = proto.Bool(false)
				want = "member_dead"
			case "other_map":
				member.MapId = proto.Uint32(1)
				want = "member_on_different_map"
			case "life_unknown":
				member.AliveKnown = false
				member.Alive = nil
				want = "member_life_unknown"
			case "map_unknown":
				member.MapKnown = false
				member.MapId = nil
				want = "member_map_unknown"
			case "not_present":
				member.Present = false
				want = "member_observation_missing"
			case "offline":
				o.Party.Group.Members[1].Online = false
				want = "member_offline"
			}
			out := p.decide(observeSparseEncounter(t, p, o)).Output
			facts := partyContext(out)["members"].(map[string]any)["92"].(map[string]any)
			if facts["reason"] != want || out["goalIntent"].(map[string]any)["plannerRequest"] == nil || out["action"] != nil {
				t.Fatal("unresolved required context stayed silent or pulled", mode, facts, out)
			}
			if (mode == "life_unknown" || mode == "not_present") && facts["alive"] != nil || (mode == "map_unknown" || mode == "not_present") && facts["mapId"] != nil {
				t.Fatal("unknown context invented positive life/map facts", facts)
			}
		})
	}
}
func TestOwnerGoalOrdinaryPartyRestDoesNotRequestRecovery(t *testing.T) {
	for _, mode := range []string{"low_health", "low_mana", "combat"} {
		t.Run(mode, func(t *testing.T) {
			p, o, _ := partyContextFixture(t)
			member := restorePartyMember(o)
			want := ""
			switch mode {
			case "low_health":
				member.Health = 1
				want = "member_low_health"
			case "low_mana":
				member.Power = 0
				want = "member_low_mana"
			case "combat":
				member.InCombat = true
				want = "member_in_combat"
			}
			for i := 0; i < 3; i++ {
				out := p.decide(observeSparseEncounter(t, p, o)).Output
				facts := partyContext(out)
				g := out["goalIntent"].(map[string]any)
				if facts["requiresPlanner"] != false || facts["members"].(map[string]any)["92"].(map[string]any)["reason"] != want || g["phase"] != "playing" || g["plannerRequest"] != nil {
					t.Fatal("ordinary recovery/defense was turned into a missing-party replan", mode, out)
				}
			}
		})
	}
}
func TestOwnerGoalPartyNoticePreservesDefenseAndNewOwnerPlan(t *testing.T) {
	p, o, _ := partyContextFixture(t)
	enemy := fallbackNPC + 1
	o.Targets[fallbackGUID(enemy)] = &actionsv1.EncounterCreature{Guid: enemy, Present: true, MapKnown: true, MapId: proto.Uint32(429), AliveKnown: true, Alive: proto.Bool(true), Entry: 11476, HealthKnown: true, Health: 1000, MaxHealth: 1000, PositionKnown: true, PositionRevision: 2, X: 102, Y: 444, Z: -4, Attackable: true, Engaged: true, MeleeReady: true, FactionTemplateHostileToSelf: proto.Bool(true)}
	o.Engagement = map[string]*actionsv1.EncounterEngagement{fallbackGUID(enemy): {VictimGuid: 91}}
	o.MeleeKnown = true
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	a, _ := out["action"].(map[string]any)
	goal := out["goalIntent"].(map[string]any)
	if a == nil || a["targetGuid"] != fallbackGUID(enemy) || goal["plannerRequest"] == nil {
		t.Fatal("party-context notice suppressed actual ongoing defense", out)
	}
	oldRequest := goal["plannerRequest"].(map[string]any)["id"]
	feedback := ownerGoalCommand("goal_feedback")
	feedback["selfGuid"] = "91"
	feedback["feedbackId"] = "new-owner-plan"
	feedback["feedbackSequence"] = "1"
	waitTaskCommand(t, p, feedback)
	out = p.decide(observeSparseEncounter(t, p, o)).Output
	freshRequest := out["goalIntent"].(map[string]any)["plannerRequest"].(map[string]any)["id"]
	if oldRequest == freshRequest {
		t.Fatal("new owner feedback failed to supersede old recovery notice")
	}
	stale := ownerGoalCommand("goal_plan")
	stale["selfGuid"] = "91"
	stale["plannerRequestId"] = oldRequest
	stale["command"] = map[string]any{"task": "wait_here", "id": "stale-owner-task"}
	waitTaskCommand(t, p, stale)
	out = p.decide(observeSparseEncounter(t, p, o)).Output
	if out["goalIntent"].(map[string]any)["plannerRequest"].(map[string]any)["id"] != freshRequest || out["goalIntent"].(map[string]any)["child"].(map[string]any)["id"] != "party-child" {
		t.Fatal("stale readiness response overwrote newer owner intent", out)
	}
}
func TestOwnerGoalPartyNoticeKeepsOriginalUnknownPress(t *testing.T) {
	p, o, source := ownerGoalPolicy(t)
	o.Party.Group.LeaderGuid = fallbackSelf
	addFallbackTarget(o, fallbackNPC, 0, 1000)
	p.decide(observeSparseEncounter(t, p, o))
	g := registerOwnerGoal(t, p, o)
	plan := ownerGoalCommand("goal_plan")
	plan["plannerRequestId"] = g["plannerRequest"].(map[string]any)["id"]
	plan["command"] = map[string]any{"task": "cast_spell", "id": "original-unknown-button", "spellId": 585, "requirements": map[string]any{"stationary": false}, "targets": map[string]any{"mask": 2, "objectGuid": fallbackGUID(fallbackNPC)}}
	waitTaskCommand(t, p, plan)
	d := p.decide(observeSparseEncounter(t, p, o))
	a, _ := d.Output["action"].(map[string]any)
	if a["capability"] != "cast_spell" {
		t.Fatal("fixture did not select actual original press", d.Output)
	}
	id, err := p.host.ReserveButtonPress(d)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionUnknown, Payload: map[string]any{"capability": "cast_spell", "spell_id": float64(585), "policy_request_id": d.Output["actionRequestId"], "transport_written": true}}})
	if err != nil {
		t.Fatal(err)
	}
	if err = p.host.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	original := p.host.Outstanding()
	handoff := ownerGoalCommand("goal_handoff")
	handoff["reason"] = "recover-required-member"
	waitTaskCommand(t, p, handoff)
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	plan = ownerGoalCommand("goal_plan")
	plan["plannerRequestId"] = out["goalIntent"].(map[string]any)["plannerRequest"].(map[string]any)["id"]
	plan["command"] = map[string]any{"task": "lead_objective", "id": "new-party-child", "sessionId": fallbackSession, "selfGuid": "4", "groupGuid": "7", "visitId": "1", "mapId": 0, "anchor": map[string]any{"x": 10, "y": 10, "z": 10}, "radiusYards": 100, "entries": []any{11458}, "minHealthPercent": 60, "minManaPercent": 30}
	waitTaskCommand(t, p, plan)
	delete(o.Players, "3")
	out = p.decide(observeSparseEncounter(t, p, o)).Output
	if out["goalIntent"].(map[string]any)["plannerRequest"] == nil || partyContext(out)["requiresPlanner"] != true || out["action"] != nil {
		t.Fatal("old unknown blocked required-context notice or was replayed", out)
	}
	if _, err = p.host.Reload(context.Background(), source+"\n-- retain original unknown", p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	p.decide(observeSparseEncounter(t, p, o))
	if !reflect.DeepEqual(original, p.host.Outstanding()) {
		t.Fatal("notice/reload rewrote original press custody", original, p.host.Outstanding())
	}
}

func TestOwnerGoalPartyRecoveryContinuesSameChildAndNewLossNotifiesAgain(t *testing.T) {
	p, o, _ := partyContextFixture(t)
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	goal := out["goalIntent"].(map[string]any)
	old := goal["plannerRequest"].(map[string]any)["id"]
	child := goal["child"].(map[string]any)
	restorePartyMember(o)
	plan := ownerGoalCommand("goal_plan")
	plan["selfGuid"] = "91"
	plan["plannerRequestId"] = old
	plan["continueChild"] = true
	waitTaskCommand(t, p, plan)
	out = p.decide(observeSparseEncounter(t, p, o)).Output
	goal = out["goalIntent"].(map[string]any)
	if goal["phase"] != "playing" || goal["plannerRequest"] != nil || partyContext(out)["ready"] != true || goal["child"].(map[string]any)["commandSequence"] != child["commandSequence"] || goal["child"].(map[string]any)["id"] != child["id"] {
		t.Fatal("fresh positive party recovery lost or replaced the ongoing child", out)
	}
	delete(o.Players, "92")
	out = p.decide(observeSparseEncounter(t, p, o)).Output
	goal = out["goalIntent"].(map[string]any)
	if goal["plannerRequest"] == nil || goal["plannerRequest"].(map[string]any)["id"] == old || goal["child"].(map[string]any)["commandSequence"] != child["commandSequence"] || out["action"] != nil {
		t.Fatal("a new witnessed loss was silenced or replaced the old child", out)
	}
}

func TestOwnerGoalPartyContextContinuationDoesNotRepeatSameNotice(t *testing.T) {
	p, o, _ := partyContextFixture(t)
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	goal := out["goalIntent"].(map[string]any)
	request := goal["plannerRequest"].(map[string]any)["id"]
	child := goal["child"].(map[string]any)
	plan := ownerGoalCommand("goal_plan")
	plan["selfGuid"] = "91"
	plan["plannerRequestId"] = request
	plan["continueChild"] = true
	waitTaskCommand(t, p, plan)
	for i := 0; i < 3; i++ {
		out = p.decide(observeSparseEncounter(t, p, o)).Output
		goal = out["goalIntent"].(map[string]any)
		if goal["plannerRequest"] != nil || goal["phase"] != "playing" || goal["child"].(map[string]any)["id"] != child["id"] || out["action"] != nil {
			t.Fatal("unchanged missing context repeatedly woke captain after continuation", out)
		}
	}
	member := restorePartyMember(o)
	member.MapId = proto.Uint32(1)
	out = p.decide(observeSparseEncounter(t, p, o)).Output
	goal = out["goalIntent"].(map[string]any)
	if goal["plannerRequest"] == nil || goal["plannerRequest"].(map[string]any)["id"] == request || partyContext(out)["members"].(map[string]any)["92"].(map[string]any)["reason"] != "member_on_different_map" {
		t.Fatal("meaningfully changed party context was hidden", out)
	}
}
