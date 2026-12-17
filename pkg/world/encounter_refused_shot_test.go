package world

import (
	"fmt"
	"math"
	"strings"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// Khadgar, DMW 16 Dec 11:20: a treant's shot was refused by the server from
// one firing point after another (pull_cast_without_observed_go, five times),
// each walk out and back costing time between pulls. After a target's second
// refused shot the plan body pulls it instead of trying more firing points.
func TestClearAreaBodyPullsATargetAfterTwoRefusedShots(t *testing.T) {
	p, o := newRangedRoutePolicy(t, "local encounter_intent={role='tank'}\n"), leaderPlanObservation()
	self := o.Players["4"]
	self.ClassKnown, self.ClassId = true, 1
	self.PositionRevision = 11
	self.GroundRunSpeed = proto.Float32(7)
	o.Navigation.BodyMovementSupported, o.Navigation.CreatureClearancesSupported = true, true
	o.Spells["3018"] = &actionsv1.EncounterSpell{Known: true, Ready: true, Available: true, MetadataKnown: true}
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.Entry = 4242
	npc.X, npc.Y, npc.Z = 50, 10, 10
	o.Players["3"].X = 12
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "clear1", "markIcon": 0, "spellId": 3018, "settleMs": 0})
	shots := 0
	var plan map[string]any
	var trace []string
	for i := 0; i < 400; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		task, _ := d.Output["task"].(map[string]any)
		if pl, _ := task["plan"].(map[string]any); pl != nil {
			plan = pl
		}
		if planHistoryHas(plan, "boss_step_started", "no_firing_point_worked") {
			break
		}
		a, _ := d.Output["action"].(map[string]any)
		if a == nil {
			continue
		}
		trace = append(trace, fmt.Sprint(a["capability"], ":", a["mode"]))
		switch a["capability"] {
		case "ground_layers":
			settleSurvey(t, p, d, anchorFloor)
		case "line_of_sight":
			settleSight(t, p, d, allClear)
		case "instance_entry_status":
			rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
		case "plan_route_leg":
			from, to := [3]float32{self.X, self.Y, self.Z}, [3]float32{float32(a["x"].(float64)), float32(a["y"].(float64)), float32(a["z"].(float64))}
			n := int(math.Hypot(float64(to[0]-from[0]), float64(to[1]-from[1]))/1.5) + 1
			pts := [][3]float32{from}
			for k := 1; k <= n; k++ {
				f := float32(k) / float32(n)
				pts = append(pts, [3]float32{from[0] + (to[0]-from[0])*f, from[1] + (to[1]-from[1])*f, from[2] + (to[2]-from[2])*f})
			}
			rangedReadReceipt(t, p, d, rangedLegReply(o, pts), behavior.ActionConfirmed)
		case "move_body":
			// A backpedal step moves at the run-back rate and keeps facing.
			speed, angle := 7.0, float64(self.Orientation)+a["bearingRadians"].(float64)
			if a["landing"] == "backpedal" {
				speed = 4.5
			} else {
				self.Orientation = float32(angle)
			}
			dist := speed * a["durationMs"].(float64) / 1000
			self.X, self.Y = self.X+float32(math.Cos(angle)*dist), self.Y+float32(math.Sin(angle)*dist)
			self.PositionEstimated = true
			self.WrittenPositionRevision = rangedClientRevision(o) + 2
			settleRangedBody(t, p, d, behavior.ActionSettledUnverified)
		case "send_party_message", "set_raid_mark":
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		case "cast_spell":
			shots++
			id, err := p.host.ReserveAction(d)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionFailed,
				Payload: map[string]any{"capability": "cast_spell", "policy_request_id": d.Output["actionRequestId"], "spell_id": 3018, "phase": "server_rejected_no_replay",
					"target_guid": fallbackGUID(fallbackNPC), "server_cast_go": false, "transport_written": true, "effect_observed": false,
					"server_failure_known": true, "server_failure": 47}}}); err != nil {
				t.Fatal(err)
			}
		case "movement_owner":
			mode, _ := a["mode"].(string)
			owner, _ := a["owner"].(string)
			tok := ""
			if mode == "acquire" {
				tok = "tok"
			}
			settleWaitOwnership(t, p, d, behavior.ActionConfirmed, mode, owner, tok)
			if mode == "acquire" {
				o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: owner, RemainingMs: 3000}
			} else {
				o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
			}
		default:
			id, err := p.host.ReserveAction(d)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id,
				Outcome: behavior.ActionFailed, Payload: map[string]any{"capability": a["capability"], "policy_request_id": d.Output["actionRequestId"], "error": "test_refused"}}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !planHistoryHas(plan, "boss_step_started", "no_firing_point_worked") || !planHistoryHas(plan, "firing_points_abandoned", "") || shots != 2 {
		t.Fatalf("want a body pull after exactly two refused shots, got %d shots; actions %v; history %+v", shots, trace, plan["history"])
	}
	// The server's failure code is kept for reading the cause (47: line of sight).
	if !strings.Contains(fmt.Sprint(plan["history"]), "serverFailure:47") {
		t.Fatalf("want the server failure code in the plan history: %+v", plan["history"])
	}
}
