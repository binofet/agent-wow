package world

import (
	"context"
	"math"
	"os"
	"strings"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// The tank (self, guid 4) leads; guid 3 is the rest of the party.
func leaderPlanObservation() *actionsv1.EncounterObservationResponse {
	o := pullBackObservation()
	o.Party.Group.LeaderGuid = fallbackSelf
	self := o.Players["4"]
	self.PositionRevision = 11
	self.LevelKnown, self.Level = true, 60
	o.Navigation.BodyMovementSupported, o.Navigation.CreatureClearancesSupported = true, true
	o.Navigation.Following = false
	o.Spells["3018"] = &actionsv1.EncounterSpell{Known: true, Ready: true, Available: true, MetadataKnown: true, MaxRange: 30}
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.FactionTemplateHostileToSelf = proto.Bool(true)
	npc.LevelKnown, npc.Level = true, proto.Uint32(60)
	return o
}

func startLeaderPlan(t *testing.T, value map[string]any) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	p, o := newFallbackPolicyTest(t, ""), leaderPlanObservation()
	p.decide(observeSparseEncounter(t, p, o)) // own stopped anchor witness
	value["spellId"], value["settleMs"] = 3018, 0
	waitTaskCommand(t, p, value)
	return p, o
}

func planOf(t *testing.T, out map[string]any) map[string]any {
	t.Helper()
	task, _ := out["task"].(map[string]any)
	plan, _ := task["plan"].(map[string]any)
	if plan == nil {
		t.Fatalf("no plan status: %+v", out)
	}
	return plan
}

func settleSignal(t *testing.T, p *fallbackPolicyTest, d behavior.Decision, outcome behavior.ActionOutcome) {
	t.Helper()
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	settleReservedSignal(t, p, d, id, outcome)
}

func settleReservedSignal(t *testing.T, p *fallbackPolicyTest, d behavior.Decision, id uint64, outcome behavior.ActionOutcome) {
	t.Helper()
	a := d.Output["action"].(map[string]any)
	if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: outcome,
		Payload: map[string]any{"capability": a["capability"], "policy_request_id": d.Output["actionRequestId"],
			"transport_written": outcome == behavior.ActionConfirmed || outcome == behavior.ActionSettledUnverified}}}); err != nil {
		t.Fatal(err)
	}
}

// settleSurvey answers the plan's ground_layers read with the floor heights
// floor returns for each requested column, as the module's typed reply does.
func settleSurvey(t *testing.T, p *fallbackPolicyTest, d behavior.Decision, floor func(x, y float64) []any) {
	t.Helper()
	a, _ := d.Output["action"].(map[string]any)
	if a == nil || a["capability"] != "ground_layers" {
		t.Fatalf("want a floor survey read: %+v", d.Output)
	}
	if a["expectedGroupGuid"] != nil {
		t.Fatalf("a read must not carry a group binding: %+v", a)
	}
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	var columns []any
	for _, raw := range a["points"].([]any) {
		q := raw.(map[string]any)
		// As the runtime's typed receipt: every field present, no error is "".
		columns = append(columns, map[string]any{"point": q, "heights": floor(q["x"].(float64), q["y"].(float64)), "error": ""})
	}
	if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id,
		Outcome: behavior.ActionConfirmed, Payload: map[string]any{"capability": "ground_layers", "policy_request_id": d.Output["actionRequestId"],
			"result": map[string]any{"columns": columns}}}}); err != nil {
		t.Fatal(err)
	}
}

func anchorFloor(float64, float64) []any { return []any{float64(10)} }

// settleSight answers the plan's line_of_sight read; blocked(i) marks pair i
// blocked. It returns the pairs that were asked.
func settleSight(t *testing.T, p *fallbackPolicyTest, d behavior.Decision, blocked func(int) bool) []any {
	t.Helper()
	a, _ := d.Output["action"].(map[string]any)
	if a == nil || a["capability"] != "line_of_sight" || a["expectedGroupGuid"] != nil {
		t.Fatalf("want an unbound line of sight read: %+v", d.Output)
	}
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	pairs := a["pairs"].([]any)
	var results []any
	for i, pair := range pairs {
		results = append(results, map[string]any{"pair": pair, "clear": !blocked(i), "error": ""})
	}
	if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id,
		Outcome: behavior.ActionConfirmed, Payload: map[string]any{"capability": "line_of_sight", "policy_request_id": d.Output["actionRequestId"],
			"result": map[string]any{"results": results}}}}); err != nil {
		t.Fatal(err)
	}
	return pairs
}

func allClear(int) bool { return false }

// clearSight decides once and answers its line of sight read as all clear.
func clearSight(t *testing.T, p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse) {
	t.Helper()
	settleSight(t, p, p.decide(observeSparseEncounter(t, p, o)), allClear)
}

// The leader marks and announces only once every member stands at the anchor;
// then it runs the ordinary ranged_pull child from that anchor.
func TestLeaderPlanSignalsOnlyWhenThePartyIsGatheredThenPulls(t *testing.T) {
	p, o := startLeaderPlan(t, map[string]any{"task": "clear_area", "id": "clear1"})
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if out["action"] != nil || planOf(t, out)["phase"] != "waiting_for_party_ready" {
		t.Fatalf("pulled while a member was away from the anchor: %+v", out)
	}
	o.Players["3"].X = 12
	d := p.decide(observeSparseEncounter(t, p, o))
	a, _ := d.Output["action"].(map[string]any)
	if a == nil || a["capability"] != "set_raid_mark" || a["icon"] != float64(8) || a["targetGuid"] != fallbackGUID(fallbackNPC) ||
		a["expectedGroupGuid"] != fallbackGUID(fallbackGroup) || a["visitId"] != "1" || d.Output["actionRequestId"] == nil {
		t.Fatalf("want the skull on the target: %+v", d.Output)
	}
	settleSignal(t, p, d, behavior.ActionSettledUnverified)
	d = p.decide(observeSparseEncounter(t, p, o))
	a, _ = d.Output["action"].(map[string]any)
	if a == nil || a["capability"] != "send_party_message" || a["body"] != "pull|clear1-1|"+fallbackGUID(fallbackNPC)+"|30" {
		t.Fatalf("want the pull announcement: %+v", d.Output)
	}
	// Until its receipt arrives nothing is pressed again.
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	if again := p.decide(observeSparseEncounter(t, p, o)).Output; again["action"] != nil {
		t.Fatalf("announcement replayed before its receipt: %+v", again)
	}
	// The runtime reports every written mutation as settled_unverified.
	settleReservedSignal(t, p, d, id, behavior.ActionSettledUnverified)
	p.decide(observeSparseEncounter(t, p, o)) // settle
	out = p.decide(observeSparseEncounter(t, p, o)).Output
	task, _ := out["task"].(map[string]any)
	if task == nil || task["kind"] != "ranged_pull" || task["id"] != "clear1-1-1" || task["firingPoint"] != nil {
		t.Fatalf("target in shot range should be pulled from the anchor itself: %+v", out)
	}
}

// Without a written hold message the party would follow the tank out: no pull,
// and an uncertain announcement gets its own distinct abort press.
func TestLeaderPlanNeverPullsWithoutAConfirmedAnnouncement(t *testing.T) {
	for _, outcome := range []behavior.ActionOutcome{behavior.ActionNotDispatched, behavior.ActionUnknown} {
		t.Run(string(outcome), func(t *testing.T) {
			p, o := startLeaderPlan(t, map[string]any{"task": "party_pull", "id": "one", "targetGuid": fallbackGUID(fallbackNPC), "markIcon": 0})
			o.Players["3"].X = 12
			d := p.decide(observeSparseEncounter(t, p, o))
			if a, _ := d.Output["action"].(map[string]any); a == nil || a["capability"] != "send_party_message" {
				t.Fatalf("want the announcement: %+v", d.Output)
			}
			settleSignal(t, p, d, outcome)
			d = p.decide(observeSparseEncounter(t, p, o))
			a, _ := d.Output["action"].(map[string]any)
			if outcome == behavior.ActionUnknown {
				if a == nil || a["body"] != "abort|one-1" {
					t.Fatalf("uncertain announcement was not followed by an abort: %+v", d.Output)
				}
				settleSignal(t, p, d, behavior.ActionConfirmed)
				d = p.decide(observeSparseEncounter(t, p, o))
			} else if a != nil {
				t.Fatalf("unexpected press after a refused announcement: %+v", d.Output)
			}
			out := d.Output
			task, _ := out["task"].(map[string]any)
			if task["kind"] == "ranged_pull" || planOf(t, out)["result"] != "pull_announcement_not_confirmed" {
				t.Fatalf("pulled without a confirmed announcement: %+v", out)
			}
		})
	}
}

// A target beyond shot range gets a firing point outside its own aggro range,
// and the walk there stays clear of another observed pack.
func TestLeaderPlanFiringPointAvoidsEveryObservedAggroRange(t *testing.T) {
	p, o := startLeaderPlan(t, map[string]any{"task": "party_pull", "id": "far", "targetGuid": fallbackGUID(fallbackNPC), "markIcon": 0})
	o.Players["3"].X = 12
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.X, npc.Y = 55, 10
	addFallbackTarget(o, fallbackNPC+1, 0, 1000)
	other := o.Targets[fallbackGUID(fallbackNPC+1)]
	other.X, other.Y, other.Z = 32, -2, 10 // 25 yd from the anchor, across the straight line
	other.FactionTemplateHostileToSelf = proto.Bool(true)
	other.LevelKnown, other.Level = true, proto.Uint32(60)
	d := p.decide(observeSparseEncounter(t, p, o))
	settleSurvey(t, p, d, anchorFloor)
	clearSight(t, p, o)
	d = p.decide(observeSparseEncounter(t, p, o))
	settleSignal(t, p, d, behavior.ActionSettledUnverified)
	p.decide(observeSparseEncounter(t, p, o))
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	task, _ := out["task"].(map[string]any)
	fp, _ := task["firingPoint"].(map[string]any)
	if task["kind"] != "ranged_pull" || fp == nil {
		t.Fatalf("want a ranged_pull from a firing point: %+v", out)
	}
	x, y := fp["x"].(float64), fp["y"].(float64)
	// Shoot's 30 yd plus both default 1.5 yd combat reaches, less a 0.5 yd margin.
	if d := math.Hypot(x-55, y-10); d < 23 || d > 32.5 {
		t.Fatalf("firing point %v,%v is %.1f yd from the target", x, y, d)
	}
	for i := 0; i <= 40; i++ {
		q := float64(i) / 40
		px, py := 10+(x-10)*q, 10+(y-10)*q
		if math.Hypot(px-32, py+2) < 22.5 || math.Hypot(px-55, py-10) < 22.5 {
			t.Fatalf("walk to %v,%v enters an aggro range at %v,%v", x, y, px, py)
		}
	}
}

// A refused pull from a firing point walks back before it ends.
func TestRangedPullWithoutGOFromAFiringPointReturnsToTheAnchorFirst(t *testing.T) {
	p, o := newRangedRoutePolicy(t, "local encounter_intent={role='tank'}\n"), pullBackObservation()
	o.Players["4"].ClassId = 1
	o.Players["4"].PositionRevision = 11
	o.Players["4"].GroundRunSpeed = proto.Float32(7)
	o.Navigation.BodyMovementSupported, o.Navigation.CreatureClearancesSupported = true, true
	o.Spells["3018"] = &actionsv1.EncounterSpell{Known: true, Ready: true, Available: true, MetadataKnown: true}
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "ranged_pull", "id": "bow", "spellId": 3018, "targetGuid": fallbackGUID(fallbackNPC),
		"anchor":      map[string]any{"sessionId": fallbackSession, "selfGuid": "4", "visitId": "1", "mapId": 0, "positionRevision": "11", "x": 10, "y": 10, "z": 10},
		"firingPoint": map[string]any{"x": 20, "y": 10, "z": 10}})
	d := pullAction(t, p, o, "movement_owner")
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "acquire", "task:bow", "outbound-token")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "task:bow", RemainingMs: 3000}
	prepareRangedRoute(t, p, o, straightRangedRoute(o, 20))
	d = pullAction(t, p, o, "move_body")
	settleRangedBody(t, p, d, behavior.ActionSettledUnverified)
	advanceRangedPose(t, o, d, false)
	d = driveRangedRoute(t, p, o, p.decide(observeSparseEncounter(t, p, o)), false, false)
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "release", "task:bow", "")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
	rangedShotReceipt(t, p, rangedPullCast(t, p, o), behavior.ActionNotDispatched, false)
	d = pullAction(t, p, o, "movement_owner")
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "release", "spell:ranged:bow", "")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
	p.decide(observeSparseEncounter(t, p, o))
	d = pullAction(t, p, o, "movement_owner")
	task := d.Output["task"].(map[string]any)
	if d.Output["action"].(map[string]any)["mode"] != "acquire" || task["reason"] != nil || task["shotRefused"] == nil {
		t.Fatalf("refused shot stranded the tank at the firing point: %+v", d.Output)
	}
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "acquire", "task:bow", "return-token")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "task:bow", RemainingMs: 3000}
	prepareRangedRoute(t, p, o, straightRangedRoute(o, 10))
	if a := pullAction(t, p, o, "move_body").Output["action"].(map[string]any); a["capability"] != "move_body" {
		t.Fatal(a)
	}
}

// The outbound route never enters a no-go circle; from the anchor that ends
// the pull there with the refusal as its reason.
func TestRangedPullRefusesAnOutboundRouteThroughAnAvoidZone(t *testing.T) {
	p, o := newRangedRoutePolicy(t, "local encounter_intent={role='tank'}\n"), pullBackObservation()
	o.Players["4"].ClassId = 1
	o.Players["4"].PositionRevision = 11
	o.Players["4"].GroundRunSpeed = proto.Float32(7)
	o.Navigation.BodyMovementSupported, o.Navigation.CreatureClearancesSupported = true, true
	o.Spells["3018"] = &actionsv1.EncounterSpell{Known: true, Ready: true, Available: true, MetadataKnown: true}
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "ranged_pull", "id": "bow", "spellId": 3018, "targetGuid": fallbackGUID(fallbackNPC),
		"anchor":      map[string]any{"sessionId": fallbackSession, "selfGuid": "4", "visitId": "1", "mapId": 0, "positionRevision": "11", "x": 10, "y": 10, "z": 10},
		"firingPoint": map[string]any{"x": 20, "y": 10, "z": 10},
		"avoid":       []any{map[string]any{"x": 15, "y": 11, "r": 2}}})
	d := pullAction(t, p, o, "movement_owner")
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "acquire", "task:bow", "outbound-token")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "task:bow", RemainingMs: 3000}
	prepareRangedRoute(t, p, o, straightRangedRoute(o, 20))
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	a, _ := out["action"].(map[string]any)
	task := out["task"].(map[string]any)
	if a != nil && a["capability"] == "move_body" || task["reason"] != "route_enters_avoid_zone" {
		t.Fatalf("walked into the avoid zone: %+v", out)
	}
	if !strings.Contains(task["phase"].(string), "releasing") {
		t.Fatalf("want the pull to release its lease at the anchor: %+v", out)
	}
}

func announcedLeaderPlan(t *testing.T, value map[string]any) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	value["markIcon"] = 0
	p, o := startLeaderPlan(t, value)
	o.Players["3"].X = 12
	d := p.decide(observeSparseEncounter(t, p, o))
	if a, _ := d.Output["action"].(map[string]any); a == nil || a["capability"] != "send_party_message" {
		t.Fatalf("want the announcement: %+v", d.Output)
	}
	settleSignal(t, p, d, behavior.ActionConfirmed)
	return p, o
}

// Combat at the anchor is fought there; when it is over the leader releases
// the party with done|id, and an area with nothing left ends the plan.
func TestLeaderPlanSendsDoneAfterTheFightAndEndsWhenTheAreaIsClear(t *testing.T) {
	p, o := announcedLeaderPlan(t, map[string]any{"task": "clear_area", "id": "area"})
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.Engaged = true
	o.Players["4"].InCombat = true
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if plan := planOf(t, out); plan["stage"] != "fight" {
		t.Fatalf("want the fight at the anchor: %+v", out)
	}
	npc.Engaged, npc.Alive = false, proto.Bool(false)
	o.Players["4"].InCombat = false
	d := p.decide(observeSparseEncounter(t, p, o))
	if a, _ := d.Output["action"].(map[string]any); a == nil || a["body"] != "done|area-1" {
		t.Fatalf("want done after the fight: %+v", d.Output)
	}
	settleSignal(t, p, d, behavior.ActionConfirmed)
	out = p.decide(observeSparseEncounter(t, p, o)).Output
	if plan := planOf(t, out); plan["result"] != "no_observed_target_in_area" || plan["pulls"] != float64(1) {
		t.Fatalf("want the plan to end with the area clear: %+v", out)
	}
}

// Cancelling an announced pull tells the party with its own abort press.
func TestLeaderPlanCancelSendsAbort(t *testing.T) {
	p, o := announcedLeaderPlan(t, map[string]any{"task": "party_pull", "id": "stop", "targetGuid": fallbackGUID(fallbackNPC), "settleMs": 10000})
	waitTaskCommand(t, p, map[string]any{"task": "cancel_plan", "id": "stop"})
	d := p.decide(observeSparseEncounter(t, p, o))
	if a, _ := d.Output["action"].(map[string]any); a == nil || a["body"] != "abort|stop-1" {
		t.Fatalf("want abort after cancel: %+v", d.Output)
	}
	settleSignal(t, p, d, behavior.ActionConfirmed)
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if plan := planOf(t, out); plan["result"] != "canceled" {
		t.Fatalf("want the plan cancelled: %+v", out)
	}
}

// A target on a ledge 25 yd above is out of aggro range of the floor below but
// in shot range of it; a dry run reports the floor firing point and stops.
func TestLeaderPlanDryRunFindsAFloorFiringPointForALedgeTarget(t *testing.T) {
	p, o := startLeaderPlan(t, map[string]any{"task": "party_pull", "id": "ledge", "targetGuid": fallbackGUID(fallbackNPC), "dryRun": true})
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.X, npc.Y, npc.Z = 45, 10, 35
	// A dry run reads the floor (a read changes nothing) but presses no signal.
	settleSurvey(t, p, p.decide(observeSparseEncounter(t, p, o)), anchorFloor)
	clearSight(t, p, o)
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if out["action"] != nil {
		t.Fatalf("a dry run pressed something: %+v", out)
	}
	plan := planOf(t, out)
	history, _ := plan["history"].([]any)
	if plan["result"] != "dry_run" || len(history) == 0 {
		t.Fatalf("want a finished dry run: %+v", out)
	}
	report := history[len(history)-1].(map[string]any)
	points, _ := report["firingPoints"].([]any)
	if len(points) == 0 {
		t.Fatalf("no firing point for a ledge target in range of the floor: %+v", report)
	}
	fp := points[0].(map[string]any)
	x, y, z := fp["x"].(float64), fp["y"].(float64), fp["z"].(float64)
	if z != 10 || math.Sqrt((x-45)*(x-45)+(y-10)*(y-10)+25*25) > 32.5 || math.Hypot(x-10, y-10) > 29 {
		t.Fatalf("firing point %v,%v,%v is out of shot range or off the anchor's floor", x, y, z)
	}
}

// A dungeon observation holds well over a hundred creatures; choosing firing
// points among them must fit the 50 ms decision budget by itself. Exercise the
// task module alone so the measurement is the plan's own search.
func TestLeaderPlanFiringPointSearchFitsTheDecisionBudget(t *testing.T) {
	module, err := os.ReadFile("../../behaviors/encounter-tasks.lua")
	if err != nil {
		t.Fatal(err)
	}
	source := `local encounter_spell_invocation={pending=function()return true end}
local tasks=(function()
` + string(module) + `
end)()
tasks.tuning.ranged_pull_lane_yards=90 -- the live tank's wide lane under a ledge
local current
return {on_event=function(e)if e.kind=='encounter_observation' then current=e.value end;return tasks.on_event(e)end,
decide=function(f)local v=tasks.step(current,f,'99',{},false,true);return {task=v.status}end,
export_state=tasks.export_state,import_state=tasks.import_state}`
	// The limit is named so a CI-widened default cannot loosen this test: its subject is the 50 ms budget.
	// Under -race only, it scales with the detector's slowdown (race_on_test.go): 50 ms of wall clock
	// under the detector on a shared runner failed at random on 16 Dec, with or without the change under test.
	h, err := behavior.NewSessionWithOptions(context.Background(), fallbackSession, source, behavior.SessionOptions{ExecutionLimit: raceBudgetFactor * behavior.DefaultSessionExecutionLimit})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	p := &fallbackPolicyTest{t: t, host: h}
	o := leaderPlanObservation()
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "party_pull", "id": "busy", "spellId": 3018, "targetGuid": fallbackGUID(fallbackNPC), "dryRun": true})
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.X, npc.Y = 55, 10
	for i := 1; i <= 160; i++ {
		g := fallbackNPC + uint64(i)
		addFallbackTarget(o, g, 0, 1000)
		c := o.Targets[fallbackGUID(g)]
		// A grid on the anchor's floor beyond aggro of the anchor: every one is
		// a circle the walks must be checked against.
		c.X, c.Y, c.Z = float32(40+(i%16)*7), float32(-60+(i/16)*14), 10
		c.FactionTemplateHostileToSelf = proto.Bool(true)
		c.LevelKnown, c.Level = true, proto.Uint32(60)
	}
	// The session's ordinary 50 ms budget applies: an overrun fails decide.
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if plan := planOf(t, out); plan["result"] != "dry_run" && plan["result"] != "no_safe_firing_point" && plan["phase"] != "surveying_floor" {
		t.Fatalf("want the firing point search to finish inside one decision: %+v", plan)
	}
}

// Under a raised floor the anchor's plane is rock: a column with no walkable
// floor near the anchor's height is never a firing point, and a target with
// none is skipped before anything is marked, announced or walked.
func TestLeaderPlanSkipsATargetWithNoRealFloorInRange(t *testing.T) {
	p, o := startLeaderPlan(t, map[string]any{"task": "party_pull", "id": "rock", "targetGuid": fallbackGUID(fallbackNPC)})
	o.Players["3"].X = 12
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.X, npc.Y, npc.Z = 45, 10, 35
	d := p.decide(observeSparseEncounter(t, p, o))
	settleSurvey(t, p, d, func(float64, float64) []any { return []any{float64(-20), float64(33.5)} })
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if out["action"] != nil {
		t.Fatalf("signalled for a target with no floor firing point: %+v", out)
	}
	plan := planOf(t, out)
	if plan["result"] != "no_floor_firing_point" {
		t.Fatalf("want the target skipped for want of floor: %+v", plan)
	}
}

// The survey's real floor height is the firing point's height.
func TestLeaderPlanFiresFromTheSurveyedFloorHeight(t *testing.T) {
	p, o := startLeaderPlan(t, map[string]any{"task": "party_pull", "id": "slope", "targetGuid": fallbackGUID(fallbackNPC), "markIcon": 0})
	o.Players["3"].X = 12
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.X, npc.Y = 55, 10
	d := p.decide(observeSparseEncounter(t, p, o))
	settleSurvey(t, p, d, func(float64, float64) []any { return []any{float64(-5), float64(10.6)} })
	clearSight(t, p, o)
	d = p.decide(observeSparseEncounter(t, p, o))
	settleSignal(t, p, d, behavior.ActionSettledUnverified)
	p.decide(observeSparseEncounter(t, p, o))
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	task, _ := out["task"].(map[string]any)
	fp, _ := task["firingPoint"].(map[string]any)
	if task["kind"] != "ranged_pull" || fp == nil || fp["z"] != 10.6 {
		t.Fatalf("want a pull from the surveyed floor at z 10.6: %+v", out)
	}
}

// A survey that cannot be read is an explicit skip, never a guessed floor.
func TestLeaderPlanSkipsWhenTheFloorSurveyFails(t *testing.T) {
	p, o := startLeaderPlan(t, map[string]any{"task": "party_pull", "id": "blind", "targetGuid": fallbackGUID(fallbackNPC)})
	o.Players["3"].X = 12
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.X, npc.Y = 55, 10
	d := p.decide(observeSparseEncounter(t, p, o))
	if a, _ := d.Output["action"].(map[string]any); a == nil || a["capability"] != "ground_layers" {
		t.Fatalf("want a survey first: %+v", d.Output)
	}
	settleSignal(t, p, d, behavior.ActionNotDispatched)
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if out["action"] != nil || planOf(t, out)["result"] != "floor_survey_failed" {
		t.Fatalf("want an explicit skip without signals: %+v", out)
	}
}

// Skipping a target ends that decision: a clear with many targets that have no
// firing point searches one per decision, never the whole list at once.
func TestLeaderPlanClearSkipsOneTargetPerDecision(t *testing.T) {
	p, o := startLeaderPlan(t, map[string]any{"task": "clear_area", "id": "many", "areaYards": 150})
	o.Players["3"].X = 12
	for i := 0; i < 4; i++ {
		g := fallbackNPC + uint64(i)
		if i > 0 {
			addFallbackTarget(o, g, 0, 1000)
		}
		c := o.Targets[fallbackGUID(g)]
		// Far beyond any lane: no firing point exists.
		c.X, c.Y, c.Z = float32(120+i*5), 10, 10
		c.FactionTemplateHostileToSelf = proto.Bool(true)
		c.Attackable = true
	}
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	plan := planOf(t, out)
	history, _ := plan["history"].([]any)
	if len(history) != 1 || plan["result"] != nil {
		t.Fatalf("want exactly one target skipped in the first decision: %+v", plan)
	}
}

// Under an overhang the floor the target stands on is between the shooter and
// the target: such a column is never a firing point.
func TestLeaderPlanNeverShootsUpThroughTheTargetsFloor(t *testing.T) {
	p, o := startLeaderPlan(t, map[string]any{"task": "party_pull", "id": "slab", "targetGuid": fallbackGUID(fallbackNPC)})
	o.Players["3"].X = 12
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.X, npc.Y, npc.Z = 45, 10, 35
	d := p.decide(observeSparseEncounter(t, p, o))
	settleSurvey(t, p, d, func(float64, float64) []any { return []any{float64(10), float64(34.8)} })
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if out["action"] != nil || planOf(t, out)["result"] != "no_floor_firing_point" {
		t.Fatalf("want no firing point under the target's own floor: %+v", out)
	}
}

// Live in Dire Maul West a cancelled clear plan walked the tank back to its
// old anchor through its own go_to child. An owner cancel ends the plan where
// the body stands.
func TestLeaderPlanCancelAwayFromTheAnchorEndsInPlace(t *testing.T) {
	p, o := startLeaderPlan(t, map[string]any{"task": "clear_area", "id": "stay", "markIcon": 0})
	o.Players["4"].X += 40
	o.Players["4"].PositionRevision++
	waitTaskCommand(t, p, map[string]any{"task": "cancel_plan", "id": "stay"})
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if a, _ := out["action"].(map[string]any); a != nil && (a["capability"] == "travel_to" || a["capability"] == "instance_entry_status") {
		t.Fatalf("cancelled plan walked home: %+v", out)
	}
	task, _ := out["task"].(map[string]any)
	if plan := planOf(t, out); plan["result"] != "canceled" || task["kind"] == "go_to" {
		t.Fatalf("want the plan cancelled in place: %+v", out)
	}
}

// The owner's own go_to replaces an active plan: the plan ends as superseded
// and does not return to its anchor afterwards.
func TestLeaderPlanEndsWhenTheOwnerSendsTheBodyElsewhere(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "moved", "spellId": 3018, "settleMs": 0, "markIcon": 0})
	waitTaskCommand(t, p, map[string]any{"task": "go_to", "id": "owner-walk", "mapId": float64(o.GetMapId()), "x": 60, "y": 10, "z": 10})
	var plan map[string]any
	for i := 0; i < 4; i++ {
		out := p.decide(observeSparseEncounter(t, p, o)).Output
		if plan = planOf(t, out); plan["result"] != nil {
			break
		}
	}
	if plan["result"] != "superseded_by_owner_task" {
		t.Fatalf("want the plan superseded by the owner's travel: %+v", plan)
	}
}

// DMW 15 Dec 12:17: at high load the encounter observation alternated with
// world_observation_unavailable, the group was unknown for a tick, and two
// plans ended not_party_leader while the tank led an intact party. An unknown
// group waits; the next known observation carries on.
func TestLeaderPlanWaitsWhileThePartyIsUnknown(t *testing.T) {
	p, o := startLeaderPlan(t, map[string]any{"task": "clear_area", "id": "clear1"})
	o.Players["3"].X = 12
	o.Party.Group.Known = false
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if out["action"] != nil || planOf(t, out)["phase"] != "party_unknown" {
		t.Fatalf("an unknown group should wait, not end or pull: %+v", out)
	}
	o.Party.Group.Known = true
	d := p.decide(observeSparseEncounter(t, p, o))
	if a, _ := d.Output["action"].(map[string]any); a == nil || a["capability"] != "set_raid_mark" {
		t.Fatalf("want the plan to carry on once the group is known again: %+v", d.Output)
	}
}
