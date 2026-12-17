package world

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// Khadgar, DMW 16 Dec 14:18: after an advance the healer's following stalled
// (ready with a goal, no movement) and she stayed in the old pocket; after
// straggler_ms the party went back there. The leader now names the
// straggler (never the owner) and the new anchor in a goto signal, and gives
// it time to walk or relog before any revert.
func TestLeaderPlanNudgesAStragglerBeforeGoingBack(t *testing.T) {
	bodies, reverted, to := nudgeRun(t, "", nil)
	if len(bodies) == 0 {
		t.Fatal("want a goto signal")
	}
	f := strings.Split(bodies[0], "|")
	if len(f) != 7 || f[2] != "8" || f[3] != fmt.Sprint(float64(int(to["x"].(float64)*10+.5))/10) || f[6] != "0" {
		t.Fatalf("want a goto signal naming member 8 and the new anchor: %q", bodies)
	}
	if reverted || len(bodies) != 1 {
		t.Fatalf("want one nudge and no revert within the grace: %q reverted %v", bodies, reverted)
	}
}

// The old spot may be a dead pocket: after each grace the straggler is
// nudged again, straggler_nudges times, and only then does the party go back.
func TestLeaderPlanNudgesAgainBeforeRevertingToADeadPocket(t *testing.T) {
	bodies, reverted, _ := nudgeRun(t, "straggler_nudge_grace_ms=0,\n    straggler_nudges=2", nil)
	if len(bodies) != 2 || !reverted {
		t.Fatalf("want two nudges, then the revert: %q reverted %v", bodies, reverted)
	}
}

// Grommash, review of 941: a member on another map is never sent the
// leader's coordinates.
func TestLeaderPlanNudgesOnlyMembersOnItsMap(t *testing.T) {
	bodies, _, _ := nudgeRun(t, "", func(m *actionsv1.EncounterPlayer) { m.MapId = proto.Uint32(1) })
	if len(bodies) != 0 {
		t.Fatalf("nudged a member on another map: %q", bodies)
	}
}

func nudgeRun(t *testing.T, tuning string, member func(*actionsv1.EncounterPlayer)) ([]string, bool, map[string]any) {
	t.Helper()
	src := rangedRouteSource(t, "")
	src = strings.Replace(src, "straggler_ms=45000", "straggler_ms=0", 1)
	src = strings.Replace(src, "straggler_nudge_ms=20000", "straggler_nudge_ms=0", 1)
	if tuning != "" {
		src = strings.Replace(src, "straggler_nudge_grace_ms=150000,\n    straggler_nudges=3", tuning, 1)
	}
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)].X = 110
	o.Players["3"].X = 12
	o.Party.Group.Members = append(o.Party.Group.Members, &partyv1.Member{Guid: 8, Online: true, Roles: 4})
	o.Players["8"] = fallbackPlayer(8)
	m := o.Players["8"]
	m.PositionKnown, m.MovementKnown, m.MapKnown, m.MapId = true, true, true, o.MapId
	m.X, m.Y, m.Z = 11, 12, 10
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 2})
	plan := settleAdvanceRoute(t, p, o, p.decide(observeSparseEncounter(t, p, o)), [3]float64{10, 10, 10}, [3]float64{110, 10, 10})
	to, _ := plan["advanceTo"].(map[string]any)
	if to == nil {
		t.Fatalf("want an advance: %+v", plan)
	}
	// The tank and the owner arrive; member 8 stays in the old spot.
	x := float32(to["x"].(float64))
	o.Players["4"].X, o.Players["4"].PositionRevision = x, 12
	o.Players["3"].X = x + 1
	if member != nil {
		member(m)
	}
	waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": "adv-a3"})
	var bodies []string
	reverted := false
	for i := 0; i < 12 && !reverted; i++ {
		time.Sleep(2 * time.Millisecond)
		d := p.decide(observeSparseEncounter(t, p, o))
		if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "send_party_message" && strings.HasPrefix(fmt.Sprint(a["body"]), "goto|") {
			bodies = append(bodies, fmt.Sprint(a["body"]))
			id, err := p.host.ReserveAction(d)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id,
				Outcome: behavior.ActionConfirmed, Payload: map[string]any{"capability": "send_party_message", "policy_request_id": d.Output["actionRequestId"]}}}); err != nil {
				t.Fatal(err)
			}
		}
		if planHistoryHas(planOf(t, d.Output), "straggler_revert", "") {
			reverted = true
		}
	}
	return bodies, reverted, to
}

// The named member walks to the leader's anchor with an ordinary go_to; a
// goto naming another member is ignored.
func TestGotoSignalWalksOnlyTheNamedMember(t *testing.T) {
	p, obs := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	obs.Party.Group.LeaderGuid = fallbackLeader // a follower here
	p.decide(observeSparseEncounter(t, p, obs))
	obs.Party.Messages = []*actionsv1.PartyAddonMessage{{SenderGuid: fallbackLeader, Sequence: 1, Body: "goto|adv-n1|9|60|10|10|0"}}
	withFields(obs)
	if task, _ := p.decide(observeSparseEncounter(t, p, obs)).Output["task"].(map[string]any); task != nil && task["kind"] == "go_to" {
		t.Fatalf("walked on a goto naming another member: %+v", task)
	}
	obs.Party.Messages = append(obs.Party.Messages, &actionsv1.PartyAddonMessage{SenderGuid: fallbackLeader, Sequence: 2, Body: "goto|adv-n2|" + fallbackGUID(fallbackSelf) + "|60|10|10|999"})
	withFields(obs)
	for i := 0; i < 3; i++ {
		if task, _ := p.decide(observeSparseEncounter(t, p, obs)).Output["task"].(map[string]any); task != nil && task["kind"] == "go_to" {
			t.Fatalf("walked on a goto for another map: %+v", task)
		}
	}
	obs.Party.Messages = append(obs.Party.Messages, &actionsv1.PartyAddonMessage{SenderGuid: fallbackLeader, Sequence: 3, Body: "goto|adv-n2|" + fallbackGUID(fallbackSelf) + "|60|10|10|0"})
	withFields(obs)
	var task map[string]any
	for i := 0; i < 3 && (task == nil || task["kind"] != "go_to"); i++ {
		task, _ = p.decide(observeSparseEncounter(t, p, obs)).Output["task"].(map[string]any)
	}
	if task == nil || task["kind"] != "go_to" || task["id"] != "sig:adv-n2" {
		t.Fatalf("want the named member walking to the anchor: %+v", task)
	}
}

// A goto walk the member cannot make (its travel refused) is answered once by
// a party-safe self relog, the never-stop ladder's last rung.
func TestGotoSignalRefusedWalkRelogs(t *testing.T) {
	p, obs := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	obs.Party.Group.LeaderGuid = fallbackLeader
	for _, q := range obs.Players {
		q.Present, q.AliveKnown, q.Alive, q.CombatKnown, q.InCombat = true, true, proto.Bool(true), true, false
	}
	p.decide(observeSparseEncounter(t, p, obs))
	obs.Party.Messages = []*actionsv1.PartyAddonMessage{{SenderGuid: fallbackLeader, Sequence: 1, Body: "goto|adv-n3|" + fallbackGUID(fallbackSelf) + "|60|10|10|0"}}
	withFields(obs)
	relog := false
	for i := 0; i < 12 && !relog; i++ {
		d := p.decide(observeSparseEncounter(t, p, obs))
		if a, _ := d.Output["action"].(map[string]any); a != nil {
			if a["capability"] == "self_relog" {
				relog = true
				id, err := p.host.ReserveAction(d)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id,
					Outcome: behavior.ActionConfirmed, Payload: map[string]any{"capability": "self_relog", "policy_request_id": d.Output["actionRequestId"]}}}); err != nil {
					t.Fatal(err)
				}
				break
			}
			id, err := p.host.ReserveAction(d)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id,
				Outcome: behavior.ActionFailed, Payload: map[string]any{"capability": a["capability"], "policy_request_id": d.Output["actionRequestId"], "error": "travel refused"}}}); err != nil {
				t.Fatal(err)
			}
		}
		if task, _ := d.Output["task"].(map[string]any); task != nil && task["id"] == "sig:adv-n3.relog" {
			relog = true
		}
	}
	if !relog {
		t.Fatal("want a self relog after the refused goto walk")
	}
	// The relog press settled; a second refused goto within the ladder's
	// relog gap gets no second relog.
	d := p.decide(observeSparseEncounter(t, p, obs))
	if task, _ := d.Output["task"].(map[string]any); task != nil && task["id"] == "sig:adv-n3.relog" && task["phase"] != "complete" {
		t.Fatalf("want the first relog settled: %+v", task)
	}
	obs.Party.Messages = append(obs.Party.Messages, &actionsv1.PartyAddonMessage{SenderGuid: fallbackLeader, Sequence: 2, Body: "goto|adv-n4|" + fallbackGUID(fallbackSelf) + "|60|10|10|0"})
	withFields(obs)
	walked := false
	for i := 0; i < 12; i++ {
		d := p.decide(observeSparseEncounter(t, p, obs))
		if task, _ := d.Output["task"].(map[string]any); task != nil && task["id"] == "sig:adv-n4" {
			walked = true
		}
		if a, _ := d.Output["action"].(map[string]any); a != nil {
			if a["capability"] == "self_relog" {
				t.Fatalf("relogged again inside the ladder's relog gap: %+v", d.Output["task"])
			}
			id, err := p.host.ReserveAction(d)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id,
				Outcome: behavior.ActionFailed, Payload: map[string]any{"capability": a["capability"], "policy_request_id": d.Output["actionRequestId"], "error": "travel refused"}}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !walked {
		t.Fatal("want the second goto started (and refused) so the gap is what holds the relog")
	}
}
