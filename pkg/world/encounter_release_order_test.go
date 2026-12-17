package world

import (
	"context"
	"fmt"
	"os"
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
// leader now orders the release at most once per release_order_ms (60 s),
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
	t.Run("a living druid can resurrect", func(t *testing.T) {
		_, _, bodies := releaseRun(t, "0", 6, nil, func(o *actionsv1.EncounterObservationResponse) {
			o.Players["4"].ClassKnown, o.Players["4"].ClassId = true, 11
		}, nil)
		if releaseOrders(bodies, "3") != 0 {
			t.Fatalf("ordered a release despite a druid rescuer: %v", bodies)
		}
	})
	t.Run("offline patients do not receive orders", func(t *testing.T) {
		_, _, bodies := releaseRun(t, "0", 6, nil, func(o *actionsv1.EncounterObservationResponse) {
			for _, m := range o.Party.Group.Members {
				if m.Guid == 3 {
					m.Online = false
				}
			}
		}, nil)
		if releaseOrders(bodies, "3") != 0 {
			t.Fatalf("ordered an offline patient to release: %v", bodies)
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

// A deferred order is a proposal until its signal is selected for dispatch.
// A rescuer observed before that happens cancels the proposal.
func TestReleaseOrderRechecksADeferredSignal(t *testing.T) {
	p, _, _ := releaseRun(t, "", 2, nil, nil, nil)
	st, err := p.host.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	cp := st.Checkpoint
	tasks := cp["data"].(map[string]any)["tasks"].(map[string]any)["data"].(map[string]any)
	tasks["plan"].(map[string]any)["pendingSignal"] = map[string]any{
		"capability": "send_party_message", "releasePatient": "3", "fields": map[string]any{"body": "release|rel|3"},
	}
	_, _, bodies := releaseRun(t, "0", 6, &behavior.SessionRestore{Checkpoint: cp, FromSessionID: "earlier"}, func(o *actionsv1.EncounterObservationResponse) {
		o.Players["4"].ClassKnown, o.Players["4"].ClassId = true, 2
	}, nil)
	if releaseOrders(bodies, "3") != 0 {
		t.Fatalf("rescuer returned but deferred release was sent: %v", bodies)
	}
}

// Include the real death policy so we assert the resulting action and its
// custody, not just that a message made it into a task checkpoint.
func TestReleaseOrderFromTheLeaderReachesTheDeathPolicy(t *testing.T) {
	module, err := os.ReadFile("../../behaviors/death-recovery.lua")
	if err != nil {
		t.Fatal(err)
	}
	p := newFallbackPolicyTest(t, "local encounter_death_recovery=(function()\n"+string(module)+"\nend)()\n")
	obs := waitTaskObservation()
	self := obs.Players[fallbackGUID(fallbackSelf)]
	self.Alive, self.HealthKnown, self.ClassKnown, self.ClassId = proto.Bool(false), true, true, 5
	// A remembered rescuer keeps the death policy from releasing on its own
	// even when party data briefly becomes unavailable.
	leader := obs.Players[fallbackGUID(fallbackLeader)]
	leader.ClassKnown, leader.ClassId = true, 2
	obs.Recovery = &actionsv1.RecoveryState{Enabled: true, DeathEpoch: 1, Phase: "observed_death"}
	body := fmt.Sprintf("release|c1|%d", fallbackSelf)
	p.expectNoAction(p.observe(obs))
	order := func(sender, seq uint64, body string) behavior.Decision {
		obs.Party.Messages = []*actionsv1.PartyAddonMessage{{SenderGuid: sender, Sequence: seq, Body: body}}
		withFields(obs)
		return p.decide(p.observe(obs))
	}
	if a := order(17, 1, body).Output["action"]; a != nil {
		t.Fatalf("non-leader caused release: %v", a)
	}
	if a := order(fallbackLeader, 2, "release|c1|17").Output["action"]; a != nil {
		t.Fatalf("another member's order caused release: %v", a)
	}
	obs.Party.Group.Known = false
	if a := order(fallbackLeader, 3, body).Output["action"]; a != nil {
		t.Fatalf("release without an observed leader: %v", a)
	}
	obs.Party.Group.Known = true
	d := order(fallbackLeader, 4, body)
	a, _ := d.Output["action"].(map[string]any)
	if a["capability"] != "release_spirit" || a["deathEpoch"] != "1" {
		t.Fatalf("missing release for this death: %v", d.Output)
	}
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	r := behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionUnknown, Payload: map[string]any{
		"capability": "release_spirit", "self_guid": fallbackGUID(fallbackSelf), "death_epoch": "1",
	}}
	if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &r}); err != nil {
		t.Fatal(err)
	}
	if a := order(fallbackLeader, 5, body).Output["action"]; a != nil {
		t.Fatalf("repeated message replayed an uncertain release: %v", a)
	}
	assertUnchangedPolicyUnknown(t, p.host, behavior.ActionReceipt{
		SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionUnknown,
		Action: map[string]any{"capability": "release_spirit", "selfGuid": fallbackGUID(fallbackSelf), "sessionId": fallbackSession},
	})
}
