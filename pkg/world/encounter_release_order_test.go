package world

import (
	"context"
	"fmt"
	"strings"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// DMW 16 Dec 06:11-06:55: the healer died with nobody alive able to
// resurrect. By the party-healer rule she waits until the leader instructs a
// release; nobody did, and every plan waited in gather for 44 minutes. The
// leader now orders the release after release_order_ms (60 s), once per death,
// and only while no living member can resurrect.
// releaseRun runs a clear_area whose leader sees member 3 (a priest) dead.
// setup edits the observation and the source before the start; then for each
// decision, between(i, o) may edit the observation. Signals settle as sent.
func releaseRun(t *testing.T, orderMs string, decisions int, restore *behavior.SessionRestore,
	setup func(o *actionsv1.EncounterObservationResponse), between func(i int, o *actionsv1.EncounterObservationResponse)) (*fallbackPolicyTest, map[string]any, []string) {
	t.Helper()
	src := rangedRouteSource(t, "")
	if orderMs != "" {
		src = strings.Replace(src, "release_order_ms=60000", "release_order_ms="+orderMs, 1)
	}
	host, err := behavior.NewSessionWithOptions(context.Background(), fallbackSession, src, behavior.SessionOptions{Restore: restore})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	o.Players["3"].X = 12
	dead := o.Players["3"]
	dead.AliveKnown, dead.Alive = true, proto.Bool(false)
	dead.ClassKnown, dead.ClassId = true, 5 // the priest
	if setup != nil {
		setup(o)
	}
	if restore == nil {
		p.decide(observeSparseEncounter(t, p, o))
		waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "rel", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 50, "maxAdvances": 0})
	}
	var plan map[string]any
	var bodies []string
	for i := 0; i < decisions; i++ {
		if between != nil {
			between(i, o)
		}
		d := p.decide(observeSparseEncounter(t, p, o))
		if task, _ := d.Output["task"].(map[string]any); task["kind"] == "clear_area" {
			plan, _ = task["plan"].(map[string]any)
		}
		if a, _ := d.Output["action"].(map[string]any); a != nil && (a["capability"] == "send_party_message" || a["capability"] == "set_raid_mark") {
			if b, _ := a["body"].(string); b != "" {
				bodies = append(bodies, b)
			}
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
	}
	return p, plan, bodies
}

func releaseOrders(bodies []string, member string) int {
	n := 0
	for _, b := range bodies {
		if strings.HasPrefix(b, "release|") && strings.HasSuffix(b, "|"+member) {
			n++
		}
	}
	return n
}

// DMW 16 Dec 06:11-06:55: the healer died with nobody alive able to
// resurrect. By the party-healer rule she waits until the leader instructs a
// release; nobody did, and every plan waited in gather for 44 minutes. The
// leader now orders the release after release_order_ms (60 s), only while no
// online member who can resurrect is known to be alive.
func TestLeaderOrdersTheReleaseOfAMemberNobodyCanRaise(t *testing.T) {
	t.Run("past the wait the leader orders the release", func(t *testing.T) {
		_, plan, bodies := releaseRun(t, "0", 6, nil, nil, nil)
		if !planHistoryHas(plan, "release_ordered", "") || releaseOrders(bodies, "3") == 0 {
			t.Fatalf("want a release order for the dead priest: %v %+v", bodies, plan)
		}
	})
	t.Run("within the wait no order", func(t *testing.T) {
		_, plan, bodies := releaseRun(t, "", 6, nil, nil, nil)
		if planHistoryHas(plan, "release_ordered", "") || releaseOrders(bodies, "3") != 0 {
			t.Fatalf("want no release order within release_order_ms: %v", bodies)
		}
	})
	t.Run("a living resurrector means no order", func(t *testing.T) {
		_, plan, bodies := releaseRun(t, "0", 6, nil, func(o *actionsv1.EncounterObservationResponse) {
			self := o.Players["4"]
			self.ClassKnown, self.ClassId = true, 2 // the leader is a paladin
		}, nil)
		if planHistoryHas(plan, "release_ordered", "") || releaseOrders(bodies, "3") != 0 {
			t.Fatalf("want no release order while a living member can resurrect: %v", bodies)
		}
	})
	// Grommash, review of 924: unobserved is not dead. A second priest seen
	// alive, still online in the group but out of the leader's sight, blocks
	// the order.
	t.Run("an online resurrector out of sight means no order", func(t *testing.T) {
		_, plan, bodies := releaseRun(t, "0", 6, nil, func(o *actionsv1.EncounterObservationResponse) {
			o.Party.Group.Members = append(o.Party.Group.Members, &partyv1.Member{Guid: 5, Online: true})
			q := proto.Clone(o.Players["4"]).(*actionsv1.EncounterPlayer)
			q.Guid, q.X = 5, 14
			q.AliveKnown, q.Alive = true, proto.Bool(true)
			q.ClassKnown, q.ClassId = true, 5
			o.Players["5"] = q
		}, func(i int, o *actionsv1.EncounterObservationResponse) {
			if i == 0 {
				o.Players["5"].Present = false
			}
		})
		if planHistoryHas(plan, "release_ordered", "") || releaseOrders(bodies, "3") != 0 {
			t.Fatalf("want no release order while an online priest is out of sight: %v", bodies)
		}
	})
	// Grommash, review of 924: one order that never arrives must not stall
	// the party. While the member stays dead and unrescued the order is sent
	// again, at most once per release_order_ms.
	t.Run("the order is sent again while the member stays dead", func(t *testing.T) {
		_, _, bodies := releaseRun(t, "0", 14, nil, nil, nil)
		if releaseOrders(bodies, "3") < 2 {
			t.Fatalf("want the release order re-sent: %v", bodies)
		}
		_, _, bodies = releaseRun(t, "", 14, nil, nil, nil)
		if releaseOrders(bodies, "3") != 0 {
			t.Fatalf("want no order within release_order_ms: %v", bodies)
		}
	})
}

// Grommash, review of 924: the policy clock is the client process's. After a
// leader relog with restored state the new clock starts below the stored
// death time; the elapsed time is kept, so the order still comes.
func TestReleaseOrderSurvivesALeaderRelog(t *testing.T) {
	p, _, _ := releaseRun(t, "", 2, nil, nil, nil)
	st, err := p.host.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	cp := st.Checkpoint
	tasks := cp["data"].(map[string]any)["tasks"].(map[string]any)["data"].(map[string]any)
	if _, ok := tasks["deadSince"].(map[string]any)["3"]; !ok {
		t.Fatalf("fixture: no death recorded: %v", tasks["deadSince"])
	}
	// The earlier process ran for an hour; the member died 30 s before the relog.
	tasks["releaseClock"] = float64(3600000)
	tasks["deadSince"] = map[string]any{"3": float64(3570000)}
	_, plan, bodies := releaseRun(t, "20000", 6, &behavior.SessionRestore{Checkpoint: cp, FromSessionID: "earlier"}, nil, nil)
	if releaseOrders(bodies, "3") != 1 {
		t.Fatalf("want the order once the restored 30 s pass the 20 s wait: %v %+v", bodies, plan)
	}
}

// The dead body hears its own release order from the leader and hands it to
// the death policy as the leader's release instruction (release_spirit_request).
func TestReleaseOrderFromTheLeaderReachesTheDeathPolicy(t *testing.T) {
	p, obs := newFallbackPolicyTest(t, ""), waitTaskObservation()
	self := obs.Players[fmt.Sprint(fallbackSelf)]
	if self == nil {
		t.Fatalf("fixture: no self row %d in %v", fallbackSelf, obs.Players)
	}
	self.AliveKnown, self.Alive = true, proto.Bool(false)
	obs.Recovery = &actionsv1.RecoveryState{Enabled: true, Active: true, DeathEpoch: 1, Phase: "observed_death"}
	p.decide(observeSparseEncounter(t, p, obs))
	obs.Party.Messages = []*actionsv1.PartyAddonMessage{{SenderGuid: fallbackLeader, Sequence: 1, Body: fmt.Sprintf("release|c1|%d", fallbackSelf)}}
	withFields(obs)
	p.decide(observeSparseEncounter(t, p, obs))
	st, err := p.host.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// TestDeathRecoveryPartyHealerRule covers the death policy's side: a
	// release_spirit_request from the party leader releases the dead healer.
	s := fmt.Sprint(st.Checkpoint)
	if !strings.Contains(s, fmt.Sprintf("releaseHeard:map[from:%d id:sig:c1]", fallbackLeader)) {
		i := strings.Index(s, "releaseHeard")
		t.Fatalf("want the leader's release order heard: %.200s", s[max(i, 0):])
	}
}

// Khadgar, follow-up to 924: an online resurrector the leader cannot see
// blocks the release, but not forever. After release_unseen_ms unseen the
// leader walks to where it last observed it; still unseen after that walk,
// it no longer blocks and the dead member's release is ordered.
func TestLeaderChecksAnUnseenResurrectorBeforeTheRelease(t *testing.T) {
	src := strings.Replace(rangedRouteSource(t, ""), "release_order_ms=60000,release_unseen_ms=120000", "release_order_ms=0,release_unseen_ms=0", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	o.Players["3"].X = 12
	dead := o.Players["3"]
	dead.AliveKnown, dead.Alive = true, proto.Bool(false)
	dead.ClassKnown, dead.ClassId = true, 5
	o.Party.Group.Members = append(o.Party.Group.Members, &partyv1.Member{Guid: 5, Online: true})
	q := proto.Clone(o.Players["4"]).(*actionsv1.EncounterPlayer)
	q.Guid, q.X, q.Y = 5, 14, 30
	q.AliveKnown, q.Alive = true, proto.Bool(true)
	q.ClassKnown, q.ClassId = true, 5 // a second priest, seen at (14,30)
	o.Players["5"] = q
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "rel", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 50, "maxAdvances": 0})
	for i := 0; i < 3; i++ { // the plan sees the priest first
		p.decide(observeSparseEncounter(t, p, o))
	}
	o.Players["5"].Present = false // walks out of the leader's sight
	var plan map[string]any
	var bodies []string
	var walk map[string]any
	for i := 0; i < 30; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		task, _ := d.Output["task"].(map[string]any)
		if task["kind"] == "clear_area" {
			plan, _ = task["plan"].(map[string]any)
		}
		if walk == nil {
			for _, raw := range plan["history"].([]any) {
				if h, _ := raw.(map[string]any); h["event"] == "rezzer_check_walk" {
					walk = h
					if releaseOrders(bodies, "3") != 0 {
						t.Fatalf("want the check walk before any release order: %v", bodies)
					}
				}
			}
		}
		a, _ := d.Output["action"].(map[string]any)
		switch {
		case a == nil:
		case a["capability"] == "send_party_message" || a["capability"] == "set_raid_mark":
			if b, _ := a["body"].(string); b != "" {
				bodies = append(bodies, b)
			}
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		default: // the walk's own steps end it here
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
	dest, _ := walk["to"].(map[string]any)
	if walk == nil || dest["x"] != float64(14) || dest["y"] != float64(30) {
		t.Fatalf("want the leader to walk to the priest's last observed spot (14,30): %v", walk)
	}
	if releaseOrders(bodies, "3") == 0 {
		t.Fatalf("want the release ordered once the check walk ends with the priest unseen: %v %v", bodies, plan["history"])
	}
}
