package world

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

func dungeonSource(t *testing.T) string {
	t.Helper()
	raw, err := exec.Command("python3", "-B", "../../dev/encounter-bundle").Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
func dungeonFixture(t *testing.T, source string) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	h, err := behavior.NewSessionWithOptions(context.Background(), fallbackSession, source, behavior.SessionOptions{ExecutionLimit: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	p, o := &fallbackPolicyTest{t: t, host: h}, leaderPlanObservation()
	o.MapId = proto.Uint32(429)
	for _, q := range o.Players {
		q.MapId = o.MapId
		q.CombatKnown = true
	}
	o.Players["3"].X = 12
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.MapId = o.MapId
	npc.X, npc.Entry, npc.PositionRevision = 110, 11480, 811
	p.decide(observeSparseEncounter(t, p, o))
	return p, o
}
func dungeonOrder() map[string]any {
	v := ownerGoalCommand("goal_intent")
	v["purpose"] = "Clear the wing"
	v["completion"] = map[string]any{"kind": "observed_deaths", "creatureEntries": []any{11486, 11496}}
	v["clearArea"] = map[string]any{"mapId": 429, "spellId": 3018, "maxPulls": 40, "maxAdvances": 8, "areaYards": 65}
	return v
}
func TestDungeonGoalHandsOffAfterEightAdvances(t *testing.T) {
	// West-06 returned from its eighth advance after one pull. Seed that
	// bounded child at its normal gather, with the same idle clock.
	src := strings.Replace(dungeonSource(t), "    local plan=state.plan\n    local top=plan_top(plan)", `    local plan=state.plan
    if plan and not state.seeded then
        state.seeded=true
        plan.pulls,plan.advances=1,8
        plan.lastFrontier=next(obs.targets)
    end
    local top=plan_top(plan)`, 1)
	p, o := dungeonFixture(t, src)
	waitTaskCommand(t, p, dungeonOrder())
	tick := func() map[string]any { return p.decide(observeSparseEncounter(t, p, o)).Output }
	out := tick()
	g := out["goalIntent"].(map[string]any)
	if g["phase"] != "playing" || g["plannerRequest"] != nil {
		t.Fatalf("no autonomous goal: %v", g)
	}
	first := planOf(t, out)
	if first["result"] != "no_observed_target_in_area" || out["action"] != nil {
		t.Fatalf("bounded stop %v", first)
	}
	extra := proto.Clone(o.Targets[fallbackGUID(fallbackNPC)]).(*actionsv1.EncounterCreature)
	extra.Guid, extra.X, extra.Y, extra.Entry = fallbackNPC+1, 10, 130, 11483
	o.Targets[fallbackGUID(extra.Guid)] = extra
	out = tick()
	g = out["goalIntent"].(map[string]any)
	next := planOf(t, out)
	a, _ := out["action"].(map[string]any)
	if g["phase"] != "playing" || next["targetGuid"] != fallbackGUID(extra.Guid) || a["capability"] != "instance_entry_status" || next["id"] == first["id"] || next["idleSince"] != first["idleSince"] {
		t.Fatalf("no fresh alternative: %v %v %v", g, next, a)
	}
}

func TestDungeonGoalBossWitness(t *testing.T) {
	src := dungeonSource(t)
	for _, mode := range []string{"all five", "prince only", "corpse only", "different creature", "new visit", "new group", "other leader", "live again", "unknown-party contradiction", "reload"} {
		t.Run(mode, func(t *testing.T) {
			p, o := dungeonFixture(t, src)
			// Only a complete, current-scope observation may meet the owner's criterion.
			o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "fixture"}
			names := []any{11486, 11496, 11487, 11489, 11488}
			v := dungeonOrder()
			v["completion"] = map[string]any{"kind": "observed_deaths", "creatureEntries": names}
			waitTaskCommand(t, p, v)
			tick := func() map[string]any {
				return p.decide(observeSparseEncounter(t, p, o)).Output["goalIntent"].(map[string]any)
			}
			for i, n := range names {
				npc := proto.Clone(o.Targets[fallbackGUID(fallbackNPC)]).(*actionsv1.EncounterCreature)
				npc.Guid += uint64(i) + 1
				npc.Entry = uint32(n.(int))
				npc.Attackable = false
				if mode == "corpse only" && i == 1 {
					npc.Alive = proto.Bool(false)
				}
				o.Targets[fallbackGUID(npc.Guid)] = npc
			}
			tick()
			if mode == "new visit" {
				o.VisitId++
			}
			if mode == "new group" {
				o.Party.Group.GroupGuid++
			}
			if mode == "other leader" {
				o.Party.Group.LeaderGuid = 3
			}
			prince := o.Targets[fallbackGUID(fallbackNPC+1)]
			if mode == "different creature" {
				delete(o.Targets, fallbackGUID(prince.Guid))
				prince.Guid += 80
				o.Targets[fallbackGUID(prince.Guid)] = prince
			}
			prince.Alive = proto.Bool(false)
			goal := tick()
			if goal["phase"] == "complete" {
				t.Fatal("Prince alone credited a full clear", goal)
			}
			if mode == "reload" {
				if _, err := p.host.Reload(context.Background(), src+"\n-- alive then dead", p.host.Status().Revision); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "live again" || mode == "unknown-party contradiction" {
				o.Party.Group.Known = mode != "unknown-party contradiction"
				prince.Alive = proto.Bool(true)
				tick()
				o.Party.Group.Known = true
				delete(o.Targets, fallbackGUID(prince.Guid))
			}
			if mode != "prince only" {
				for _, n := range o.Targets {
					n.Alive = proto.Bool(false)
				}
			}
			goal = tick()
			if (goal["missionCompletionVerified"] == true) != (mode == "all five" || mode == "reload") {
				t.Fatalf("wrong completion %v", goal)
			}
		})
	}
}

func TestDungeonGoalOwnRelog(t *testing.T) {
	ctx := context.Background()
	src := strings.NewReplacer("ladder_start_ms=30000", "ladder_start_ms=0", "ladder_relog_ms=300000", "ladder_relog_ms=0",
		`local ladder_rungs={"retry","flank","intercept","step","relog"}`, `local ladder_rungs={"relog"}`).Replace(dungeonSource(t))
	p, o := dungeonFixture(t, src)
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "fixture"}
	waitTaskCommand(t, p, dungeonOrder())
	prince := o.Targets[fallbackGUID(fallbackNPC)]
	prince.Entry = 11486
	other := proto.Clone(prince).(*actionsv1.EncounterCreature)
	other.Guid, other.Entry = fallbackNPC+1, 11496
	o.Targets[fallbackGUID(other.Guid)] = other
	p.decide(observeSparseEncounter(t, p, o))
	prince.Alive = proto.Bool(false)
	p.decide(observeSparseEncounter(t, p, o))
	delete(o.Targets, fallbackGUID(prince.Guid))
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
	var d behavior.Decision
	for range 4 {
		d = p.decide(observeSparseEncounter(t, p, o))
		if d.Output["action"] != nil {
			break
		}
	}
	a, _ := d.Output["action"].(map[string]any)
	if a["capability"] != "self_relog" {
		t.Fatalf("wanted own ladder relog: %v %v", a, d.Output["goalIntent"])
	}
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := p.host.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"late ghost", "late ghost unsent", "late ghost unknown", "same visit number", "new visit number", "changed group", "manual", "uncommitted", "old sighting", "owner stop", "scoped goal stop", "early handoff", "malformed while restoring", "owner canceled unrelated wait", "unknown group first", "other map"} {
		t.Run(mode, func(t *testing.T) {
			const next = "second-session"
			h, err := behavior.NewSessionWithOptions(ctx, next, src, behavior.SessionOptions{ExecutionLimit: time.Second, Restore: &behavior.SessionRestore{Checkpoint: snap.Checkpoint, FromSessionID: fallbackSession}})
			if err != nil {
				t.Fatal(err)
			}
			defer h.Close()
			q := &fallbackPolicyTest{t: t, host: h}
			ob := proto.Clone(o).(*actionsv1.EncounterObservationResponse)
			ob.SessionId = next
			if strings.HasPrefix(mode, "late ghost") {
				ob.VisitId = 1
			}
			if mode == "new visit number" {
				ob.VisitId++
			}
			if mode == "changed group" {
				ob.Party.Group.GroupGuid++
			}
			if mode == "other map" {
				ob.MapId = proto.Uint32(189)
			}
			event := map[string]any{"requestedBy": "lua", "relogId": "relog-1797536621000-1", "outcome": "completed", "phase": "policy_restored", "reason": "never_stop_ladder", "logoutConfirmed": true, "stateRestored": true, "policyCommandsCommitted": mode != "uncommitted", "requestActionId": fallbackGUID(id), "previousSessionId": fallbackSession, "abandonedActionsTotal": 1, "abandonedActionsTruncated": false, "abandonedActions": []any{map[string]any{"actionId": fallbackGUID(id), "capability": "self_relog", "outcome": "reserved"}}}
			if mode == "manual" {
				event["requestedBy"] = "rpc"
			}
			if _, err = h.Enqueue(behavior.Event{Kind: "self_relog", Value: event}); err != nil {
				t.Fatal(err)
			}
			tick := func() map[string]any {
				d := q.decide(observeSparseEncounter(t, q, ob))
				out := d.Output
				a, _ := out["action"].(map[string]any)
				if a["capability"] == "self_relog" {
					t.Fatal("repeated the same rung", a)
				}
				if a["capability"] == "instance_entry_status" || a["capability"] == "plan_route_leg" {
					aid, err := h.ReserveAction(d)
					if err != nil {
						t.Fatal(err)
					}
					if _, err = h.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: next, ActionID: aid, Outcome: behavior.ActionFailed,
						Payload: map[string]any{"capability": a["capability"], "policy_request_id": out["actionRequestId"], "transport_written": false}}}); err != nil {
						t.Fatal(err)
					}
					if err = h.Drain(ctx); err != nil {
						t.Fatal(err)
					}
				}
				return out["goalIntent"].(map[string]any)
			}
			if mode == "unknown group first" {
				ob.Party.Group.Known = false
				tick()
				if _, err = h.Reload(ctx, src+"\n-- delayed party", h.Status().Revision); err != nil {
					t.Fatal(err)
				}
				ob.Party.Group.Known = true
			}
			if mode == "early handoff" {
				v := ownerGoalCommand("goal_handoff")
				v["sessionId"], v["reason"] = next, "owner changed course"
				waitTaskCommand(t, q, v)
			}
			if mode == "malformed while restoring" {
				waitTaskCommand(t, q, map[string]any{"task": "go_to", "id": "other"})
			}
			if mode == "owner canceled unrelated wait" {
				waitTaskCommand(t, q, map[string]any{"task": "wait_for_pull", "id": "other", "cancel": true})
			}
			if mode == "scoped goal stop" {
				v := ownerGoalCommand("goal_stop")
				v["sessionId"] = next
				waitTaskCommand(t, q, v)
			}
			if mode == "owner stop" {
				waitTaskCommand(t, q, map[string]any{"task": "cancel_plan", "id": "dm-purpose"})
			}
			if mode == "old sighting" {
				ob.Targets[fallbackGUID(other.Guid)].Alive = proto.Bool(false)
			}
			g := tick()
			if mode == "changed group" || mode == "manual" || mode == "uncommitted" || mode == "owner stop" || mode == "scoped goal stop" || mode == "early handoff" || mode == "other map" {
				if g["phase"] == "playing" || g["phase"] == "complete" {
					t.Fatalf("unauthorized resumption %v", g)
				}
				return
			}
			if g["sessionId"] != next || g["phase"] != "playing" || g["observedCreatureEntries"].(map[string]any)["11486"] == nil {
				t.Fatalf("lost goal, prior kill or reused an old sighting %v", g)
			}
			if strings.HasPrefix(mode, "late ghost") {
				testDungeonRelogRelease(t, q, ob, src, mode)
				return
			}
			if mode == "old sighting" {
				return
			}
			if _, err = h.Reload(ctx, src+"\n-- mid-child", h.Status().Revision); err != nil {
				t.Fatal(err)
			}
			ob.Targets[fallbackGUID(other.Guid)].Alive = proto.Bool(false)
			for range 3 {
				g = tick()
				if g["phase"] == "complete" {
					break
				}
			}
			if g["phase"] != "complete" {
				t.Fatalf("lost goal after second kill %v", g)
			}
		})
	}
}
func TestDungeonGoalControls(t *testing.T) {
	src := dungeonSource(t)
	for _, tc := range []struct {
		name string
		cmd  map[string]any
		stop bool
	}{
		{"wrong visit", map[string]any{"task": "go_to", "id": "away", "visitId": "9", "x": 4, "y": 5, "z": 10, "mapId": 429}, false},
		{"malformed", map[string]any{"task": "go_to", "id": "away"}, false},
		{"mismatched run", map[string]any{"task": "cancel_plan", "id": "dm-purpose-1", "expectedRunId": "prior"}, false},
		{"invalid arrival", map[string]any{"task": "go_to", "id": "away", "x": 5, "y": 20, "z": 10, "mapId": 429, "onArrival": map[string]any{"task": "wait_here", "id": "away"}}, false},
		{"malformed cancel", map[string]any{"task": "cancel_plan", "id": false}, false},
		{"foreign cancel", map[string]any{"task": "cancel_task", "id": "dm-purpose-1", "selfGuid": "3", "sessionId": "foreign"}, false},
		{"other wait", map[string]any{"task": "wait_for_pull", "id": "old", "cancel": true}, false},
		{"already active", map[string]any{"task": "clear_area", "spellId": 3018, "id": "other"}, false},
		{"unrelated cancel", map[string]any{"task": "cancel_plan", "id": "other"}, false},
		{"cancel", map[string]any{"task": "cancel_plan", "id": "dm-purpose-1"}, true},
		{"hold", map[string]any{"task": "wait_here", "id": "owner-stop"}, true},
		{"goal stop", ownerGoalCommand("goal_stop"), true},
		{"stop after reload", ownerGoalCommand("goal_stop"), true},
		{"prior visit at start", nil, false},
		{"first reload", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, o := dungeonFixture(t, src)
			v := dungeonOrder()
			if tc.name == "prior visit at start" {
				v["visitId"] = "9"
			}
			waitTaskCommand(t, p, v)
			reload := func() {
				if _, err := p.host.Reload(context.Background(), src+"\n-- holding", p.host.Status().Revision); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "first reload" {
				if err := p.host.Drain(context.Background()); err != nil {
					t.Fatal(err)
				}
				reload()
			}
			tick := func() behavior.Decision { return p.decide(observeSparseEncounter(t, p, o)) }
			d := tick()
			if tc.name == "prior visit at start" {
				if d.Output["goalIntent"].(map[string]any)["phase"] != "uncommissioned" || d.Output["action"] != nil {
					t.Fatal("wrong visit admitted")
				}
				return
			}
			if d.Output["action"] == nil {
				t.Fatal("clear did not start", d.Output["goalIntent"])
			}
			settleSignal(t, p, d, behavior.ActionFailed)
			if tc.name == "stop after reload" {
				if err := p.host.Drain(context.Background()); err != nil {
					t.Fatal(err)
				}
				reload()
			}
			if tc.cmd != nil {
				waitTaskCommand(t, p, tc.cmd)
			}
			for range 2 {
				out := tick().Output
				g := out["goalIntent"].(map[string]any)
				if (g["phase"] == "cancelled") != tc.stop {
					t.Fatalf("scope changed: %v", g)
				}
				if tc.stop {
					if a, _ := out["action"].(map[string]any); a != nil && a["owner"] != "task:owner-stop" {
						t.Fatalf("issued after stop: %v", a)
					}
				} else if g["phase"] != "playing" {
					t.Fatal(g)
				}
			}
		})
	}
}

func TestDungeonGoalCompletionDuringRead(t *testing.T) {
	src := dungeonSource(t)
	for _, mode := range []string{"confirmed", "late stop", "new visit", "new group", "boss alive", "unknown group", "unknown read"} {
		t.Run(mode, func(t *testing.T) {
			p, o := dungeonFixture(t, src)
			npc := o.Targets[fallbackGUID(fallbackNPC)]
			npc.Entry = 11486
			v := dungeonOrder()
			v["completion"] = map[string]any{"kind": "observed_deaths", "creatureEntries": []any{11486}}
			waitTaskCommand(t, p, v)
			tick := func() behavior.Decision { return p.decide(observeSparseEncounter(t, p, o)) }
			d := tick()
			if d.Output["action"].(map[string]any)["capability"] != "instance_entry_status" {
				t.Fatal(d.Output["action"])
			}
			id, err := p.host.ReserveAction(d)
			if err != nil {
				t.Fatal(err)
			}
			npc.Alive = proto.Bool(false)
			out := tick().Output
			current := out["goalIntent"].(map[string]any)
			if current["phase"] != "completing" || current["missionCompletionVerified"] == true || out["action"] != nil {
				t.Fatalf("claimed an early finish %v", current)
			}
			switch mode {
			case "new visit":
				o.VisitId++
			case "new group":
				o.Party.Group.GroupGuid++
			case "boss alive":
				npc.Alive = proto.Bool(true)
			case "unknown group":
				o.Party.Group.Known = false
			}
			outcome := behavior.ActionFailed
			if mode == "unknown read" {
				outcome = behavior.ActionUnknown
			}
			settleReservedSignal(t, p, d, id, outcome)
			out = tick().Output
			current = out["goalIntent"].(map[string]any)
			want := mode == "confirmed" || mode == "late stop" || mode == "unknown read"
			if (current["missionCompletionVerified"] == true) != want || out["action"] != nil {
				t.Fatalf("cleanup outcome %v action %v", current, out["action"])
			}
			if mode == "unknown group" {
				o.Party.Group.Known = true
				if tick().Output["goalIntent"].(map[string]any)["phase"] != "complete" {
					t.Fatal("did not finish after confirmed restore")
				}
			}
			if mode == "late stop" {
				waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "dm-purpose-1", "spellId": 3018, "maxAdvances": 8})
				waitTaskCommand(t, p, ownerGoalCommand("goal_stop"))
				out = tick().Output
				if out["goalIntent"].(map[string]any)["phase"] != "complete" || planOf(t, out)["result"] == "canceled" {
					t.Fatal("later plan canceled by old stop")
				}
			}
			if mode == "unknown read" {
				if p.host.Status().Pending == 0 {
					t.Fatal("lost original unknown")
				}
			}
		})
	}
}

func TestDungeonGoalNewChildAfterOrdinaryEnd(t *testing.T) {
	for _, result := range []string{"max_pulls", "no_observed_target_in_area", "no_firing_point_worked", "anchor_unreachable", "instance_complete"} {
		t.Run(result, func(t *testing.T) {
			// Use the same parent state across the real child-end boundary.
			src := strings.Replace(dungeonSource(t), "    local plan=state.plan\n    local top=plan_top(plan)",
				"    local plan=state.plan\n    if plan and not state.seeded then state.seeded=true;plan.stage='end';plan.endReason='"+result+"';plan.pulls="+map[bool]string{true: "40", false: "1"}[result == "max_pulls"]+";plan.advances=20 end\n    local top=plan_top(plan)", 1)
			p, o := dungeonFixture(t, src)
			v := dungeonOrder()
			v["clearArea"].(map[string]any)["maxAdvances"] = 20
			waitTaskCommand(t, p, v)
			tick := func() map[string]any { return p.decide(observeSparseEncounter(t, p, o)).Output }
			first := planOf(t, tick())
			if first["result"] != result {
				t.Fatal(first)
			}
			out := tick()
			next := planOf(t, out)
			g := out["goalIntent"].(map[string]any)
			run := g["instance"].(map[string]any)
			if g["phase"] != "playing" || g["missionCompletionVerified"] == true || run["children"] != float64(2) || run["pulls"] != first["pulls"] || run["advances"] != float64(20) || next["id"] == first["id"] || first["idleSince"] == nil || next["idleSince"] != first["idleSince"] {
				t.Fatal(first, next, run)
			}
		})
	}
}
