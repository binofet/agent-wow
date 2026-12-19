package world

import (
	"context"
	"fmt"
	"math"
	"os"
	"strings"
	"time"

	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
)

func advancePlan(t *testing.T, npcX float32, extra map[string]any) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse, behavior.Decision) {
	t.Helper()
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)].X = npcX
	o.Players["3"].X = 12
	p.decide(observeSparseEncounter(t, p, o))
	v := map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 1}
	for k, x := range extra {
		v[k] = x
	}
	waitTaskCommand(t, p, v)
	return p, o, p.decide(observeSparseEncounter(t, p, o))
}

// routePoints densifies a polyline into navmesh-style points at most 2 yd apart.
func routePoints(corners ...[3]float64) ([]any, float64) {
	pts := []any{map[string]any{"x": corners[0][0], "y": corners[0][1], "z": corners[0][2]}}
	length := 0.0
	for i := 1; i < len(corners); i++ {
		a, b := corners[i-1], corners[i]
		d := math.Sqrt((b[0]-a[0])*(b[0]-a[0]) + (b[1]-a[1])*(b[1]-a[1]))
		n := int(math.Ceil(d / 1.5))
		for k := 1; k <= n; k++ {
			f := float64(k) / float64(n)
			q := [3]float64{a[0] + (b[0]-a[0])*f, a[1] + (b[1]-a[1])*f, a[2] + (b[2]-a[2])*f}
			prev := pts[len(pts)-1].(map[string]any)
			length += math.Sqrt((q[0]-prev["x"].(float64))*(q[0]-prev["x"].(float64)) + (q[1]-prev["y"].(float64))*(q[1]-prev["y"].(float64)) + (q[2]-prev["z"].(float64))*(q[2]-prev["z"].(float64)))
			pts = append(pts, map[string]any{"x": q[0], "y": q[1], "z": q[2]})
		}
	}
	return pts, length
}

// settleAdvanceRoute answers the plan's two advance reads: the body's current
// position, then the navmesh route leg along corners, as the runtime does.
func settleAdvanceRoute(t *testing.T, p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse, d behavior.Decision, corners ...[3]float64) map[string]any {
	t.Helper()
	return settleAdvanceRouteLeg(t, p, o, d, true, corners...)
}

// settleAdvanceRouteLeg is settleAdvanceRoute with the leg's goalReached:
// false is a partial corridor, cut short of the goal by the leg length.
func settleAdvanceRouteLeg(t *testing.T, p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse, d behavior.Decision, goalReached bool, corners ...[3]float64) map[string]any {
	return planOf(t, readAdvanceRoute(t, p, o, d, goalReached, corners...).Output)
}

func readAdvanceRoute(t *testing.T, p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse, d behavior.Decision, goalReached bool, corners ...[3]float64) behavior.Decision {
	t.Helper()
	a, _ := d.Output["action"].(map[string]any)
	if a == nil || a["capability"] != "instance_entry_status" || a["expectedGroupGuid"] != nil {
		t.Fatalf("want a position read without a group binding: %+v", d.Output)
	}
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	start := map[string]any{"known": true, "mapKnown": true, "mapId": a["mapId"], "revision": "77", "x": corners[0][0], "y": corners[0][1], "z": corners[0][2]}
	if start["mapId"] == nil {
		start["mapId"] = float64(0)
	}
	if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id,
		Outcome: behavior.ActionConfirmed, Payload: map[string]any{"capability": "instance_entry_status", "policy_request_id": d.Output["actionRequestId"],
			"result": map[string]any{"sessionId": a["sessionId"], "selfGuid": a["selfGuid"], "position": start}}}}); err != nil {
		t.Fatal(err)
	}
	d = p.decide(observeSparseEncounter(t, p, o))
	a, _ = d.Output["action"].(map[string]any)
	if a == nil || a["capability"] != "plan_route_leg" || a["expectedPositionRevision"] != "77" || a["expectedGroupGuid"] != nil {
		t.Fatalf("want a route read bound to the position revision: %+v", d.Output)
	}
	id, err = p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	pts, length := routePoints(corners...)
	guidance := "complete_corridor"
	if !goalReached {
		guidance = "partial_corridor"
	}
	last := pts[len(pts)-1].(map[string]any)
	end := map[string]any{"known": true, "mapKnown": true, "mapId": start["mapId"], "x": last["x"], "y": last["y"], "z": last["z"]}
	if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id,
		Outcome: behavior.ActionConfirmed, Payload: map[string]any{"capability": "plan_route_leg", "policy_request_id": d.Output["actionRequestId"],
			"result": map[string]any{"sessionId": a["sessionId"], "selfGuid": a["selfGuid"], "mapId": start["mapId"], "visitId": a["visitId"],
				"start": start, "endpoint": end, "pathLength": length, "pointCount": float64(len(pts)), "goalReached": goalReached,
				"serverPositionRevision": "12", "plannedPoints": pts, "guidanceStatus": guidance}}}}); err != nil {
		t.Fatal(err)
	}
	return p.decide(observeSparseEncounter(t, p, o))
}

// Nothing in the area: walk the actual route toward the nearest hostile, as far
// as advance_yards of path while staying outside its aggro plus clearance.
func TestLeaderPlanAdvancesTheAnchorAlongTheWalkedRoute(t *testing.T) {
	p, o, d := advancePlan(t, 110, nil)
	plan := settleAdvanceRoute(t, p, o, d, [3]float64{10, 10, 10}, [3]float64{110, 10, 10})
	to, _ := plan["advanceTo"].(map[string]any)
	// DMW 15 Dec 21:38: 40 yd hops, each with a regroup, kept the party 2 min
	// from one pull to the next through cleared ground. The walk now goes up
	// to advance_yards (100) of route and stops only outside the nearest
	// hostile's aggro plus clearance (x 110 - ~31.3).
	if plan["phase"] != "advancing_anchor" || to == nil || to["x"].(float64) < 77 || to["x"].(float64) > 80 || to["z"].(float64) != 10 {
		t.Fatalf("want a walk to just outside the target's aggro range: %+v", plan)
	}
}

// The route detours (a wall between the anchor and the target): the advance
// follows the walk and stops before the route enters another pack's range,
// even though the straight lane to the target stays clear of it.
func TestLeaderPlanAdvanceStopsBeforeAPackOnTheRoute(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)].X = 75 // 65 yd east of the anchor at (10,10)
	o.Players["3"].X = 12
	other := uint64(0xf130002c37000002)
	addFallbackTarget(o, other, 0, 1000)
	pack := o.Targets[fallbackGUID(other)]
	// 68 yd north: farther than the target, so the target stays the frontier,
	// and nowhere near the straight lane east.
	pack.X, pack.Y, pack.Z = 10, 78, 10
	pack.FactionTemplateHostileToSelf = proto.Bool(true)
	pack.LevelKnown, pack.Level = true, proto.Uint32(60)
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 1})
	d := p.decide(observeSparseEncounter(t, p, o))
	// A wall east: the walk goes north toward the pack, then east, then south.
	plan := settleAdvanceRoute(t, p, o, d, [3]float64{10, 10, 10}, [3]float64{10, 60, 10}, [3]float64{75, 60, 10}, [3]float64{75, 40, 10})
	to, _ := plan["advanceTo"].(map[string]any)
	if to == nil || plan["phase"] != "advancing_anchor" {
		t.Fatalf("want an advance along the route: %+v", plan)
	}
	// Pack aggro 20+3 plus the 8 yd clearance: the walk stops by y 47.
	if to["x"].(float64) != 10 || to["y"].(float64) > 47 || to["y"].(float64) < 44 {
		t.Fatalf("want the advance to stop on the route before the pack: %+v", to)
	}
}

// No route point clears the target's own aggro range: it is already within
// pull reach of the anchor, so it is pulled from here instead of ending.
func TestLeaderPlanPullsTheFrontierWhoseRangeBlocksTheRoute(t *testing.T) {
	p, o, d := advancePlan(t, 45, nil)
	plan := settleAdvanceRoute(t, p, o, d, [3]float64{10, 10, 10}, [3]float64{45, 10, 10})
	if plan["advanceTo"] != nil {
		t.Fatalf("want no advance without a clear route: %+v", plan)
	}
	npc := fallbackGUID(fallbackNPC)
	if plan["frontierPull"] != npc || plan["phase"] != "pulling_frontier_blocker" {
		t.Fatalf("want the blocking frontier chosen for a pull: %+v", plan)
	}
	plan = planOf(t, p.decide(observeSparseEncounter(t, p, o)).Output)
	if plan["targetGuid"] != npc || plan["pullId"] == nil || plan["result"] != nil {
		t.Fatalf("want the blocking frontier pulled from the anchor: %+v", plan)
	}
}

// No route point clears an observed creature that cannot be pulled: skip the
// frontier, and end when nothing is left.
func TestLeaderPlanEndsWhenNoRouteIsClear(t *testing.T) {
	p, o := noExplorePolicy(t), leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)].X = 110
	o.Players["3"].X = 12
	wall := uint64(0xf130002c37000002)
	addFallbackTarget(o, wall, 0, 1000)
	w := o.Targets[fallbackGUID(wall)]
	w.X, w.Y, w.Z, w.Attackable = 30, 10, 10, false
	w.FactionTemplateHostileToSelf = proto.Bool(true)
	w.LevelKnown, w.Level = true, proto.Uint32(60)
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 15, "maxAdvances": 1})
	plan := settleAdvanceRoute(t, p, o, p.decide(observeSparseEncounter(t, p, o)), [3]float64{10, 10, 10}, [3]float64{110, 10, 10})
	if plan["advanceTo"] != nil || plan["frontierPull"] != nil {
		t.Fatalf("want no advance and no pull past an unpullable creature: %+v", plan)
	}
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if plan := planOf(t, out); plan["result"] != "nothing_left_to_advance_toward" {
		t.Fatalf("want nothing_left_to_advance_toward: %+v", plan)
	}
}

// Without maxAdvances the plan still ends where it is.
func TestLeaderPlanDoesNotAdvanceUnlessAsked(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)].X = 110
	o.Players["3"].X = 12
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20})
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if plan := planOf(t, out); out["action"] != nil || plan["result"] != "no_observed_target_in_area" {
		t.Fatalf("advanced without maxAdvances: %+v", out)
	}
}

// A member who cannot reach the advanced anchor: after straggler_ms the plan
// goes back to the anchor everyone reached and blocks that spot.
func TestLeaderPlanRevertsAnAdvanceAMemberCannotReach(t *testing.T) {
	src := strings.Replace(rangedRouteSource(t, ""), "straggler_ms=45000", "straggler_ms=0", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)].X = 110
	o.Players["3"].X = 12
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 2})
	plan := settleAdvanceRoute(t, p, o, p.decide(observeSparseEncounter(t, p, o)), [3]float64{10, 10, 10}, [3]float64{110, 10, 10})
	to, _ := plan["advanceTo"].(map[string]any)
	if to == nil {
		t.Fatalf("want an advance: %+v", plan)
	}
	// The tank arrives; the walk ends. Member 3 stays behind.
	o.Players["4"].X, o.Players["4"].PositionRevision = float32(to["x"].(float64)), 12
	waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": "adv-a3"})
	var out map[string]any
	for i := 0; i < 4; i++ {
		out = p.decide(observeSparseEncounter(t, p, o)).Output
		if t2, _ := out["task"].(map[string]any); t2 != nil && t2["phase"] == "returning_for_straggler" {
			break
		}
	}
	plan = planOf(t, out)
	anchor, _ := plan["anchor"].(map[string]any)
	if plan["phase"] != "returning_for_straggler" || anchor["x"].(float64) != 10 {
		t.Fatalf("want the anchor back at the start for the straggler: %+v", plan)
	}
	// A later plan never advances back onto the blocked spot.
	o.Players["4"].X, o.Players["4"].PositionRevision = 10, 13
	waitTaskCommand(t, p, map[string]any{"task": "cancel_plan", "id": "adv"})
	for i := 0; i < 6; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "send_party_message" {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
	}
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv9", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 1})
	plan = settleAdvanceRoute(t, p, o, p.decide(observeSparseEncounter(t, p, o)), [3]float64{10, 10, 10}, [3]float64{110, 10, 10})
	if again, _ := plan["advanceTo"].(map[string]any); again != nil && math.Abs(again["x"].(float64)-to["x"].(float64)) < 5 {
		t.Fatalf("advanced onto the blocked spot again: %+v", plan)
	}
}

// Khadgar, DMW 16 Dec 14:37: the map-wide block a straggler_revert leaves
// expires after straggler_block_ms, so a spot blamed for one member's
// stall is open to a later plan again.
func TestLeaderPlanRevertBlockExpires(t *testing.T) {
	src := strings.Replace(rangedRouteSource(t, ""), "straggler_ms=45000", "straggler_ms=0", 1)
	src = strings.Replace(src, "straggler_block_ms=1200000", "straggler_block_ms=1", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)].X = 110
	o.Players["3"].X = 12
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 2})
	plan := settleAdvanceRoute(t, p, o, p.decide(observeSparseEncounter(t, p, o)), [3]float64{10, 10, 10}, [3]float64{110, 10, 10})
	to, _ := plan["advanceTo"].(map[string]any)
	if to == nil {
		t.Fatalf("want an advance: %+v", plan)
	}
	// The tank arrives; the walk ends. Member 3 stays behind.
	o.Players["4"].X, o.Players["4"].PositionRevision = float32(to["x"].(float64)), 12
	waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": "adv-a3"})
	var out map[string]any
	for i := 0; i < 4; i++ {
		out = p.decide(observeSparseEncounter(t, p, o)).Output
		if t2, _ := out["task"].(map[string]any); t2 != nil && t2["phase"] == "returning_for_straggler" {
			break
		}
	}
	plan = planOf(t, out)
	anchor, _ := plan["anchor"].(map[string]any)
	if plan["phase"] != "returning_for_straggler" || anchor["x"].(float64) != 10 {
		t.Fatalf("want the anchor back at the start for the straggler: %+v", plan)
	}
	// A later plan, after the block expired, advances onto that spot again.
	time.Sleep(5 * time.Millisecond)
	o.Players["4"].X, o.Players["4"].PositionRevision = 10, 13
	waitTaskCommand(t, p, map[string]any{"task": "cancel_plan", "id": "adv"})
	for i := 0; i < 6; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "send_party_message" {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
	}
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv9", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 1})
	plan = settleAdvanceRoute(t, p, o, p.decide(observeSparseEncounter(t, p, o)), [3]float64{10, 10, 10}, [3]float64{110, 10, 10})
	if again, _ := plan["advanceTo"].(map[string]any); again == nil || math.Abs(again["x"].(float64)-to["x"].(float64)) >= 5 {
		t.Fatalf("want the expired block open to the advance again: %+v", plan)
	}
}

// Dire Maul West has four floors joined by ramps. When this floor is clear,
// the plan advances down the navmesh route toward the nearest hostile on
// another floor instead of ending.
func TestLeaderPlanAdvancesTowardAnotherFloorWhenThisOneIsClear(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.X, npc.Z = 110, -15 // 25 yd below the anchor's floor
	o.Players["3"].X = 12
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 1})
	d := p.decide(observeSparseEncounter(t, p, o))
	plan := settleAdvanceRoute(t, p, o, d, [3]float64{10, 10, 10}, [3]float64{60, 10, -15}, [3]float64{110, 10, -15})
	to, _ := plan["advanceTo"].(map[string]any)
	if plan["phase"] != "advancing_anchor" || to == nil || to["z"].(float64) >= 10 {
		t.Fatalf("want an advance down the ramp: %+v", plan)
	}
}

// DMW 16 Dec 02:03-02:10 and 02:56-03:05: the ramp to the other floor lay
// ~150 yd along the route. Each 100 yd advance ended on this floor
// (floorNotReached) and the plan cycled between same-floor anchors with no
// pull. Toward another floor the advance runs past the ramp.
func TestLeaderPlanAdvanceTowardAnotherFloorRunsPastAFarRamp(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.X, npc.Z = 170, -15 // 25 yd below, the ramp 102-141 yd along the route
	o.Players["3"].X = 12
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 1})
	d := p.decide(observeSparseEncounter(t, p, o))
	plan := settleAdvanceRoute(t, p, o, d, [3]float64{10, 10, 10}, [3]float64{112, 10, 10}, [3]float64{142, 10, -15}, [3]float64{170, 10, -15})
	to, _ := plan["advanceTo"].(map[string]any)
	if plan["phase"] != "advancing_anchor" || to == nil || to["z"].(float64) > 4 {
		t.Fatalf("want an advance past the far ramp onto the other floor: %+v", plan)
	}
}

// DMW 15 Dec 12:00-14:20: every live hostile was on the floor 32 yd above, no
// route reached it, and each advance toward it ended on this floor. Each
// arrival forgot the skipped targets, so the plan walked between two anchors
// for two hours without a pull. An advance toward another floor that ends on
// this one keeps that target out of the frontier.
func TestLeaderPlanAdvanceThatStaysOnThisFloorKeepsTheOtherFloorSkipped(t *testing.T) {
	p, o := noExplorePolicy(t), leaderPlanObservation()
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.X, npc.Z = 110, 42 // 32 yd above the anchor's floor
	o.Players["3"].X = 12
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 3})
	// The navmesh reaches no ramp: the route ends on this floor.
	plan := settleAdvanceRoute(t, p, o, p.decide(observeSparseEncounter(t, p, o)), [3]float64{10, 10, 10}, [3]float64{60, 10, 10})
	to, _ := plan["advanceTo"].(map[string]any)
	if to == nil || to["z"].(float64) != 10 {
		t.Fatalf("want an advance along this floor: %+v", plan)
	}
	child, _ := plan["child"].(string)
	if child == "" {
		child = "adv-a3"
	}
	o.Players["4"].X, o.Players["4"].PositionRevision = float32(to["x"].(float64)), 12
	o.Players["3"].X = float32(to["x"].(float64)) + 2
	waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": child})
	for i := 0; i < 6; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "instance_entry_status" {
			t.Fatalf("advanced toward the unreachable floor again: %+v", d.Output)
		}
	}
}

// Grommash's review of 868: the 100 yd advance runs ~14 s. A hostile first
// observed during the walk, whose aggro covers a point still ahead on the
// route, stops the walk where the body is; no further move is issued and the
// point reached becomes the anchor.
func TestLeaderPlanStopsAnAdvanceWhenANewHostileBlocksTheRestOfTheWalk(t *testing.T) {
	p, o, d := advancePlan(t, 110, nil)
	plan := settleAdvanceRoute(t, p, o, d, [3]float64{10, 10, 10}, [3]float64{110, 10, 10})
	to, _ := plan["advanceTo"].(map[string]any)
	if plan["phase"] != "advancing_anchor" || to == nil || to["x"].(float64) < 70 {
		t.Fatalf("fixture: want a long advance: %+v", plan)
	}
	// Mid-walk: the tank is at x 40, and a hostile is now seen beside the
	// route at x 65, 12 yd off it.
	self := o.Players["4"]
	self.X = 40
	self.PositionRevision++
	newcomer := uint64(0xf130002c37000009)
	addFallbackTarget(o, newcomer, 0, 1000)
	n := o.Targets[fallbackGUID(newcomer)]
	n.X, n.Y, n.Z = 65, 22, 10
	n.FactionTemplateHostileToSelf = proto.Bool(true)
	n.LevelKnown, n.Level = true, proto.Uint32(60)
	var out map[string]any
	for i := 0; i < 6; i++ {
		d = p.decide(observeSparseEncounter(t, p, o))
		out = d.Output
		if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "travel_to" {
			if x, _ := a["x"].(float64); x > 41 {
				t.Fatalf("a further move toward the blocked route: %+v", a)
			}
		}
		if strings.Contains(fmt.Sprint(out), "advance_stopped_mid_walk") {
			break
		}
	}
	s := fmt.Sprint(out)
	if !strings.Contains(s, "advance_blocked_mid_walk") {
		t.Fatalf("want the walk stopped for the new hostile: %s", s)
	}
}

// Khadgar, review of 901: the walk is one route leg (at most 180 yd). A ramp
// beyond the leg is reached by chaining: an advance toward another floor cut
// short by the leg keeps its target, and the next advance goes on from the
// new anchor. The party, 168 yd behind, is given the walk time before the
// plan treats a member as a straggler.
func TestLeaderPlanChainsAnAdvanceTowardAFloorBeyondOneLeg(t *testing.T) {
	host, err := behavior.NewSession(context.Background(), fallbackSession,
		strings.Replace(rangedRouteSource(t, ""), "straggler_ms=45000", "straggler_ms=1", 1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.X, npc.Z = 300, -15 // the ramp lies past the first 180 yd leg
	o.Players["3"].X = 12
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 3})
	plan := settleAdvanceRouteLeg(t, p, o, p.decide(observeSparseEncounter(t, p, o)), false, [3]float64{10, 10, 10}, [3]float64{178, 10, 10})
	to, _ := plan["advanceTo"].(map[string]any)
	if to == nil || to["x"].(float64) < 170 {
		t.Fatalf("want the advance to the end of the leg: %+v", plan)
	}
	child, _ := plan["child"].(string)
	if child == "" {
		child = "adv-a3"
	}
	o.Players["4"].X, o.Players["4"].PositionRevision = float32(to["x"].(float64)), 12
	waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": child})
	// The healer is still walking the 168 yd behind.
	o.Players["3"].X = 60
	chained, reverted := false, false
	for i := 0; i < 8; i++ {
		time.Sleep(2 * time.Millisecond)
		out := p.decide(observeSparseEncounter(t, p, o)).Output
		pl := planOf(t, out)
		if planHistoryHas(pl, "straggler_revert", "") {
			reverted = true
		}
		for _, h := range pl["history"].([]any) {
			if e, _ := h.(map[string]any); e["event"] == "anchor_advanced" && e["chained"] == true {
				chained = true
			}
		}
	}
	if !chained || reverted {
		t.Fatalf("want a chained advance and the party given time to arrive: chained %v reverted %v", chained, reverted)
	}
	// Once everyone is there, the plan advances again toward the same target.
	o.Players["3"].X = float32(to["x"].(float64)) + 2
	again := false
	for i := 0; i < 8 && !again; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "instance_entry_status" {
			again = true
		}
	}
	if !again {
		t.Fatal("want the chain to go on toward the other floor")
	}
}

// Khadgar, review of 901: the DMW floors (28.6 / -3.6 / -23.3), the target two
// floors down. One advance leaves the anchor's floor and ends at or below the
// middle floor.
func TestLeaderPlanAdvancesDownTheDireMaulFloors(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Players["4"].Z, o.Players["3"].Z = 28.6, 28.6
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.X, npc.Z = 172, -23.3
	o.Players["3"].X = 12
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 2})
	plan := settleAdvanceRoute(t, p, o, p.decide(observeSparseEncounter(t, p, o)),
		[3]float64{10, 10, 28.6}, [3]float64{60, 10, 28.6}, [3]float64{100, 10, -3.6}, [3]float64{130, 10, -3.6}, [3]float64{160, 10, -23.3}, [3]float64{170, 10, -23.3})
	to, _ := plan["advanceTo"].(map[string]any)
	if plan["phase"] != "advancing_anchor" || to == nil || to["z"].(float64) > -2.6 {
		t.Fatalf("want an advance down to the middle floor or below: %+v", plan)
	}
}

// DMW 16 Dec 12:49-12:58: after a relog the new plan's anchor was the tank's
// spot, a floor below the party, which could not route to it. With no
// earlier anchor to go back to, the plan waited for them until a relog, and
// then again. After straggler_ms the anchor moves to the straggler and the
// tank walks there. Grommash, review of 935: never onto the owner, only onto
// a spot outside every creature clearance, and once per plan.
func regroupRun(t *testing.T, setup func(o *actionsv1.EncounterObservationResponse), decisions int) (map[string]any, *fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	points, err := os.ReadFile("../../behaviors/movement-points.lua")
	if err != nil {
		t.Fatal(err)
	}
	src := rangedRouteSource(t, "local encounter_movement_points=(function()\n"+string(points)+"\nend)()\n")
	host, err := behavior.NewSession(context.Background(), fallbackSession, strings.Replace(src, "straggler_ms=45000", "straggler_ms=1", 1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	o.Players["3"].X = 12 // the owner, at the anchor
	o.Party.Group.Members = append(o.Party.Group.Members, &partyv1.Member{Guid: 8, Online: true, Roles: 2})
	o.Players["8"] = fallbackPlayer(8)
	m := o.Players["8"]
	m.PositionKnown, m.MovementKnown, m.MapKnown, m.MapId = true, true, true, o.MapId
	m.X, m.Y, m.Z = 120, 10, 10 // 110 yd away, out of the anchor's reach
	setup(o)
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "rg", "spellId": 3018, "settleMs": 0, "markIcon": 0})
	var pl map[string]any
	for i := 0; i < decisions; i++ {
		time.Sleep(2 * time.Millisecond)
		pl = planOf(t, p.decide(observeSparseEncounter(t, p, o)).Output)
		if planHistoryHas(pl, "straggler_regroup", "") || planHistoryHas(pl, "straggler_spot_unsafe", "") {
			break
		}
	}
	return pl, p, o
}

func TestLeaderPlanRegroupsOnAStragglerWithNoEarlierAnchor(t *testing.T) {
	pl, p, o := regroupRun(t, func(*actionsv1.EncounterObservationResponse) {}, 8)
	a, _ := pl["anchor"].(map[string]any)
	if !planHistoryHas(pl, "straggler_regroup", "") || a == nil || a["x"].(float64) < 100 {
		t.Fatalf("want the anchor moved to the straggler: %+v", pl)
	}
	// The ordinary walk home then takes the tank there.
	walked := false
	for i := 0; i < 4 && !walked; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		task, _ := d.Output["task"].(map[string]any)
		walked = fmt.Sprint(task["phase"]) == "returning_to_anchor" || strings.Contains(fmt.Sprint(d.Output["action"]), "120")
	}
	if !walked {
		t.Fatalf("want the tank walking to the regrouped anchor")
	}
}

func TestLeaderPlanNeverRegroupsOntoTheOwner(t *testing.T) {
	pl, _, _ := regroupRun(t, func(o *actionsv1.EncounterObservationResponse) {
		o.Players["8"].X = 12  // the companion is home
		o.Players["3"].X = 120 // the owner walked off
		o.Players["3"].PositionRevision++
	}, 8)
	if planHistoryHas(pl, "straggler_regroup", "") {
		t.Fatalf("want no regroup onto the owner: %+v", pl)
	}
}

func TestLeaderPlanRefusesAStragglerSpotInsideAClearance(t *testing.T) {
	pl, _, _ := regroupRun(t, func(o *actionsv1.EncounterObservationResponse) {
		const pack = 0xf130002cca000777
		addFallbackTarget(o, pack, 0, 1000)
		q := o.Targets[fallbackGUID(pack)]
		q.FactionTemplateHostileToSelf = proto.Bool(true)
		q.LevelKnown, q.Level = true, proto.Uint32(60)
		q.MapKnown, q.MapId, q.PositionKnown, q.Attackable = true, o.MapId, true, true
		q.X, q.Y, q.Z = 128, 10, 10 // the straggler stands at its edge
		self := o.Players[fallbackGUID(fallbackSelf)]
		self.MapKnown, self.MapId = true, o.MapId // clearances are read for a known body
	}, 8)
	a, _ := pl["anchor"].(map[string]any)
	if planHistoryHas(pl, "straggler_regroup", "") || !planHistoryHas(pl, "straggler_spot_unsafe", "") || a["x"].(float64) > 20 {
		t.Fatalf("want straggler_spot_unsafe and the anchor kept: %+v", pl)
	}
}

// Khadgar, DMW 16 Dec 12:42-12:48: one target cycled for six minutes (no
// shot, body pull ended without a fight). bossTries decays whenever any
// creature is seen dying, so its two-try limit never held. The second failed
// body pull step on a target in this plan skips it.
func TestClearAreaSkipsATargetAfterTwoFailedCycles(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "cyc", "spellId": 3018, "settleMs": 0, "markIcon": 0})
	o.Players["3"].X = 12
	boss := o.Targets[fallbackGUID(fallbackNPC)]
	boss.Entry = 4242
	boss.X, boss.Y = 55, 10
	// A protected (crowd-controlled) pack beside the way: every body pull is
	// refused at it, and it cannot be pulled first.
	const pack = 0xf130002cca000777
	addFallbackTarget(o, pack, 0, 1000)
	q := o.Targets[fallbackGUID(pack)]
	q.FactionTemplateHostileToSelf = proto.Bool(true)
	q.LevelKnown, q.Level = true, proto.Uint32(60)
	q.X, q.Y, q.Z = 40, 22, boss.Z
	q.Protected = true
	// A creature far off that dies between cycles (progress elsewhere).
	const critter = 0xf130002cca000999
	addFallbackTarget(o, critter, 0, 1000)
	c := o.Targets[fallbackGUID(critter)]
	c.X, c.Y = 200, 200
	starts, all := 0, ""
	for i := 0; i < 80 && !strings.Contains(all, "event:target_cycle_skipped"); i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		a, _ := d.Output["action"].(map[string]any)
		switch {
		case a == nil:
		case a["capability"] == "send_party_message" || a["capability"] == "set_raid_mark":
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		case a["capability"] == "ground_layers":
			settleSurvey(t, p, d, anchorFloor)
		case a["capability"] == "line_of_sight":
			settleSight(t, p, d, func(int) bool { return true })
		}
		task, _ := d.Output["task"].(map[string]any)
		pl, _ := task["plan"].(map[string]any)
		if pl == nil {
			break
		}
		hist, _ := pl["history"].([]any)
		for _, h := range hist {
			e, _ := h.(map[string]any)
			s := fmt.Sprint(e)
			if strings.Contains(all, s) {
				continue
			}
			all += s
			if e["event"] == "boss_step_started" && e["targetGuid"] == fallbackGUID(fallbackNPC) {
				starts++
			}
			if e["event"] == "boss_step_ended" {
				c.Alive = proto.Bool(c.Alive != nil && !*c.Alive) // seen alive, then seen dead: bossTries decays
			}
		}
	}
	if !strings.Contains(all, "event:target_cycle_skipped") || starts > 2 {
		t.Fatalf("want the target skipped after its second failed cycle, got %d body pull steps: %s", starts, all[max(0, len(all)-2000):])
	}
}

// DMW 16 Dec 13:59: the party stood beside a ledge step, already inside an
// unpullable pack's radius across a wall and unaggroed. Every advance was
// refused on its first step (aggro_range), so no advance could leave the
// spot. A route that walks away from that pack advances.
func TestLeaderPlanAdvancesAwayFromAPackItAlreadyStandsBeside(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)].X = 160 // the frontier, far east
	o.Players["3"].X = 12
	other := uint64(0xf130002c37000002)
	addFallbackTarget(o, other, 0, 1000)
	pack := o.Targets[fallbackGUID(other)]
	pack.X, pack.Y, pack.Z = 10, -15, 10 // 25 yd south, inside its radius
	pack.FactionTemplateHostileToSelf = proto.Bool(true)
	pack.LevelKnown, pack.Level = true, proto.Uint32(60)
	pack.Protected = true // not a frontier, not pullable from here
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 1})
	d := p.decide(observeSparseEncounter(t, p, o))
	plan := settleAdvanceRoute(t, p, o, d, [3]float64{10, 10, 10}, [3]float64{160, 10, 10})
	to, _ := plan["advanceTo"].(map[string]any)
	if to == nil || plan["phase"] != "advancing_anchor" || to["x"].(float64) < 60 {
		t.Fatalf("want an advance east, away from the pack it stands beside: %+v", plan)
	}
}

// Grommash, review of 939: the exemption is for walking away. A route that
// keeps inside the pack's radius while circling it (getting closer again)
// is refused where it turns back toward the pack.
func TestLeaderPlanAdvanceBesideAPackMustKeepLeaving(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)].X = 160
	o.Players["3"].X = 12
	other := uint64(0xf130002c37000002)
	addFallbackTarget(o, other, 0, 1000)
	pack := o.Targets[fallbackGUID(other)]
	pack.X, pack.Y, pack.Z = 10, -15, 10
	pack.FactionTemplateHostileToSelf = proto.Bool(true)
	pack.LevelKnown, pack.Level = true, proto.Uint32(60)
	pack.Protected = true
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 1})
	d := p.decide(observeSparseEncounter(t, p, o))
	// North 10 yd (leaving), then back south-east past the pack's side.
	plan := settleAdvanceRoute(t, p, o, d, [3]float64{10, 10, 10}, [3]float64{10, 20, 10}, [3]float64{30, -5, 10}, [3]float64{160, -5, 10})
	to, _ := plan["advanceTo"].(map[string]any)
	if to != nil && to["x"].(float64) > 14 {
		t.Fatalf("want the advance to stop before the route turns back toward the pack: %+v", plan)
	}
}

// Khadgar, DMW 16 Dec 13:33: a plan whose observed targets are all skipped
// as unreachable goes back to a known-safe anchor, once per plan: the latest
// other anchor where the party fought, else the nearest anchor it reached
// on this map (explore memory), else the instance arrival point.
// firstFightKills: the creature dies (true) or gets away (false).
var firstFightKills = true

// A creature engaged with the party at the anchor, then observed dead.
func killFirstFight(t *testing.T, p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse) {
	t.Helper()
	add := uint64(0xf130002c37000009)
	addFallbackTarget(o, add, fallbackSelf, 1000)
	mob := o.Targets[fallbackGUID(add)]
	mob.X, mob.Y, mob.Z = 12, 10, 10
	// The other creature is far off for now, so this plan has no next pull.
	o.Targets[fallbackGUID(fallbackNPC)].X = 900
	me := o.Players[fallbackGUID(fallbackSelf)]
	me.CombatKnown, me.InCombat = true, true
	for i := 0; i < 3; i++ {
		p.decide(observeSparseEncounter(t, p, o))
	}
	me.InCombat = false
	mob.Alive, mob.Engaged = proto.Bool(!firstFightKills), false
	if !firstFightKills {
		mob.Present = false // it got away (evade, despawn): no kill
	}
	delete(o.Engagement, fallbackGUID(add))
	// The fight's end is observed.
	p.decide(observeSparseEncounter(t, p, o))
}

func anchorBackRun(t *testing.T, edit func(string) string, fight bool) map[string]any {
	pl, _, _ := anchorBackRunP(t, edit, fight)
	return pl
}

func anchorBackRunP(t *testing.T, edit func(string) string, fight bool) (map[string]any, *fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	return anchorBackWithBudget(t, edit, fight, 0)
}
func anchorBackWithBudget(t *testing.T, edit func(string) string, fight bool, budget int) (map[string]any, *fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	host, err := behavior.NewSession(context.Background(), fallbackSession, edit(rangedRouteSource(t, "")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	p.decide(observeSparseEncounter(t, p, o))
	o.Players["3"].X = 12
	if fight {
		waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "first", "spellId": 3018, "settleMs": 0, "markIcon": 0})
		// The party fights at the first anchor (10,10,10) and kills.
		killFirstFight(t, p, o)
		waitTaskCommand(t, p, map[string]any{"task": "cancel_plan", "id": "first"})
		p.decide(observeSparseEncounter(t, p, o))
	}
	// Later, 110 yd away beside a ledge: the only target has no firing point
	// and cannot be body pulled.
	for _, q := range o.Players {
		q.X += 110
		q.PositionRevision++
	}
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.X, npc.Y = 165, 10 // 45 yd out: no shot from the anchor itself
	npc.PositionRevision++
	p.decide(observeSparseEncounter(t, p, o)) // witness the new stopped spot
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "second", "maxAdvances": budget, "spellId": 3018, "settleMs": 0, "markIcon": 0})
	pl := anchorBackLoop(t, p, o, 30)
	return pl, p, o
}

func anchorBackLoop(t *testing.T, p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse, n int) map[string]any {
	t.Helper()
	var pl map[string]any
	for i := 0; i < n && !planHistoryHas(pl, "anchor_back_to_fight", ""); i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		a, _ := d.Output["action"].(map[string]any)
		switch {
		case a == nil:
		case a["capability"] == "send_party_message" || a["capability"] == "set_raid_mark":
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		case a["capability"] == "ground_layers":
			settleSurvey(t, p, d, anchorFloor)
		case a["capability"] == "line_of_sight":
			settleSight(t, p, d, func(int) bool { return true }) // every column blocked
		}
		task, _ := d.Output["task"].(map[string]any)
		if x, _ := task["plan"].(map[string]any); x != nil {
			pl = x
		}
	}
	return pl
}

// Grommash, review of 938: a fight without a kill (a wipe, or nothing died)
// leaves no fight anchor; a spot used as a way back is not used again by a
// new plan within fight_anchor_reuse_ms, and the spot left is blocked for
// later plans on this map and visit.
func TestClearAreaRecordsAFightAnchorOnlyAfterAKill(t *testing.T) {
	firstFightKills = false
	defer func() { firstFightKills = true }()
	pl := anchorBackRun(t, func(s string) string { return s }, true)
	if planHistoryHas(pl, "anchor_back_to_fight", "") && strings.Contains(fmt.Sprint(pl["history"]), "source:fight") {
		t.Fatalf("went back to a fight anchor with no kill recorded: %+v", pl)
	}
}

func TestClearAreaNewPlanDoesNotReuseARecentWayBack(t *testing.T) {
	pl, p, o := anchorBackRunP(t, func(s string) string { return s }, true)
	wantAnchorBack(t, pl, "fight", 10)
	waitTaskCommand(t, p, map[string]any{"task": "cancel_plan", "id": "second"})
	p.decide(observeSparseEncounter(t, p, o))
	// A new plan in the same spot, minutes later: the same way back is not
	// taken again.
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "third", "spellId": 3018, "settleMs": 0, "markIcon": 0})
	pl = anchorBackLoop(t, p, o, 30)
	if planHistoryHas(pl, "anchor_back_to_fight", "") {
		if a, _ := pl["anchor"].(map[string]any); a != nil && math.Abs(a["x"].(float64)-10) < 2 {
			t.Fatalf("a new plan went back to the spot used minutes ago: %+v", pl)
		}
	}
}

func wantAnchorBack(t *testing.T, pl map[string]any, source string, x float64) {
	t.Helper()
	a, _ := pl["anchor"].(map[string]any)
	if !planHistoryHas(pl, "anchor_back_to_fight", "") || !strings.Contains(fmt.Sprint(pl["history"]), "source:"+source) ||
		a == nil || a["x"].(float64) < x-1 || a["x"].(float64) > x+1 {
		t.Fatalf("want the plan back at the %s anchor x=%v: %+v", source, x, pl)
	}
}

func TestClearAreaGoesBackToAFightAnchorWhenEveryTargetIsUnreachable(t *testing.T) {
	wantAnchorBack(t, anchorBackRun(t, func(s string) string { return s }, true), "fight", 10)
}

// The explore memory (915: every anchor reached on this map, and the arrival
// point) is seeded here as the running client would hold it.
func seedExplored(points, arrival string) func(string) string {
	return func(s string) string {
		return strings.Replace(s, "function fallback_anchor(plan,obs,now)\n",
			"function fallback_anchor(plan,obs,now)\n    state.explored={mapId=plan.mapId,points={"+points+"},arrival="+arrival+"}\n", 1)
	}
}

func TestClearAreaGoesBackToAReachedAnchorWithNoFightRecorded(t *testing.T) {
	wantAnchorBack(t, anchorBackRun(t, seedExplored("{x=40,y=10,z=10},{x=60,y=10,z=10}", "{x=0,y=10,z=10}"), false), "reached", 60)
}

func TestClearAreaGoesBackToTheArrivalPointWithNothingElseKnown(t *testing.T) {
	wantAnchorBack(t, anchorBackRun(t, seedExplored("", "{x=0,y=10,z=10}"), false), "arrival", 0)
}

// Grommash, review of 935: two stragglers must not ping-pong the anchor. After
// one regroup the party stands at the new anchor; a second companion then
// walks off out of reach. No second regroup: the plan keeps waiting (the
// never-stop ladder acts) instead of moving the anchor again.
func TestLeaderPlanRegroupsOncePerPlan(t *testing.T) {
	pl, p, o := regroupRun(t, func(o *actionsv1.EncounterObservationResponse) {
		o.Party.Group.Members = append(o.Party.Group.Members, &partyv1.Member{Guid: 9, Online: true, Roles: 4})
		o.Players["9"] = fallbackPlayer(9)
		n := o.Players["9"]
		n.PositionKnown, n.MovementKnown, n.MapKnown, n.MapId = true, true, true, o.MapId
		n.X, n.Y, n.Z = 12, 12, 10 // home at first
	}, 8)
	if !planHistoryHas(pl, "straggler_regroup", "") {
		t.Fatalf("fixture: want the first regroup: %+v", pl)
	}
	// Everyone but the second companion reaches the new anchor at (120,10).
	for _, g := range []string{"4", "3"} {
		o.Players[g].X, o.Players[g].Y = 120, 10
		o.Players[g].PositionRevision++
	}
	n := o.Players["9"]
	n.X, n.Y = 120, 140 // 130 yd off, out of reach
	n.PositionRevision++
	regroups := map[string]bool{}
	for i := 0; i < 20; i++ {
		time.Sleep(2 * time.Millisecond)
		d := p.decide(observeSparseEncounter(t, p, o))
		task, _ := d.Output["task"].(map[string]any)
		plan, _ := task["plan"].(map[string]any)
		hist, _ := plan["history"].([]any)
		for _, h := range hist {
			if e, _ := h.(map[string]any); e["event"] == "straggler_regroup" {
				regroups[fmt.Sprint(e["guid"])] = true
			}
		}
		if a, _ := d.Output["action"].(map[string]any); a != nil && (a["capability"] == "send_party_message" || a["capability"] == "set_raid_mark") {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
	}
	if regroups["9"] {
		t.Fatalf("want at most one regroup per plan; it moved again onto the second straggler: %v", regroups)
	}
}

// Joel, 15 Dec: companions never stop. DMW 16 Dec 04:00, 04:50-04:58: with no
// hostile in view every plan ended nothing_left_to_advance_toward and the
// party stood still. A clear with nothing observed explores: it advances
// toward a point away from where it has been.
func TestLeaderPlanExploresWhenNothingIsObserved(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	delete(o.Targets, fallbackGUID(fallbackNPC))
	o.Players["3"].X = 12
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 3})
	got, err := p.host.Decide(context.Background(), map[string]any{"kind": "encounter", "observationSequence": observeSparseEncounter(t, p, o)})
	if err != nil {
		st := p.host.Status()
		t.Fatalf("%v %q %+v", err, st.Fault, st.LastExecutionFault)
	}
	d := got
	plan := planOf(t, d.Output)
	if plan["stage"] == "end" || plan["result"] != nil || !planHistoryHas(plan, "explore", "") {
		t.Fatalf("want an explore advance, not the end: %+v", plan)
	}
	if a, _ := d.Output["action"].(map[string]any); a == nil || a["capability"] != "instance_entry_status" {
		t.Fatalf("want the explore advance to read its start: %+v", d.Output)
	}
}

// noExplorePolicy is the ranged route policy with explore_when_empty off: the
// plan ends when nothing is left to pull or advance toward, as before.
func noExplorePolicy(t *testing.T) *fallbackPolicyTest {
	t.Helper()
	src := rangedRouteSource(t, "")
	if !strings.Contains(src, "explore_when_empty=true") {
		t.Fatal("explore_when_empty tuning missing")
	}
	host, err := behavior.NewSession(context.Background(), fallbackSession, strings.Replace(src, "explore_when_empty=true", "explore_when_empty=false", 1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	return &fallbackPolicyTest{t: t, host: host}
}

// DMW 16 Dec 05:04-05:07: a refused explore goal went into frontierSkipped,
// which reads as a creature skipped for now. An explore goal stays out of it.
func TestLeaderPlanRefusedExploreIsNotASkippedCreature(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	delete(o.Targets, fallbackGUID(fallbackNPC))
	o.Players["3"].X = 12
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 3})
	d := p.decide(observeSparseEncounter(t, p, o))
	rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
	d = p.decide(observeSparseEncounter(t, p, o))
	if a, _ := d.Output["action"].(map[string]any); a == nil || a["capability"] != "plan_route_leg" {
		t.Fatalf("fixture: want the explore route read: %+v", d.Output)
	}
	rangedReadReceipt(t, p, d, nil, behavior.ActionFailed)
	plan := planOf(t, p.decide(observeSparseEncounter(t, p, o)).Output)
	if !planHistoryHas(plan, "advance_skipped", "") {
		t.Fatalf("fixture: want the refused explore skipped: %+v", plan)
	}
	// advance_skipped marks frontierSkipped[towards]; an explore goal has none.
	for _, h := range plan["history"].([]any) {
		if e := h.(map[string]any); e["event"] == "advance_skipped" && e["towards"] != nil {
			t.Fatalf("a refused explore goal was skipped as a creature: %+v", e)
		}
	}
}

// Grommash, review of 915: from the entry anchor all twelve explore
// directions tie, and the first (+x) could walk the party into the entrance's
// area trigger. The arrival point faces into the instance; the entrance is
// behind it. Here the party arrives facing +x; among the tied directions the
// old pick (by float noise) was -x, toward the entrance.
func TestLeaderPlanExploresAwayFromTheEntrance(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	delete(o.Targets, fallbackGUID(fallbackNPC))
	o.Players["3"].X = 12
	self := o.Players["4"]
	self.Orientation = 0
	inside := o.GetMapId()
	o.MapId = proto.Uint32(inside + 1) // outside: another map
	o.VisitId++
	for i := 0; i < 3; i++ {
		p.decide(observeSparseEncounter(t, p, o))
	}
	o.MapId = proto.Uint32(inside) // the first witnessed pose inside is the arrival
	o.VisitId++
	for i := 0; i < 3; i++ {
		p.decide(observeSparseEncounter(t, p, o))
	}
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 3})
	plan := planOf(t, p.decide(observeSparseEncounter(t, p, o)).Output)
	var goal map[string]any
	for _, h := range plan["history"].([]any) {
		if e := h.(map[string]any); e["event"] == "explore" {
			goal, _ = e["goal"].(map[string]any)
		}
	}
	if goal == nil || goal["x"].(float64) <= float64(self.X) {
		t.Fatalf("want the explore ahead of the arrival facing (+x), away from the entrance: %+v", plan["history"])
	}
}

// Grommash, review of 915: a relog starts a new visitId in the same instance.
// The explore memory, arrival point included, is the map's and survives it.
func TestLeaderPlanExploreMemorySurvivesANewVisit(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	inside := o.GetMapId()
	o.MapId = proto.Uint32(inside + 1)
	o.VisitId++
	for i := 0; i < 3; i++ {
		p.decide(observeSparseEncounter(t, p, o))
	}
	o.MapId = proto.Uint32(inside)
	o.VisitId++
	for i := 0; i < 3; i++ {
		p.decide(observeSparseEncounter(t, p, o))
	}
	arrival := func() string {
		st, err := p.host.State(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		s := fmt.Sprint(st.Checkpoint)
		if i := strings.Index(s, "arrival:"); i >= 0 {
			return s[i : i+40]
		}
		return ""
	}
	before := arrival()
	if before == "" {
		st, _ := p.host.State(context.Background())
		s := fmt.Sprint(st.Checkpoint)
		if i := strings.Index(s, "explored"); i >= 0 {
			s = s[i:]
		}
		t.Fatalf("fixture: want an arrival point recorded: %.300s", s)
	}
	o.VisitId++
	o.Players["4"].X += 20
	p.decide(observeSparseEncounter(t, p, o))
	if after := arrival(); after != before {
		t.Fatalf("a new visit reset the explore memory: %q -> %q", before, after)
	}
}

// Grommash, review of 915: right after a map change the observation often
// has no self yet, exactly while the arrival point is unset. Decide must not
// fault on it, and the arrival is taken once self appears.
func TestLeaderPlanArrivalWaitsForSelfAfterAMapChange(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	inside := o.GetMapId()
	o.MapId = proto.Uint32(inside + 1)
	o.VisitId++
	p.decide(observeSparseEncounter(t, p, o))
	o.MapId = proto.Uint32(inside)
	o.VisitId++
	self := o.Players["4"]
	delete(o.Players, "4")
	for i := 0; i < 3; i++ {
		p.decide(observeSparseEncounter(t, p, o))
	}
	o.Players["4"] = self
	for i := 0; i < 3; i++ {
		p.decide(observeSparseEncounter(t, p, o))
	}
	st, err := p.host.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s := fmt.Sprint(st.Checkpoint); !strings.Contains(s, "arrival:") {
		t.Fatalf("want the arrival taken once self appears: %.300s", s)
	}
}

// DMW 16 Dec 05:37-07:00: after Prince Tortheldrin (the West wing's last
// boss) died, the clear explored through the library into Dire Maul North,
// on the same map. A dead wing-final boss completes the clear: no explore.
func TestLeaderPlanEndsWhenTheWingsFinalBossIsDead(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.MapId = proto.Uint32(429)
	for _, pl := range o.Players {
		pl.MapId = proto.Uint32(429)
	}
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.MapId = proto.Uint32(429)
	npc.Entry = 11486
	npc.Alive = proto.Bool(false)
	o.Players["3"].X = 12
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 3})
	plan := planOf(t, p.decide(observeSparseEncounter(t, p, o)).Output)
	if plan["result"] != "instance_complete" || planHistoryHas(plan, "explore", "") {
		t.Fatalf("want the clear complete after the final boss, not an explore: %+v", plan)
	}
}

// Khadgar, DMW 17 Dec 02:57:59: Arlen died to Illyanna Ravenoak (11488),
// whose entry the driver excluded from the plan's targets. An excluded enemy
// is still a danger zone: an advance stops on the route before its aggro
// range plus clearance, exactly as for any other pack.
func TestLeaderPlanAdvanceStopsBeforeAnExcludedEnemy(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)].X = 75
	o.Players["3"].X = 12
	other := uint64(0xf130002c37000002)
	addFallbackTarget(o, other, 0, 1000)
	boss := o.Targets[fallbackGUID(other)]
	boss.X, boss.Y, boss.Z = 10, 78, 10
	boss.Entry = 11488
	boss.FactionTemplateHostileToSelf = proto.Bool(true)
	boss.LevelKnown, boss.Level = true, proto.Uint32(60)
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20,
		"maxAdvances": 1, "excludeEntries": []any{11488}})
	d := p.decide(observeSparseEncounter(t, p, o))
	plan := settleAdvanceRoute(t, p, o, d, [3]float64{10, 10, 10}, [3]float64{10, 60, 10}, [3]float64{75, 60, 10}, [3]float64{75, 40, 10})
	to, _ := plan["advanceTo"].(map[string]any)
	if to == nil || to["x"].(float64) != 10 || to["y"].(float64) > 47 {
		t.Fatalf("want the advance to stop before the excluded enemy's range: %+v", plan)
	}
}

// The morning party gave up a lower landing, then selected a different
// upstairs enemy. Its fresh leg ran back into the abandoned pocket. The
// last unblocked waypoint just outside the pocket is no new destination.
func TestAbandonedFloorReturn(t *testing.T) {
	for _, mode := range []string{"repeat", "refresh", "combat", "climb", "other_endpoint", "fresh", "reached", "closer", "reload"} {
		t.Run(mode, func(t *testing.T) {
			src := rangedRouteSource(t, "")
			// Seed the completed retreat only. The target, both reads, clipping,
			// and candidate selection go through the ordinary encounter policy.
			hook := "local to,stop,blocker=advance_along_route(plan,obs,leg.plannedPoints,cur.otherFloor)"
			inject := "if not plan.anchorBack then plan.anchorBack=true;plan.blockedAnchors={{x=112.31674,y=472.66745,z=-4.39927}};plan.returnPocket={from=plan.blockedAnchors[1],back=plan.anchor,skips={}} end\n        "
			src = strings.Replace(src, hook, inject+hook, 1)
			host, err := behavior.NewSession(context.Background(), fallbackSession, src)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(host.Close)
			p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
			for _, u := range o.Players {
				u.X = 22.4
				u.Y = 388.61
				u.Z = -3.604
				u.PositionRevision++
				u.CombatKnown = true
			}
			n := o.Targets[fallbackGUID(fallbackNPC)]
			n.X, n.Y, n.Z, n.PositionRevision = -79.4082, 437.517, 28.6859, 2
			n.PositionAgeMs = proto.Uint64(36933)
			if mode == "repeat" || mode == "reload" {
				other := proto.Clone(n).(*actionsv1.EncounterCreature)
				other.Guid++
				other.X -= 2
				o.Targets[fallbackGUID(other.Guid)] = other
			}
			if mode == "fresh" {
				n.PositionAgeMs = proto.Uint64(50)
			}
			if mode == "closer" {
				n.X = 160
			}
			tick := func() behavior.Decision { return p.decide(observeSparseEncounter(t, p, o)) }
			tick()
			waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "retry", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 5})
			a, b, c := [3]float64{22.4, 388.61, -3.604}, [3]float64{40, 456, -4}, [3]float64{113.289, 473.556, -4.399}
			if mode == "climb" {
				b[2] = 7
			}
			if mode == "other_endpoint" {
				c[0] += 10
			}
			pl := settleAdvanceRouteLeg(t, p, o, tick(), mode == "reached", a, b, c)
			if mode == "climb" || mode == "other_endpoint" || mode == "fresh" || mode == "closer" || mode == "reached" {
				if pl["advanceTo"] == nil {
					t.Fatalf("unexpected skip %v", pl["phase"])
				}
				return
			}
			if pl["advanceTo"] != nil || pl["phase"] != "abandoned_floor_return" {
				t.Fatalf("unexpected walk %v %v", pl["advanceTo"], pl["phase"])
			}
			if mode == "reload" {
				if _, err := p.host.Reload(context.Background(), src+"\n--reload", p.host.Status().Revision); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "refresh" {
				n.PositionRevision++
			}
			if mode == "combat" {
				o.Players["3"].InCombat = true
				observeSparseEncounter(t, p, o)
				o.Players["3"].InCombat = false
			}
			d := tick()
			if mode == "repeat" || mode == "reload" {
				if got := planOf(t, d.Output)["targetGuid"]; got != fallbackGUID(n.Guid+1) {
					t.Fatalf("wanted the adjacent candidate, got %v", got)
				}
				after := settleAdvanceRouteLeg(t, p, o, d, true, a, [3]float64{20, 396, 3}, [3]float64{20, 405, 8})
				if after["advanceTo"] == nil {
					t.Fatalf("changed route withheld %v", after["phase"])
				}
				return
			}
			if mode == "refresh" || mode == "combat" {
				if planOf(t, d.Output)["stage"] != "advance_status" {
					t.Fatalf("fresh route not considered %v", planOf(t, d.Output))
				}
			}
		})
	}
}

// Seed earlier exploration only. Let an actual rejected pull choose the
// fallback, observe the group there, and verify the next route decision.
func TestReachedFallbackDefersWrongFloor(t *testing.T) {
	pl, p, o := anchorBackWithBudget(t, seedExplored("{x=10,y=10,z=10}", "{x=0,y=10,z=10}"), false, 5)
	wantAnchorBack(t, pl, "reached", 10)
	for _, u := range o.Players {
		u.X = 10
		u.PositionRevision++
		u.CombatKnown = true
	}
	n := o.Targets[fallbackGUID(fallbackNPC)]
	n.Guid++
	n.X, n.Y, n.Z, n.PositionRevision = -80, 60, 42, 7
	n.PositionAgeMs = proto.Uint64(37000)
	o.Targets = map[string]*actionsv1.EncounterCreature{fallbackGUID(n.Guid): n}
	tick := func() behavior.Decision { return p.decide(observeSparseEncounter(t, p, o)) }
	d := tick()
	for i := 0; i < 8; i++ {
		a, _ := d.Output["action"].(map[string]any)
		if a != nil && a["capability"] == "instance_entry_status" {
			break
		}
		if a != nil && a["capability"] == "send_party_message" {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
		d = tick()
	}
	pl = settleAdvanceRouteLeg(t, p, o, d, false, [3]float64{10, 10, 10}, [3]float64{121, 10, 10})
	if pl["phase"] != "abandoned_floor_return" || pl["advanceTo"] != nil {
		t.Fatalf("returned: %v", pl["phase"])
	}
	n.PositionAgeMs = proto.Uint64(1)
	observeSparseEncounter(t, p, o)
	n.PositionAgeMs = proto.Uint64(38000)
	if planOf(t, tick().Output)["stage"] != "advance_status" {
		t.Fatal("batched new sighting did not reopen route")
	}
}
func TestCheckedRamp(t *testing.T) {
	for _, mode := range []string{"blocked", "no projection", "bend", "missing pose", "peer", "drift", "intruder", "visible", "moved", "uncertain", "combat", "owner", "missing"} {
		t.Run(mode, func(t *testing.T) {
			module, err := os.ReadFile("../../behaviors/movement-points.lua")
			if err != nil {
				t.Fatal(err)
			}
			if mode == "no projection" {
				module = []byte(strings.Replace(string(module), "function M.project(", "function M.project(...) return nil end\nlocal function original(", 1))
			}
			p, o := newRangedRoutePolicy(t, "local encounter_movement_points=(function()\n"+string(module)+"\nend)()\n"), leaderPlanObservation()
			o.HostOwned = proto.Bool(true)
			o.Interaction = &actionsv1.InteractionObservation{}
			o.Navigation.MovementPointsSupported = true
			for _, u := range o.Players {
				u.X = 125.06666
				u.Y = 483.46664
				u.Z = -2.377455
				u.MovementKnown = true
				u.CombatKnown = true
				u.PositionRevision++
			}
			n := o.Targets[fallbackGUID(fallbackNPC)]
			n.X, n.Y, n.Z, n.PositionRevision = 121.059, 488.502, 28.6844, 2
			n.Level = proto.Uint32(59)
			n.PositionAgeMs = proto.Uint64(80000)
			tick := func() behavior.Decision { return p.decide(observeSparseEncounter(t, p, o)) }
			tick()
			waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "rise", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 5})
			d := readAdvanceRoute(t, p, o, tick(), false, [3]float64{125.06666, 483.46664, -2.377455}, [3]float64{125.06666, 520, 20.2}, [3]float64{125.06666, 535, 27.5})
			selected := d.Output["action"].(map[string]any)
			if selected["capability"] != "plan_route_leg" {
				t.Fatal("missing destination route")
			}
			{
				to := selected
				pts, _ := routePoints([3]float64{125.06666, 483.46664, -2.377455}, [3]float64{125.06666, 520, 20.2}, [3]float64{125.06666, 535, 27.5})
				var path [][3]float32
				for _, point := range pts {
					q := point.(map[string]any)
					path = append(path, [3]float32{float32(q["x"].(float64)), float32(q["y"].(float64)), float32(q["z"].(float64))})
					if math.Abs(q["y"].(float64)-to["y"].(float64)) < .001 {
						break
					}
				}

				reply := rangedLegReply(o, path)
				reply["start"].(map[string]any)["revision"] = "77"
				rangedReadReceipt(t, p, d, reply, behavior.ActionConfirmed)
				d = tick()
			}
			for b := 0; b < 15; b++ {
				a, _ := d.Output["action"].(map[string]any)
				if a == nil || a["capability"] != "line_of_sight" {
					pl := planOf(t, d.Output)
					to, _ := pl["advanceTo"].(map[string]any)
					accepted := mode == "blocked" || mode == "no projection" || mode == "bend" || mode == "missing pose" || mode == "peer" || mode == "drift"
					if b == 0 || accepted && (to == nil || to["z"].(float64) < 10) || !accepted && to != nil {
						t.Fatalf("b=%d phase=%v to=%v", b, pl["phase"], to)
					}
					if accepted {
						switch mode {
						case "missing pose":
							o.Players["4"].PositionKnown = false
						case "peer":
							o.Players["3"].Present = false
						case "drift":
							o.Players["4"].X += 9
							o.Players["4"].PositionRevision++
						}
						for j := 0; j < 6; j++ {
							d = tick()
							a, _ = d.Output["action"].(map[string]any)
							status := rangedStatusReply(o)
							switch a["capability"] {
							case "instance_entry_status":
								rangedReadReceipt(t, p, d, status, behavior.ActionConfirmed)
							case "acquire_idle_interaction":
								status["interactionOwner"], status["interactionLeaseRemainingMs"] = "exploration", "30000"
								o.Interaction.Owner, o.Interaction.Token = "exploration", "ours"
								rangedReadReceipt(t, p, d, map[string]any{"token": "ours", "state": status}, behavior.ActionConfirmed)
							case "plan_route_leg":
								pts, _ := routePoints([3]float64{125.06666, 483.46664, -2.377455}, [3]float64{125.06666, 520, 20.2}, [3]float64{125.06666, 535, 27.5})
								var path [][3]float32
								for _, point := range pts {
									q := point.(map[string]any)
									path = append(path, [3]float32{float32(q["x"].(float64)), float32(q["y"].(float64)), float32(q["z"].(float64))})
									if math.Abs(q["y"].(float64)-to["y"].(float64)) < .001 {
										break
									}
								}
								if mode == "bend" {
									path[2][0] += .3
								}
								rangedReadReceipt(t, p, d, rangedLegReply(o, path), behavior.ActionConfirmed)
							case "travel_to":
								if mode != "blocked" {
									t.Fatal("unexpected movement", mode)
								}
								mp := d.Output["movementPoints"].(map[string]any)
								if mp["creatureClearances"].(map[string]any)[fallbackGUID(fallbackNPC)] != float64(30) {
									t.Fatal("lost margin")
								}
								return
							default:
								if mode == "blocked" {
									t.Fatalf("unexpected step %v %v", j, d.Output["task"])
								}
							}
						}
						if mode == "blocked" {
							t.Fatal("no movement")
						}
					}
					return
				}
				id, err := p.host.ReserveAction(d)
				if err != nil {
					t.Fatal(err)
				}
				var results []any
				for _, pair := range a["pairs"].([]any) {
					results = append(results, map[string]any{"pair": pair, "clear": mode == "visible", "error": ""})
				}
				out := behavior.ActionConfirmed
				switch mode {
				case "intruder":
					addFallbackTarget(o, 99, 0, 1000)
					u := o.Targets["99"]
					u.X, u.Y, u.Z = 125, 490, 2
					u.FactionTemplateHostileToSelf = proto.Bool(true)
					observeSparseEncounter(t, p, o)
					delete(o.Targets, "99")
				case "moved":
					n.PositionRevision++
				case "uncertain":
					out = behavior.ActionUnknown
				case "combat":
					o.Players["3"].InCombat = true
				case "owner":
					o.HostOwned = proto.Bool(false)
				case "missing":
					results = nil
				}
				if _, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: out, Payload: map[string]any{"capability": "line_of_sight", "policy_request_id": d.Output["actionRequestId"], "phase": "line_of_sight_returned", "result": map[string]any{"results": results, "sessionId": a["sessionId"], "selfGuid": a["selfGuid"], "visitId": a["visitId"], "mapId": a["mapId"]}}}}); err != nil {
					t.Fatal(err)
				}
				d = tick()
			}
			t.Fatal("unbounded")
		})
	}
}
