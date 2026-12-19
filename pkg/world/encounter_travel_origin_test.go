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
		"body refusal wrong sequence", "ambiguous refusal", "transport uncertain", "admission refusal",
		"RPC refusal", "RPC mismatched", "RPC unexpected", "RPC uncertain", "RPC observed",
		"replaced refusal", "replaced admission", "bridge timeout", "bridge down", "missing origin", "other visit", "other jump",
		"active knockback", "falling", "wrong direction", "old written revision", "stopped then moving", "written changed", "raw landing",
		"vertical settle", "watchdog", "defense cancellation", "fall before travel", "knockback before travel", "preempting lease",
		"wrong request", "wrong revision", "foreign body", "foreign session", "fresh owner", "wrong result", "wrong start", "destination", "written", "unknown", "uncertain", "moved", "replaced", "motion", "combat", "hazard"} {
		t.Run(mode, func(t *testing.T) { travelOriginRun(t, mode) })
	}
}

func travelOriginRun(t *testing.T, mode string) {
	// The normal ladder is due at the second return. No clock reset or
	// synthetic origin failure on the successful route reads.
	src := strings.Replace(rangedRouteSource(t, ""), "local function decide(frame)", "local originMS=0\nlocal function decide(frame)\noriginMS=originMS+1900; frame.clock.monotonicMs=frame.clock.monotonicMs+originMS", 1)
	if mode == "jump" {
		// The original start is still in reached history. Ask the real
		// retreat selector after landing, even before the next patrol.
		hook := "plan.originAwait=nil\n    return true"
		if !strings.Contains(src, hook) {
			t.Fatal("missing landing hook")
		}
		src = strings.Replace(src, hook, `if patrol_safe_anchor(plan,o,60) or not advance_blocked(plan,a.from) or
           advance_blocked(plan,p) then error("reselected the rejected origin or blocked new ground") end
        local limit=M.plan_tuning.max_known_anchors
        for i=1,limit do M.reject_origin(plan,{x=p.x+i,y=p.y,z=p.z}) end
        if #plan.rejectedOrigins~=limit or patrol_safe_anchor(plan,o,60) or
           not advance_blocked(plan,a.from) or not advance_blocked(plan,{x=p.x+limit,y=p.y,z=p.z}) or
           advance_blocked(plan,{x=p.x+1,y=p.y,z=p.z}) then error("rejection history rolled incorrectly") end
        `+hook, 1)
	}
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
	hold := strings.HasPrefix(mode, "replaced ") || mode == "unknown jump" || mode == "unbound landing" || mode == "counter only" ||
		mode == "unreachable" || mode == "wrong receipt" || mode == "landing hazard" || mode == "owner interruption" || mode == "unstable" ||
		mode == "body refusal wrong sequence" || mode == "ambiguous refusal" || mode == "transport uncertain" ||
		strings.HasPrefix(mode, "RPC ") && mode != "RPC refusal" || mode == "other visit" || mode == "other jump" || mode == "active knockback" || mode == "falling" || mode == "wrong direction" || mode == "old written revision"
	refused := mode == "missing origin" || strings.HasPrefix(mode, "bridge ") || mode == "refused jump" || mode == "admission refusal" || mode == "RPC refusal"
	want := hold || refused || mode == "jump" || mode == "reload" || mode == "landed after delay" || mode == "interrupted by defense" ||
		mode == "stopped then moving" || mode == "written changed" || mode == "raw landing" || mode == "vertical settle" || mode == "watchdog" || mode == "defense cancellation" || mode == "preempting lease"
	after, reads := 0, 0
	var steps []string
	for tick := 1; tick <= 55; tick++ {
		if jumps > 0 {
			after++
			switch mode {
			case "stopped then moving":
				if after == 2 {
					self.Moving = true
					observe()
					self.Moving = false
				}
			case "written changed":
				if after == 2 {
					self.WrittenPositionRevision++
				}
			case "defense cancellation":
				peer.InCombat = after == 1
			case "preempting lease":
				if after == 1 {
					o.Interaction.Owner = "trade"
				} else {
					o.Interaction.Owner = ""
				}
			case "watchdog":
				if after == 18 {
					if _, err = host.Reload(context.Background(), src+"\n-- delayed", host.Status().Revision); err != nil {
						t.Fatal(err)
					}
					o.Navigation.BodyMovement.PositionEstimated = true
				}
			}
			if mode == "unstable" {
				self.Y = 15 + float32(after%2)
				o.Navigation.BodyMovement.Y = self.Y
			}
			if mode == "landed after delay" && after == 6 {
				self.Y += 5
				self.PositionEstimated = true
				self.WrittenPositionRevision = 122
			}
		}
		d := p.decide(observe())
		if jumps > 0 && (mode == "stopped then moving" || mode == "written changed") && after == 2 {
			if pl := planOf(t, d.Output); pl["anchor"].(map[string]any)["y"] != float64(10) {
				t.Fatal("reused stale observation")
			}
		}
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
			if hold || mode == "landed after delay" && after < 7 || mode == "watchdog" && after < 20 || (mode == "stopped then moving" || mode == "written changed") && after < 4 {
				t.Fatal("continued without verified support", steps)
			}
			if act == "plan_route_leg" {
				if !refused {
					pl := planOf(t, d.Output)
					anchor := pl["anchor"].(map[string]any)
					if anchor["y"] != float64(self.Y) || anchor["z"] != float64(self.Z) || pl["advances"] != float64(0) {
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
				if want && !refused && a["y"].(float64) == 10 && a["x"].(float64) == 10 {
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
				case "fall before travel", "knockback before travel":
					o.SelfMovementHealth = &actionsv1.SelfMovementHealth{Known: true, OwnFlagsKnown: true, OwnFalling: mode == "fall before travel", KnockbackUnlanded: mode == "knockback before travel"}
					observe()
					o.SelfMovementHealth = nil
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
			if refused || strings.HasPrefix(mode, "replaced ") || strings.HasPrefix(mode, "RPC ") || mode == "body refusal wrong sequence" || mode == "ambiguous refusal" || mode == "transport uncertain" {
				pay := map[string]any{"phase": "local_physics_refused", "self_guid": "4", "visit_id": "1", "sequence_id": a["sequenceId"], "effect_observed": false, "transport_written": false}
				switch mode {
				case "RPC refusal", "RPC mismatched", "RPC unexpected", "RPC uncertain", "RPC observed":
					pay["phase"], pay["grpc_status"] = "admission_rejected", "FailedPrecondition"
					switch mode {
					case "RPC mismatched":
						pay["sequence_id"] = "99"
					case "RPC unexpected":
						pay["grpc_status"] = "DeadlineExceeded"
					case "RPC uncertain":
						pay["transport_outcome_unknown"] = true
					case "RPC observed":
						pay["effect_observed"] = true
					}
				case "body refusal wrong sequence":
					pay["sequence_id"] = "12345"
				case "ambiguous refusal":
					pay["correlation_ambiguous"] = true
				case "transport uncertain":
					pay["transport_outcome_unknown"] = true
				case "bridge timeout", "bridge down":
					pay["phase"] = "policy_spell_bridge_unavailable"
					if mode == "bridge timeout" {
						pay["grpc_status"] = "DeadlineExceeded"
					}
				case "missing origin":
					pay["phase"] = "missing_action_origin"
				case "admission refusal", "replaced admission":
					pay = map[string]any{"admissionRejected": true, "transport_written": false, "admissionPhase": "reservation"}
				}
				if strings.HasPrefix(mode, "replaced ") {
					reserved, err = host.ReserveAction(d)
					if err != nil {
						t.Fatal(err)
					}
					o.Navigation.MovementOwner.Active = true
					observe()
					o.Navigation.MovementOwner.Active = false
				}
				settle(behavior.ActionNotDispatched, pay)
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
			phase := "body_input_written"
			if mode == "vertical settle" {
				phase = "body_settled_written"
			}
			settle(behavior.ActionSettledUnverified, map[string]any{"phase": phase, "effect_observed": false, "transport_written": true, "self_guid": "4", "visit_id": "1", "sequence_id": seq})
			if mode == "vertical settle" {
				self.Z -= .125
			} else if mode == "wrong direction" {
				self.Y -= 5
			} else {
				self.Y += 5
			}
			self.PositionEstimated = true
			self.WrittenPositionRevision = 122
			o.Navigation.BodyMovement = &actionsv1.BodyMovementState{VisitId: o.VisitId, Phase: phase, TransportWritten: true, PositionEstimated: true, X: self.X, Y: self.Y, Z: self.Z}
			if _, err = fmt.Sscan(a["sequenceId"].(string), &o.Navigation.BodyMovement.SequenceId); err != nil {
				t.Fatal(err)
			}
			if mode == "unbound landing" {
				o.Navigation.BodyMovement.SequenceId++
			}
			switch mode {
			case "raw landing":
				self.PositionEstimated = false
				self.WrittenPositionRevision = 0
				self.PositionRevision++
			case "old written revision":
				self.WrittenPositionRevision = 12
			case "active knockback", "falling":
				o.SelfMovementHealth = &actionsv1.SelfMovementHealth{Known: true, OwnFlagsKnown: true, OwnFalling: mode == "falling", KnockbackUnlanded: mode == "active knockback"}
			case "other visit":
				o.VisitId++
				observe()
				o.VisitId--
			case "other jump":
				o.Navigation.BodyMovement.SequenceId++
			case "watchdog":
				o.Navigation.BodyMovement.PositionEstimated = false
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
