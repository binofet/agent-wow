package world

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// TravelTo appends a bounded diagnostic from its internal retry ladder.
// Those replans and sidesteps all belong to one Lua action.
const refusedOrigin = "client navmesh planner: find navigation path: start: sample is outside ground polygon; stall_recovery: " +
	"replan(after exploration_navigation_unavailable)=exploration_navigation_unavailable > " +
	"replan(after exploration_navigation_unavailable)=exploration_navigation_unavailable > " +
	"replan(after exploration_navigation_unavailable)=exploration_navigation_unavailable > " +
	"sidestep_left(after exploration_navigation_unavailable)=exploration_navigation_unavailable > replan(after sidestep)=exp"

func TestTravelOriginRefusals(t *testing.T) {
	for _, mode := range []string{"jump", "reload", "landed after delay", "refused jump", "unknown jump", "unbound landing", "counter only",
		"unreachable", "wrong receipt", "landing hazard", "owner interruption", "interrupted by defense", "unstable",
		"wrong request", "wrong revision", "foreign body", "foreign session", "fresh owner", "wrong result", "wrong start", "destination", "written", "unknown", "uncertain", "moved", "replaced", "motion", "combat", "hazard"} {
		t.Run(mode, func(t *testing.T) { travelOriginRun(t, mode) })
	}
}

func travelOriginRun(t *testing.T, mode string) {
	// The normal ladder is due at the second return. No clock reset or
	// synthetic origin failure on the successful route reads.
	src := strings.Replace(rangedRouteSource(t, ""), "local function decide(frame)", "local originMS=0\nlocal function decide(frame)\noriginMS=originMS+1900; frame.clock.monotonicMs=frame.clock.monotonicMs+originMS", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	self, peer := o.Players["4"], o.Players["3"]
	peer.X, peer.Y = 10, 16
	self.CombatKnown, peer.CombatKnown = true, true
	o.HostRequested = proto.Bool(true)
	o.Navigation.Independent, o.Navigation.OwnerGuid = true, 0
	o.Interaction = &actionsv1.InteractionObservation{}
	o.Recovery = &actionsv1.RecoveryState{}
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.X = 117
	for i := 1; i < 4; i++ {
		b := proto.Clone(npc).(*actionsv1.EncounterCreature)
		b.Guid += uint64(i)
		b.X += float32(26 * i)
		o.Targets[fallbackGUID(b.Guid)] = b
	}
	observe := func() string {
		t.Helper()
		o.WorldObservationRevision++
		b, err := (protojson.MarshalOptions{EmitUnpopulated: true}).Marshal(o)
		if err != nil {
			t.Fatal(err)
		}
		var v map[string]any
		if err = json.Unmarshal(b, &v); err != nil {
			t.Fatal(err)
		}
		n, err := host.Enqueue(behavior.Event{Kind: "encounter_observation", Value: v})
		if err != nil {
			t.Fatal(err)
		}
		return fallbackGUID(n)
	}
	p.decide(observe())
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "ori", "spellId": 3018, "areaYards": 20, "maxAdvances": 8, "settleMs": 0, "markIcon": 0})
	travels, jumps := 0, 0
	hold := mode == "unknown jump" || mode == "unbound landing" || mode == "counter only" ||
		mode == "unreachable" || mode == "wrong receipt" || mode == "landing hazard" || mode == "owner interruption" || mode == "interrupted by defense" || mode == "unstable"
	want := hold || mode == "jump" || mode == "reload" || mode == "landed after delay" || mode == "refused jump"
	after, reads := 0, 0
	var steps []string
	for tick := 1; tick <= 55; tick++ {
		if jumps > 0 {
			after++
			if mode == "unstable" {
				self.Y = 15 + float32(after%2)
				o.Navigation.BodyMovement.Y = self.Y
			}
			if mode == "landed after delay" && after == 6 {
				self.Y += 5
				self.PositionEstimated = true
				self.WrittenPositionRevision = 12
			}
		}
		d := p.decide(observe())
		task, _ := d.Output["task"].(map[string]any)
		a, _ := d.Output["action"].(map[string]any)
		act, _ := a["capability"].(string)
		if act == "" {
			act, _ = task["phase"].(string)
		}
		steps = append(steps, act)
		status := rangedStatusReply(o)
		status["moving"], status["traveling"], status["motionUnconfirmed"] = false, false, false
		status["position"].(map[string]any)["estimated"] = self.PositionEstimated
		if o.Interaction.Owner != "" {
			status["interactionOwner"], status["interactionLeaseRemainingMs"] = "exploration", "24000"
		}
		var reserved uint64
		settle := func(outcome behavior.ActionOutcome, payload map[string]any) {
			t.Helper()
			id := reserved
			if id == 0 {
				id, err = host.ReserveAction(d)
			}
			if err != nil {
				t.Fatal(err)
			}
			payload["capability"] = a["capability"]
			if payload["policy_request_id"] == nil {
				payload["policy_request_id"] = d.Output["actionRequestId"]
			}
			if _, err = host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: outcome, Payload: payload}}); err != nil {
				t.Fatal(err)
			}
		}
		if jumps > 0 && (act == "instance_entry_status" || act == "plan_route_leg" || act == "travel_to") {
			if hold || mode == "landed after delay" && after < 7 {
				t.Fatal("continued without verified support", steps)
			}
			if act == "plan_route_leg" {
				if mode != "refused jump" {
					pl := planOf(t, d.Output)
					anchor := pl["anchor"].(map[string]any)
					if anchor["y"] != float64(self.Y) || pl["advances"] != float64(0) {
						t.Fatal("wrong anchor or unearned advance", anchor, pl["advances"])
					}
				}
				reads++
			}
		}
		switch act {
		case "instance_entry_status":
			rangedReadReceipt(t, p, d, status, behavior.ActionConfirmed)
		case "acquire_idle_interaction":
			status["interactionOwner"], status["interactionLeaseRemainingMs"] = "exploration", "30000"
			o.Interaction.Owner, o.Interaction.Token = "exploration", "ours"
			rangedReadReceipt(t, p, d, map[string]any{"token": "ours", "state": status}, behavior.ActionConfirmed)
		case "release_interaction":
			o.Interaction = &actionsv1.InteractionObservation{}
			settle(behavior.ActionConfirmed, map[string]any{"phase": "interaction_released", "transport_written": false})
		case "plan_route_leg":
			goal := float32(a["x"].(float64))
			points := straightRangedRoute(o, goal)
			if delta := float32(a["y"].(float64)) - self.Y; delta != 0 {
				if len(points) < 8 {
					points = make([][3]float32, 8)
				}
				for i := range points {
					f := float32(i) / float32(len(points)-1)
					points[i] = [3]float32{self.X + (goal-self.X)*f, self.Y + delta*f, self.Z}
				}
			}
			rangedReadReceipt(t, p, d, rangedLegReply(o, points), behavior.ActionConfirmed)
		case "travel_to":
			travels++
			if travels > 2 {
				if want && mode != "refused jump" && a["y"].(float64) == 10 && a["x"].(float64) == 10 {
					t.Fatal("returned to refused origin", steps)
				}
				if want && (jumps == 0 || reads == 0) {
					t.Fatal("repeated travel after two refusals", steps)
				}
				return
			}
			status["navAvailable"], status["reason"], status["navReason"] = false, "exploration_navigation_unavailable", refusedOrigin
			payload := map[string]any{"phase": "travel_to_returned", "transport_written": false, "effect_observed": false, "result": status}
			out := behavior.ActionSettledUnverified
			if travels == 2 {
				reserved, err = host.ReserveAction(d)
				if err != nil {
					t.Fatal(err)
				}
				switch mode {
				case "wrong request":
					payload["policy_request_id"] = "other"
				case "wrong revision":
					status["position"].(map[string]any)["revision"] = "101"
				case "foreign body":
					status["selfGuid"] = "3"
				case "foreign session":
					status["sessionId"] = "other"
				case "fresh owner":
					o.Navigation.FollowRevision++
					observe()
					o.Navigation.FollowRevision--
				case "wrong result":
					status["reason"] = "exploration_idle_scope_unavailable"
				case "wrong start":
					status["position"].(map[string]any)["x"] = 11
				case "destination":
					status["navReason"] = strings.Replace(refusedOrigin, "start:", "destination:", 1)
				case "written":
					payload["transport_written"] = true
				case "unknown":
					out = behavior.ActionUnknown
				case "uncertain":
					status["motionUnconfirmed"] = true
				case "moved":
					self.PositionRevision++
					observe()
				case "replaced":
					o.Party.Group.GroupGuid++
					observe()
					o.Party.Group.GroupGuid--
				case "motion":
					self.Moving = true
					observe()
					self.Moving = false
				case "combat":
					peer.InCombat = true
					observe()
					peer.InCombat = false
				case "hazard":
					addFallbackTarget(o, 999, 0, 1000)
					v := o.Targets["999"]
					v.X, v.Y, v.Z = 10, 34, 10
					v.FactionTemplateHostileToSelf = proto.Bool(true)
					v.Attackable = false
				}
			}
			settle(out, payload)
			if mode == "reload" && travels == 1 {
				if _, err = host.Reload(context.Background(), src+"\n-- restore", host.Status().Revision); err != nil {
					t.Fatal(err)
				}
			}
		case "move_body":
			if a["jump"] != true {
				t.Fatalf("unexpected body input %v", steps)
			}
			jumps++
			if !want || travels != 2 || jumps != 1 {
				t.Fatal("unsafe recovery", travels, jumps, steps)
			}
			if mode == "refused jump" {
				settle(behavior.ActionFailed, map[string]any{"phase": "local_physics_refused", "transport_written": false})
				continue
			}
			if mode == "unknown jump" {
				settle(behavior.ActionUnknown, map[string]any{"phase": "transport_unconfirmed_no_retry"})
				continue
			}
			seq := a["sequenceId"]
			if mode == "wrong receipt" {
				seq = "1"
			}
			settle(behavior.ActionSettledUnverified, map[string]any{"phase": "body_input_written", "effect_observed": false, "transport_written": true, "self_guid": "4", "visit_id": "1", "sequence_id": seq})
			self.Y += 5
			self.PositionEstimated = true
			self.WrittenPositionRevision = 12
			o.Navigation.BodyMovement = &actionsv1.BodyMovementState{VisitId: o.VisitId, Phase: "body_input_written", TransportWritten: true, PositionEstimated: true, X: self.X, Y: self.Y, Z: self.Z}
			if _, err = fmt.Sscan(a["sequenceId"].(string), &o.Navigation.BodyMovement.SequenceId); err != nil {
				t.Fatal(err)
			}
			if mode == "unbound landing" {
				o.Navigation.BodyMovement.SequenceId++
			}
			switch mode {
			case "unreachable":
				self.Y += 12
				o.Navigation.BodyMovement.Y = self.Y
			case "landing hazard":
				addFallbackTarget(o, 999, 0, 1000)
				v := o.Targets["999"]
				v.X, v.Y, v.Z = 10, 30, 10
				v.FactionTemplateHostileToSelf = proto.Bool(true)
				v.Attackable = false
			case "owner interruption":
				o.Navigation.MovementOwner.Active = true
				observe()
				o.Navigation.MovementOwner.Active = false
			case "interrupted by defense":
				peer.InCombat = true
				observe()
				peer.InCombat = false
			}
			if mode == "counter only" {
				o.Navigation.BodyMovement = nil
			}
			if mode == "landed after delay" {
				self.Y -= 5
				self.PositionEstimated = false
				self.WrittenPositionRevision = 0
			}
		}
	}
	if travels < 2 || want && (jumps != 1 || !hold && travels < 3) {
		t.Fatal("missing bounded recovery", travels, jumps, steps)
	}
}
