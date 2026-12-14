package world

import (
	"context"
	"fmt"
	"math"
	"os"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

func rangedRouteSource(t *testing.T, intent string) string {
	t.Helper()
	module, err := os.ReadFile("../../behaviors/instance-entry.lua")
	if err != nil {
		t.Fatal(err)
	}
	return withClassModules("local encounter_instance_entry=(function()\n" + string(module) + "\nend)()\n" + intent + readEncounterBundle(t))
}
func newRangedRoutePolicy(t *testing.T, intent string) *fallbackPolicyTest {
	t.Helper()
	host, err := behavior.NewSession(context.Background(), fallbackSession, rangedRouteSource(t, intent))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	return &fallbackPolicyTest{t: t, host: host}
}
func rangedReadReceipt(t *testing.T, p *fallbackPolicyTest, d behavior.Decision, result map[string]any, outcome behavior.ActionOutcome) {
	t.Helper()
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	a := d.Output["action"].(map[string]any)
	_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: outcome, Payload: map[string]any{"capability": a["capability"], "policy_request_id": d.Output["actionRequestId"], "transport_written": false, "result": result}}})
	if err != nil {
		t.Fatal(err)
	}
}
func rangedClientRevision(o *actionsv1.EncounterObservationResponse) uint64 {
	if n := o.Players["4"].WrittenPositionRevision; n > 0 {
		return n
	}
	return 100
}
func rangedStatusReply(o *actionsv1.EncounterObservationResponse) map[string]any {
	p := o.Players["4"]
	return map[string]any{"sessionId": fallbackSession, "selfGuid": "4", "position": map[string]any{"known": true, "mapKnown": true, "mapId": float64(o.GetMapId()), "revision": fallbackGUID(rangedClientRevision(o)), "x": float64(p.X), "y": float64(p.Y), "z": float64(p.Z)}}
}
func rangedLegReply(o *actionsv1.EncounterObservationResponse, points [][3]float32) map[string]any {
	rows := make([]any, len(points))
	var length float64
	for i, p := range points {
		rows[i] = map[string]any{"x": float64(p[0]), "y": float64(p[1]), "z": float64(p[2])}
		if i > 0 {
			a := points[i-1]
			length += math.Sqrt(float64((p[0]-a[0])*(p[0]-a[0]) + (p[1]-a[1])*(p[1]-a[1]) + (p[2]-a[2])*(p[2]-a[2])))
		}
	}
	start := rangedStatusReply(o)["position"].(map[string]any)
	end := points[len(points)-1]
	return map[string]any{"sessionId": fallbackSession, "selfGuid": "4", "visitId": fallbackGUID(o.VisitId), "mapId": float64(o.GetMapId()), "serverPositionRevision": fallbackGUID(o.Players["4"].PositionRevision), "start": start, "endpoint": map[string]any{"known": true, "mapKnown": true, "mapId": float64(o.GetMapId()), "x": float64(end[0]), "y": float64(end[1]), "z": float64(end[2])}, "pointCount": len(points), "pathLength": length, "plannedPoints": rows, "goalReached": true}
}
func prepareRangedRoute(t *testing.T, p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse, points [][3]float32) {
	t.Helper()
	d := pullAction(t, p, o, "instance_entry_status")
	rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
	d = pullAction(t, p, o, "plan_route_leg")
	a := d.Output["action"].(map[string]any)
	if a["expectedPositionRevision"] != fallbackGUID(rangedClientRevision(o)) {
		t.Fatal("raw floor substituted for current written start", a)
	}
	rangedReadReceipt(t, p, d, rangedLegReply(o, points), behavior.ActionConfirmed)
}
func straightRangedRoute(o *actionsv1.EncounterObservationResponse, x float32) [][3]float32 {
	p := o.Players["4"]
	points := [][3]float32{{p.X, p.Y, p.Z}}
	start := p.X
	for math.Abs(float64(x-start)) > 1.5 {
		step := float32(1.5)
		if x < start {
			step = -step
		}
		start += step
		points = append(points, [3]float32{start, p.Y, p.Z})
	}
	return append(points, [3]float32{x, p.Y, p.Z})
}
func advanceRangedPose(t *testing.T, o *actionsv1.EncounterObservationResponse, d behavior.Decision, wall bool) {
	t.Helper()
	a := d.Output["action"].(map[string]any)
	self := o.Players["4"]
	if a["capability"] != "move_body" || a["respectCreatureClearances"] != true || a["durationMs"].(float64) > 2500 {
		t.Fatal("route bypassed bounded physical writer", a)
	}
	angle := float64(self.Orientation) + a["bearingRadians"].(float64)
	dist := float64(self.GetGroundRunSpeed()) * a["durationMs"].(float64) / 1000
	fromX, fromY := float64(self.X), float64(self.Y)
	for i := 1; i <= 20; i++ {
		q := float64(i) / 20
		x, y := fromX+math.Cos(angle)*dist*q, fromY+math.Sin(angle)*dist*q
		if wall && x > 10.9 && x < 13.1 && y < 11.1 {
			t.Fatal("movement cut the adjacent synthetic wall instead of following real corners", a, x, y)
		}
	}
	revision := rangedClientRevision(o) + 2
	self.X, self.Y = float32(fromX+math.Cos(angle)*dist), float32(fromY+math.Sin(angle)*dist)
	self.Orientation = float32(angle)
	self.PositionEstimated = true
	self.WrittenPositionRevision = revision
}
func applyRangedBody(t *testing.T, p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse, d behavior.Decision, wall bool) {
	advanceRangedPose(t, o, d, wall)
	settleRangedBody(t, p, d, behavior.ActionSettledUnverified)
}
func driveRangedRoute(t *testing.T, p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse, first behavior.Decision, wall, reload bool) behavior.Decision {
	t.Helper()
	d := first
	for tick := 0; tick < 100; tick++ {
		if tick > 0 {
			d = p.decide(observeSparseEncounter(t, p, o))
		}
		a, _ := d.Output["action"].(map[string]any)
		if a["capability"] == "movement_owner" {
			return d
		}
		if a == nil {
			continue
		}
		if a["capability"] != "move_body" {
			t.Fatal("unexpected route action", d.Output)
		}
		applyRangedBody(t, p, o, d, wall)
		if reload && tick == 0 {
			if _, err := p.host.Reload(context.Background(), rangedRouteSource(t, "local encounter_intent={role='tank'}\n")+"\n-- route checkpoint", p.host.Status().Revision); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Fatal("route never completed", d.Output)
	return d
}
func outboundRoutedPull(t *testing.T) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	p, o := newRangedRoutePolicy(t, "local encounter_intent={role='tank'}\n"), pullBackObservation()
	self := o.Players["4"]
	self.ClassKnown, self.ClassId = true, 1
	self.PositionRevision = 11
	self.GroundRunSpeed = proto.Float32(7)
	o.Navigation.BodyMovementSupported, o.Navigation.CreatureClearancesSupported = true, true
	o.Spells["3018"] = &actionsv1.EncounterSpell{Known: true, Ready: true, Available: true, MetadataKnown: true}
	o.Targets[fallbackGUID(fallbackNPC)].X = 40
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "ranged_pull", "id": "bow", "targetGuid": fallbackGUID(fallbackNPC), "spellId": 3018, "arrivalYards": .5, "anchor": map[string]any{"sessionId": fallbackSession, "selfGuid": "4", "visitId": "1", "mapId": 0, "positionRevision": "11", "x": 10, "y": 10, "z": 10}, "firingPoint": map[string]any{"x": 14, "y": 10, "z": 10}})
	d := pullAction(t, p, o, "movement_owner")
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "acquire", "task:bow", "route-token")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "task:bow", RemainingMs: 3000}
	return p, o
}

func TestRangedPullFreshCornersAvoidBlockedStraightLaneAndReturnInCombat(t *testing.T) {
	p, o := outboundRoutedPull(t)
	outbound := [][3]float32{{10, 10, 10}, {10, 12, 10}, {12, 12, 10}, {14, 12, 10}, {14, 10, 10}}
	prepareRangedRoute(t, p, o, outbound)
	first := pullAction(t, p, o, "move_body")
	if math.Abs(first.Output["action"].(map[string]any)["bearingRadians"].(float64)-math.Pi/2) > .01 {
		t.Fatal("direct blocked east lane was selected", first.Output)
	}
	d := driveRangedRoute(t, p, o, first, true, true)
	a := d.Output["action"].(map[string]any)
	if a["mode"] != "release" || math.Abs(float64(o.Players["4"].X-14)) > .05 || math.Abs(float64(o.Players["4"].Y-10)) > .05 {
		t.Fatal("shot handoff preceded actual corner progress", d.Output, o.Players["4"])
	}
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "release", "task:bow", "")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
	shot := rangedPullCast(t, p, o)
	rangedShotReceipt(t, p, shot, behavior.ActionSettledUnverified, true)
	d = pullAction(t, p, o, "movement_owner")
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "release", "spell:ranged:bow", "")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
	p.decide(observeSparseEncounter(t, p, o))
	d = pullAction(t, p, o, "movement_owner")
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "acquire", "task:bow", "return-token")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "task:bow", RemainingMs: 3000}
	o.Players["4"].InCombat = true
	o.Engagement[fallbackGUID(fallbackNPC)] = &actionsv1.EncounterEngagement{VictimGuid: 4}
	self := o.Players["4"]
	back := [][3]float32{{self.X, self.Y, self.Z}, {14, 12, 10}, {12, 12, 10}, {10, 12, 10}, {10, 10, 10}}
	prepareRangedRoute(t, p, o, back)
	d = driveRangedRoute(t, p, o, pullAction(t, p, o, "move_body"), true, false)
	arrival := d.Output["task"].(map[string]any)["arrival"].(map[string]any)
	if arrival["realmArrivalConfirmed"] != false || d.Output["action"].(map[string]any)["mode"] != "release" || math.Abs(float64(self.X-10)) > .05 || math.Abs(float64(self.Y-10)) > .05 {
		t.Fatal("combat return did not retain actual written arrival", d.Output, self)
	}
	if o.Players["4"].PositionRevision != 11 {
		t.Fatal("written progress refreshed raw server floor")
	}
}

func TestRangedPullNewRouteCannotReusePriorGeometryAcrossUnknownOrMalformed(t *testing.T) {
	for _, mode := range []string{"unknown", "missing_points", "partial_points", "over_bound", "bad_point", "wrong_visit", "wrong_raw", "wrong_start", "foreign_request"} {
		t.Run(mode, func(t *testing.T) {
			p, o := outboundRoutedPull(t)
			points := [][3]float32{{10, 10, 10}, {10, 12, 10}, {12, 12, 10}, {14, 12, 10}, {14, 10, 10}}
			prepareRangedRoute(t, p, o, points)
			// A fresh raw correction requires a NEW read/leg, never the previous cache.
			o.Players["4"].PositionRevision++
			d := pullAction(t, p, o, "instance_entry_status")
			rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
			d = pullAction(t, p, o, "plan_route_leg")
			reply := rangedLegReply(o, points)
			outcome := behavior.ActionConfirmed
			switch mode {
			case "unknown":
				outcome = behavior.ActionUnknown
			case "missing_points":
				delete(reply, "plannedPoints")
			case "partial_points":
				reply["pointCount"] = 6
			case "over_bound":
				rows := make([]any, 257)
				for i := range rows {
					rows[i] = map[string]any{"x": 10., "y": 10., "z": 10.}
				}
				reply["plannedPoints"], reply["pointCount"] = rows, 257
			case "bad_point":
				reply["plannedPoints"].([]any)[1].(map[string]any)["x"] = "bad"
			case "wrong_visit":
				reply["visitId"] = "2"
			case "wrong_raw":
				reply["serverPositionRevision"] = "11"
			case "wrong_start":
				reply["start"].(map[string]any)["revision"] = "99"
			case "foreign_request":
				d.Output["actionRequestId"] = "route:foreign:1"
			}
			rangedReadReceipt(t, p, d, reply, outcome)
			for i := 0; i < 2; i++ {
				if i == 1 {
					if _, err := p.host.Reload(context.Background(), rangedRouteSource(t, "local encounter_intent={role='tank'}\n")+"\n-- no stale route", p.host.Status().Revision); err != nil {
						t.Fatal(err)
					}
				}
				out := p.decide(observeSparseEncounter(t, p, o)).Output
				a, _ := out["action"].(map[string]any)
				if a != nil && (a["capability"] != "movement_owner" || a["mode"] != "release") {
					t.Fatal("unusable route revived old geometry or cast", mode, out)
				}
			}
		})
	}
}

func TestRangedPullUnknownCornerWriteKeepsOriginalAcrossReloadAndCancel(t *testing.T) {
	p, o := outboundRoutedPull(t)
	prepareRangedRoute(t, p, o, [][3]float32{{10, 10, 10}, {10, 12, 10}, {12, 12, 10}, {14, 12, 10}, {14, 10, 10}})
	d := pullAction(t, p, o, "move_body")
	settleRangedBody(t, p, d, behavior.ActionUnknown)
	if _, err := p.host.Reload(context.Background(), rangedRouteSource(t, "local encounter_intent={role='tank'}\n"), p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": "bow"})
	for i := 0; i < 3; i++ {
		out := p.decide(observeSparseEncounter(t, p, o)).Output
		if out["action"] != nil || out["task"] == nil {
			t.Fatal("UNKNOWN corner operation replayed or lost original task", fmt.Sprint(out))
		}
	}
}

func TestRangedPullRouteGapRequiresFreshLegAndKnownReplacementStaysTerminal(t *testing.T) {
	for _, mode := range []string{"missing_identity", "visit_changed", "body_changed"} {
		t.Run(mode, func(t *testing.T) {
			p, o := outboundRoutedPull(t)
			prepareRangedRoute(t, p, o, [][3]float32{{10, 10, 10}, {10, 12, 10}, {12, 12, 10}, {14, 12, 10}, {14, 10, 10}})
			switch mode {
			case "missing_identity":
				o.SelfGuid = 0
			case "visit_changed":
				o.VisitId = 2
			case "body_changed":
				o.SessionId = "replacement"
			}
			out := p.decide(observeSparseEncounter(t, p, o)).Output
			a, _ := out["action"].(map[string]any)
			if a != nil && a["capability"] != "movement_owner" {
				t.Fatal("gap/replacement used cached route", out)
			}
			o.SelfGuid, o.VisitId, o.SessionId = 4, 1, fallbackSession
			out = p.decide(observeSparseEncounter(t, p, o)).Output
			a, _ = out["action"].(map[string]any)
			if mode == "missing_identity" {
				if a["capability"] != "instance_entry_status" {
					t.Fatal("same context reused pre-gap corners instead of fresh binding", out)
				}
			} else if a != nil && (a["capability"] != "movement_owner" || a["mode"] != "release") {
				t.Fatal("known replacement resumed the old route", out)
			}
		})
	}
}

func TestRangedPullRetainsAll256ValidatedPlannedPointsAcrossReload(t *testing.T) {
	p, o := outboundRoutedPull(t)
	points := make([][3]float32, 256)
	for i := range points {
		d := float32(i) * 8 / 255
		switch {
		case d <= 2:
			points[i] = [3]float32{10, 10 + d, 10}
		case d <= 6:
			points[i] = [3]float32{10 + d - 2, 12, 10}
		default:
			points[i] = [3]float32{14, 12 - (d - 6), 10}
		}
	}
	prepareRangedRoute(t, p, o, points)
	if _, err := p.host.Reload(context.Background(), rangedRouteSource(t, "local encounter_intent={role='tank'}\n"), p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	d := pullAction(t, p, o, "move_body")
	route := d.Output["task"].(map[string]any)["route"].(map[string]any)
	if route["pointCount"] != float64(256) {
		t.Fatal("full existing-bound path was truncated", route)
	}
	state, err := p.host.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	task := state.Checkpoint["data"].(map[string]any)["tasks"].(map[string]any)["data"].(map[string]any)["current"].(map[string]any)
	leg := task["route"].(map[string]any)["leg"].(map[string]any)
	if len(leg["plannedPoints"].([]any)) != 256 {
		t.Fatal("checkpoint lost actual corners")
	}
}

// A step can land the body on a later corner of its route than the one it
// aimed at (live: a straight backpedal reached the anchor, the route's last
// corner). Corners behind an actually reached corner are passed; the walk must
// continue from there, never turn back to them.
func TestRangedPullReachingALaterCornerPassesTheCornersBeforeIt(t *testing.T) {
	p, o := outboundRoutedPull(t)
	outbound := [][3]float32{{10, 10, 10}, {10, 12, 10}, {12, 12, 10}, {14, 12, 10}, {14, 10, 10}}
	prepareRangedRoute(t, p, o, outbound)
	d := pullAction(t, p, o, "move_body")
	advanceRangedPose(t, o, d, false)
	self := o.Players["4"]
	self.X, self.Y = 14, 12 // the fourth corner, two corners further on
	settleRangedBody(t, p, d, behavior.ActionSettledUnverified)
	for tick := 0; tick < 5; tick++ {
		d = p.decide(observeSparseEncounter(t, p, o))
		a, _ := d.Output["action"].(map[string]any)
		if a == nil {
			continue
		}
		if a["capability"] != "move_body" {
			t.Fatalf("want a step on along the route: %+v", d.Output)
		}
		heading := float64(self.Orientation) + a["bearingRadians"].(float64)
		for heading > math.Pi {
			heading -= 2 * math.Pi
		}
		for heading < -math.Pi {
			heading += 2 * math.Pi
		}
		// On to (14, 10): due south. Back to (10, 12) would be due west.
		if math.Abs(heading+math.Pi/2) > .05 {
			t.Fatalf("turned back to a passed corner: heading %.2f", heading)
		}
		return
	}
	t.Fatal("no step after reaching a later corner", d.Output)
}

func settleRangedBodyPhase(t *testing.T, p *fallbackPolicyTest, d behavior.Decision, phase string) {
	t.Helper()
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	a := d.Output["action"].(map[string]any)
	_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionSettledUnverified,
		Payload: map[string]any{"capability": "move_body", "policy_request_id": d.Output["actionRequestId"], "self_guid": "4", "visit_id": "1",
			"sequence_id": a["sequenceId"], "phase": phase, "transport_written": true, "effect_observed": false}}})
	if err != nil {
		t.Fatal(err)
	}
}

// The module ends a step early when the body, lease or authoritative position
// changes mid-step. That step is over: the observed pose decides its progress,
// and the walk goes on. Live, such a step stayed pending and the tank stood
// 14 yd from its anchor for minutes.
func TestRangedPullStepEndedEarlyIsSettledByObservedProgress(t *testing.T) {
	p, o := outboundRoutedPull(t)
	prepareRangedRoute(t, p, o, straightRangedRoute(o, 40)) // longer than one held key press
	d := pullAction(t, p, o, "move_body")
	advanceRangedPose(t, o, d, false)
	settleRangedBodyPhase(t, p, d, "body_or_authoritative_position_changed")
	for tick := 0; tick < 6; tick++ {
		d = p.decide(observeSparseEncounter(t, p, o))
		if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "move_body" {
			return
		}
	}
	t.Fatal("the walk never continued after a step that ended early", d.Output)
}

// One that made no progress ends the pull with its reason, never waits.
func TestRangedPullStepEndedEarlyWithoutProgressEndsThePull(t *testing.T) {
	p, o := outboundRoutedPull(t)
	prepareRangedRoute(t, p, o, straightRangedRoute(o, 14))
	d := pullAction(t, p, o, "move_body")
	self := o.Players["4"]
	self.PositionEstimated, self.WrittenPositionRevision = true, rangedClientRevision(o)+2 // a newer written pose, same place
	settleRangedBodyPhase(t, p, d, "body_or_authoritative_position_changed")
	for tick := 0; tick < 6; tick++ {
		d = p.decide(observeSparseEncounter(t, p, o))
		if task, _ := d.Output["task"].(map[string]any); task != nil && task["reason"] == "route_step_no_progress" {
			return
		}
	}
	t.Fatal("a step that ended early without progress left the pull waiting", d.Output)
}
