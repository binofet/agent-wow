package world

import (
	"context"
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
	_, _, plan, shots, trace := refusedShots(t, 47, nil)
	if !planHistoryHas(plan, "boss_step_started", "no_firing_point_worked") || !planHistoryHas(plan, "firing_points_abandoned", "") || shots != 2 {
		t.Fatalf("want a body pull after exactly two refused shots, got %d shots; actions %v; history %+v", shots, trace, plan["history"])
	}
	// The server's failure code is kept for reading the cause (47: line of sight).
	if !strings.Contains(fmt.Sprint(plan["history"]), "serverFailure:47") {
		t.Fatalf("want the server failure code in the plan history: %+v", plan["history"])
	}
}

// R3 received repeated exact NO_AMMO results on different targets and
// geometry. A second walk to another firing point cannot supply ammunition.
func TestClearAreaNoAmmoStopsChangingFiringPoints(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change map[string]any
		shots  int
	}{
		{"confirmed", nil, 1},
		{"unknown failure", map[string]any{"server_failure_known": false}, 2},
		{"other target", map[string]any{"target_guid": "123"}, 2},
		{"unwritten", map[string]any{"transport_written": false}, 2},
		{"ambiguous", map[string]any{"correlation_ambiguous": true}, 2},
		{"uncertain", map[string]any{"transport_outcome_unknown": true}, 2},
		{"other phase", map[string]any{"phase": "outcome_unconfirmed_no_retry"}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, plan, shots, trace := refusedShots(t, 75, tc.change)
			alert, _ := plan["supplyAlert"].(map[string]any)
			if (alert != nil) != (tc.shots == 1) || alert != nil && (alert["reason"] != "NO_AMMO" || alert["serverFailure"] != float64(75) || alert["targetGuid"] != fallbackGUID(fallbackNPC) || alert["actionId"] == nil || alert["spellId"] != float64(3018)) {
				t.Fatalf("wrong supply alert: %v", alert)
			}
			if shots != tc.shots || !planHistoryHas(plan, "boss_step_started", "no_firing_point_worked") ||
				planHistoryHas(plan, "pull_ammunition_unavailable", "") != (tc.shots == 1) {
				t.Fatalf("got %d shots, want %d before normal fallback. trace %v history %v", shots, tc.shots, trace, plan["history"])
			}
		})
	}
}

func refusedShots(t *testing.T, code int, change map[string]any) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse, map[string]any, int, []string) {
	t.Helper()
	return rejectedDuringReturn(t, code, change, "")
}
func rejectedDuringReturn(t *testing.T, code int, change map[string]any, scenario string) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse, map[string]any, int, []string) {
	t.Helper()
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
	if code == 75 {
		if _, err := p.host.Enqueue(behavior.Event{Kind: "inventory_observation", Value: map[string]any{"sessionId": o.SessionId, "selfGuid": "4", "worldVisitRevision": fallbackGUID(o.VisitId), "ammoKnown": true, "ammoEntry": 0, "ammoRevision": "2"}}); err != nil {
			t.Fatal(err)
		}
	}
	shots := 0
	var plan map[string]any
	var trace []string
	for i := 0; i < 400; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		task, _ := d.Output["task"].(map[string]any)
		if pl, _ := task["plan"].(map[string]any); pl != nil {
			plan = pl
		}
		if scenario != "" && scenario != "resupplied" && shots > 0 && task["kind"] != "ranged_pull" {
			a, _ := d.Output["action"].(map[string]any)
			if a["capability"] == "send_party_message" && (scenario == "leader" || scenario == "unknown" || scenario == "new group" || scenario == "gone and replaced" || strings.HasPrefix(fmt.Sprint(a["body"]), "pull|")) {
				t.Fatalf("stale signal %v", a["body"])
			}
			break
		}
		if planHistoryHas(plan, "boss_step_started", "no_firing_point_worked") {
			if a, _ := d.Output["action"].(map[string]any); a["capability"] == "send_party_message" {
				settleSignal(t, p, d, behavior.ActionSettledUnverified)
			}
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
			payload := map[string]any{"capability": "cast_spell", "policy_request_id": d.Output["actionRequestId"], "spell_id": 3018, "phase": "server_rejected_no_replay",
				"target_guid": fallbackGUID(fallbackNPC), "server_cast_go": false, "transport_written": true, "effect_observed": false,
				"correlation_ambiguous": false, "transport_outcome_unknown": false, "server_failure_known": true, "server_failure": code}
			for k, v := range change {
				payload[k] = v
			}
			if _, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionFailed, Payload: payload}}); err != nil {
				t.Fatal(err)
			}
			if shots == 1 {
				if scenario != "" && self.X == 10 && self.Y == 10 {
					t.Fatal("shot did not move off anchor")
				}
				peer := o.Players["3"]
				switch scenario {
				case "resupplied":
					if _, err := p.host.Enqueue(behavior.Event{Kind: "inventory_observation", Value: map[string]any{"sessionId": o.SessionId, "selfGuid": "4", "worldVisitRevision": fallbackGUID(o.VisitId), "ammoKnown": true, "ammoEntry": 11285, "ammoRevision": "3"}}); err != nil {
						t.Fatal(err)
					}
				case "gone and replaced":
					npc.Attackable = false
					o.Party.Group.GroupGuid++
				case "new group":
					o.Party.Group.GroupGuid++
				case "leader":
					o.Party.Group.LeaderGuid = 3
				case "unknown":
					o.Party.Group.Known = false
				case "missing":
					delete(o.Players, "3")
				case "away":
					peer.X = 300
				case "offline":
					for _, m := range o.Party.Group.Members {
						if m.Guid == 3 {
							m.Online = false
						}
					}
				case "dead off map":
					peer.Alive = proto.Bool(false)
					peer.Health = 0
					peer.MapId = proto.Uint32(1)
				}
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

	return p, o, plan, shots, trace
}

func TestClearAreaNoAmmoAcrossTargets(t *testing.T) {
	for _, c := range []string{"unchanged", "empty", "reselected", "stale", "other body", "other visit", "expired", "stocked", "wrong ammo", "ineligible"} {
		t.Run(c, func(t *testing.T) {
			p, o, plan, _, _ := refusedShots(t, 75, nil)
			src := rangedRouteSource(t, "local encounter_intent={role='tank'}\n")
			if c == "expired" {
				src = strings.Replace(src, "ammo_recheck_ms=120000", "ammo_recheck_ms=0", 1)
			}
			if _, err := p.host.Reload(context.Background(), src+"\n-- same run", p.host.Status().Revision); err != nil {
				t.Fatal(err)
			}
			if c != "unchanged" && c != "expired" {
				v := map[string]any{"sessionId": o.SessionId, "selfGuid": "4", "worldVisitRevision": fallbackGUID(o.VisitId), "ammoKnown": true, "ammoEntry": 11285, "ammoRevision": "3"}
				switch c {
				case "stocked", "wrong ammo", "ineligible":
					entry := 11285
					if c == "wrong ammo" {
						entry++
					}
					v["inventoryKnown"] = true
					v["inventoryRevision"] = "6"
					v["items"] = []any{map[string]any{"metadataKnown": true, "ammoSelectEligible": c != "ineligible", "item": map[string]any{"entry": entry, "itemGuid": "919", "stackCount": 20}}}
				case "empty":
					v["ammoEntry"] = 0
				case "stale":
					v["ammoRevision"] = "2"
				case "other body":
					v["selfGuid"] = "3"
				case "other visit":
					v["worldVisitRevision"] = fallbackGUID(o.VisitId + 1)
				}
				if _, err := p.host.Enqueue(behavior.Event{Kind: "inventory_observation", Value: v}); err != nil {
					t.Fatal(err)
				}
			}
			first := o.Targets[fallbackGUID(fallbackNPC)]
			second := proto.Clone(first).(*actionsv1.EncounterCreature)
			second.Guid++
			second.X = 30
			second.Entry = 4243
			o.Targets[fallbackGUID(second.Guid)] = second
			first.Alive = proto.Bool(false)
			sub, _ := plan["boss"].(map[string]any)
			if id, _ := sub["id"].(string); id != "" {
				waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": id + "-w2"})
			}
			want := c == "reselected" || c == "expired" || c == "stocked" || c == "wrong ammo" || c == "ineligible"
			for i := 0; i < 20; i++ {
				d := p.decide(observeSparseEncounter(t, p, o))
				// Renewing a shot attempt is independent from proof of fresh ammunition.
				if alert, ok := d.Output["supplyAlert"].(map[string]any); ok != (c != "stocked") || ok && alert["reason"] != "NO_AMMO" {
					t.Fatalf("alert lost or stale after %s: %v", c, alert)
				}
				task, _ := d.Output["task"].(map[string]any)
				pl, _ := task["plan"].(map[string]any)
				b, _ := pl["boss"].(map[string]any)
				if task["kind"] == "ranged_pull" || b["entry"] == float64(4243) {
					if (task["kind"] == "ranged_pull") != want {
						t.Fatal("wrong follow-up", c, task["kind"], b["entry"], pl["history"])
					}
					return
				}
				a, _ := d.Output["action"].(map[string]any)
				switch a["capability"] {
				case "send_party_message", "set_raid_mark":
					settleSignal(t, p, d, behavior.ActionSettledUnverified)
				case "ground_layers":
					settleSurvey(t, p, d, anchorFloor)
				case "line_of_sight":
					settleSight(t, p, d, allClear)
				}
				plan = pl
			}
			t.Fatal("did not handle next target", plan["stage"], plan["history"])
		})
	}
}

func TestClearAreaNoAmmoDuringReturn(t *testing.T) {
	for _, c := range []string{"resupplied", "gone and replaced", "new group", "leader", "unknown", "missing", "away", "offline", "dead off map"} {
		t.Run(c, func(t *testing.T) {
			_, _, plan, shots, trace := rejectedDuringReturn(t, 75, nil, c)
			if c == "resupplied" {
				if shots != 2 {
					t.Fatalf("a new selection during return must permit the next point, shots=%d trace=%v", shots, trace)
				}
				return
			}
			if shots != 1 || planHistoryHas(plan, "boss_step_started", "no_firing_point_worked") {
				t.Fatalf("unsafe shortcut with %s, shots=%d trace=%v", c, shots, trace)
			}
		})
	}
}

func TestClearAreaNoAmmoRevalidatesHoldAndWalk(t *testing.T) {
	for _, tc := range []string{"ready", "protected", "unattackable", "adds", "replaced before read", "replaced before travel", "late protection", "lost leader", "late missing", "late adds"} {
		t.Run(tc, func(t *testing.T) {
			p, o, _, _, _ := refusedShots(t, 75, nil)
			npc := o.Targets[fallbackGUID(fallbackNPC)]
			more := func() {
				for i := 1; i <= 8; i++ {
					a := proto.Clone(npc).(*actionsv1.EncounterCreature)
					a.Guid += uint64(i)
					a.X += float32(i) / 5
					o.Targets[fallbackGUID(a.Guid)] = a
				}
			}
			step := func() map[string]any {
				t.Helper()
				d := p.decide(observeSparseEncounter(t, p, o))
				a, _ := d.Output["action"].(map[string]any)
				switch a["capability"] {
				case "instance_entry_status":
					rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
				case "acquire_idle_interaction":
					st := rangedStatusReply(o)
					st["interactionOwner"], st["interactionLeaseRemainingMs"] = "exploration", "30000"
					rangedReadReceipt(t, p, d, map[string]any{"token": "walk-token", "state": st}, behavior.ActionConfirmed)
				case "plan_route_leg":
					me := o.Players["4"]
					q := [3]float32{float32(a["x"].(float64)), float32(a["y"].(float64)), float32(a["z"].(float64))}
					pts := make([][3]float32, 36)
					for i := range pts {
						f := float32(i) / 35
						pts[i] = [3]float32{me.X + f*(q[0]-me.X), me.Y + f*(q[1]-me.Y), me.Z + f*(q[2]-me.Z)}
					}
					rangedReadReceipt(t, p, d, rangedLegReply(o, pts), behavior.ActionConfirmed)
				}
				return a
			}
			switch tc {
			case "protected":
				npc.Protected = true
			case "unattackable":
				npc.Attackable = false
			case "adds":
				more()
			}
			act := step()
			if tc == "protected" || tc == "unattackable" || tc == "adds" {
				if act["capability"] != "send_party_message" || !strings.HasPrefix(fmt.Sprint(act["body"]), "abort|clear1-b") {
					t.Fatalf("unsafe engagement after hold: %v", act)
				}
				return
			}
			if tc == "replaced before read" {
				o.Party.Group.GroupGuid++
				act = step()
				if act != nil && act["capability"] != "ground_layers" {
					t.Fatalf("started stale walk: %v", act["capability"])
				}
				return
			}
			for _, want := range []string{"instance_entry_status", "acquire_idle_interaction", "plan_route_leg"} {
				if got := step(); got["capability"] != want {
					t.Fatalf("want %s, got %v", want, got)
				}
			}
			switch tc {
			case "replaced before travel":
				o.Party.Group.GroupGuid++
			case "lost leader":
				o.Party.Group.LeaderGuid = 3
			case "late protection":
				npc.Protected = true
			case "late missing":
				delete(o.Players, "3")
			case "late adds":
				more()
			}
			act = step()
			if (act["capability"] == "travel_to") != (tc == "ready") {
				t.Fatalf("unexpected travel decision: %v", act)
			}
			if tc != "ready" {
				if act["capability"] != "instance_entry_status" {
					t.Fatalf("expected scoped walk cleanup, got %v", act)
				}
				// A positive status with no interaction ends only that walk.
				act = step()
				if act["capability"] == "travel_to" || act["capability"] == "acquire_idle_interaction" || act["capability"] == "approach_target" {
					t.Fatalf("resumed interrupted walk: %v", act)
				}
				if (tc == "replaced before travel" || tc == "lost leader") && act["capability"] == "send_party_message" {
					t.Fatalf("misdirected cleanup: %v", act)
				}
			}
		})
	}
}
