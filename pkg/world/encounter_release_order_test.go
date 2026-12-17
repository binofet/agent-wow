package world

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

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
	o.Targets[fallbackGUID(fallbackNPC)].X = 45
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

// Khadgar, follow-up to 924: an online resurrector the leader cannot see
// blocks the release, but not forever. After release_unseen_ms unseen the
// leader walks to where it last observed it; still unseen after that walk,
// it no longer blocks and the dead member's release is ordered.
func TestLeaderChecksAnUnseenResurrectorBeforeTheRelease(t *testing.T) {
	src := strings.Replace(strings.Replace(rangedRouteSource(t, ""), "release_order_ms=60000", "release_order_ms=0", 1), "release_unseen_ms=120000", "release_unseen_ms=0", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	o.Players["3"].X = 12
	// The plan's own target stands 35 yd out, off the way to the priest's
	// last spot (930's way check refuses a walk past an unengaged pack).
	o.Targets[fallbackGUID(fallbackNPC)].X = 45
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

// rezCheckRun is TestLeaderChecksAnUnseenResurrectorBeforeTheRelease's
// setup: the leader's healer (3) is dead and a second priest (5), seen at
// (px,py), walks out of sight. edit changes the policy source; setup runs on
// every decision with the decision index; hold keeps the check walk's own
// reads unanswered (so the walk keeps running). It returns the run's plan
// views and the party message bodies.
func rezCheckRun(t *testing.T, edit func(string) string, px, py float32, setup func(i int, o *actionsv1.EncounterObservationResponse), hold bool) (string, []string) {
	t.Helper()
	src := strings.Replace(strings.Replace(rangedRouteSource(t, ""), "release_order_ms=60000", "release_order_ms=0", 1), "release_unseen_ms=120000", "release_unseen_ms=0", 1)
	if edit != nil {
		src = edit(src)
	}
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	o.Players["3"].X = 12
	// The plan's own target stands 35 yd out, off the way to the priest's
	// last spot (930's way check refuses a walk past an unengaged pack).
	o.Targets[fallbackGUID(fallbackNPC)].X = 45
	dead := o.Players["3"]
	dead.AliveKnown, dead.Alive = true, proto.Bool(false)
	dead.ClassKnown, dead.ClassId = true, 5
	o.Party.Group.Members = append(o.Party.Group.Members, &partyv1.Member{Guid: 5, Online: true})
	q := proto.Clone(o.Players["4"]).(*actionsv1.EncounterPlayer)
	q.Guid, q.X, q.Y = 5, px, py
	q.AliveKnown, q.Alive = true, proto.Bool(true)
	q.ClassKnown, q.ClassId = true, 5
	o.Players["5"] = q
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "rel", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 50, "maxAdvances": 0})
	for i := 0; i < 3; i++ {
		p.decide(observeSparseEncounter(t, p, o))
	}
	o.Players["5"].Present = false
	var all string
	var bodies []string
	type held struct {
		id       uint64
		cap, req any
	}
	var pending []held
	refuse := func(id uint64, capability, req any) {
		if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id,
			Outcome: behavior.ActionFailed, Payload: map[string]any{"capability": capability, "policy_request_id": req, "error": "test_refused"}}}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 30; i++ {
		if setup != nil {
			setup(i, o)
		}
		d := p.decide(observeSparseEncounter(t, p, o))
		all += fmt.Sprint(d.Output["task"])
		// A held walk's reads are answered (refused) once it is cancelled.
		released := !hold || strings.Contains(all, "event:rezzer_check_timed_out") || strings.Contains(all, "event:walk_yields_to_defense")
		if released {
			for _, h := range pending {
				refuse(h.id, h.cap, h.req)
			}
			pending = nil
		}
		a, _ := d.Output["action"].(map[string]any)
		switch {
		case a == nil:
		case a["capability"] == "send_party_message" || a["capability"] == "set_raid_mark":
			if b, _ := a["body"].(string); b != "" {
				bodies = append(bodies, b)
			}
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		default: // the walk's own steps end it here (a held walk's, once cancelled)
			id, err := p.host.ReserveAction(d)
			if err != nil {
				t.Fatal(err)
			}
			if released {
				refuse(id, a["capability"], d.Output["actionRequestId"])
			} else {
				pending = append(pending, held{id, a["capability"], d.Output["actionRequestId"]})
			}
		}
		time.Sleep(2 * time.Millisecond)
	}
	return all, bodies
}

// Grommash, review of 930 (3): the look walks only inside the cleared area.
// The priest was last seen 60 yd from every anchor the party reached: it
// counts as checked without a walk, and the release follows.
func TestLeaderSkipsAResurrectorCheckOutsideTheClearedArea(t *testing.T) {
	all, bodies := rezCheckRun(t, nil, 14, 70, nil, false)
	if strings.Contains(all, "event:rezzer_check_walk") || !strings.Contains(all, "reason:outside_cleared_area") {
		t.Fatalf("want no walk outside the cleared area: %s", all[max(0, len(all)-1500):])
	}
	if releaseOrders(bodies, "3") == 0 {
		t.Fatalf("want the release ordered after the unwalked check: %v", bodies)
	}
}

// Grommash, review of 930 (3): nor past a pack. An unengaged hostile 12 yd
// beside the way to the priest's last spot: checked without a walk.
func TestLeaderSkipsAResurrectorCheckPastAPack(t *testing.T) {
	pack := func(i int, o *actionsv1.EncounterObservationResponse) {
		if i > 0 {
			return
		}
		const g = 0xf130002cca000777
		addFallbackTarget(o, g, 0, 1000)
		q := o.Targets[fallbackGUID(g)]
		q.FactionTemplateHostileToSelf = proto.Bool(true)
		q.LevelKnown, q.Level = true, proto.Uint32(60)
		q.X, q.Y, q.Z = 22, 36, 10
		q.Protected = true
	}
	all, bodies := rezCheckRun(t, nil, 10, 38, pack, false)
	if strings.Contains(all, "event:rezzer_check_walk") || !strings.Contains(all, "reason:way_blocked") {
		t.Fatalf("want no walk past the pack: %s", all[max(0, len(all)-1500):])
	}
	if releaseOrders(bodies, "3") == 0 {
		t.Fatalf("want the release ordered after the unwalked check: %v", bodies)
	}
}

// Grommash, review of 930 (2): the look is bounded. A walk still running at
// rez_check_ms is cancelled; it counts as checked and the release follows.
func TestLeaderBoundsAResurrectorCheckWalk(t *testing.T) {
	all, bodies := rezCheckRun(t, func(s string) string { return strings.Replace(s, "rez_check_ms=30000,", "rez_check_ms=40,", 1) }, 14, 30, nil, true)
	if !strings.Contains(all, "event:rezzer_check_walk") || !strings.Contains(all, "event:rezzer_check_timed_out") {
		t.Fatalf("want the running check walk cancelled at its bound: %s", all[max(0, len(all)-1500):])
	}
	if releaseOrders(bodies, "3") == 0 {
		t.Fatalf("want the release ordered after the timed-out check: %v", bodies)
	}
}

// Grommash, review of 930 (1): the look yields when the party fights.
func TestLeaderResurrectorCheckYieldsToDefense(t *testing.T) {
	fight := func(i int, o *actionsv1.EncounterObservationResponse) {
		if i == 8 {
			o.Players["4"].CombatKnown, o.Players["4"].InCombat = true, true
		}
	}
	all, _ := rezCheckRun(t, nil, 14, 30, fight, true)
	if !strings.Contains(all, "event:rezzer_check_walk") || !strings.Contains(all, "kind:rez_check") || !strings.Contains(all, "event:walk_yields_to_defense") {
		t.Fatalf("want the check walk to yield to the fight: %s", all[max(0, len(all)-1500):])
	}
}

// The shared way check lets a body already standing inside a pack's radius
// walk on, as long as it never gets closer to that pack: the plan's target
// 20 yd from the leader, the priest's last spot away from it.
func TestLeaderChecksAResurrectorAwayFromAPackItStandsBeside(t *testing.T) {
	near := func(i int, o *actionsv1.EncounterObservationResponse) {
		if i == 0 {
			o.Targets[fallbackGUID(fallbackNPC)].X = 30
		}
	}
	all, _ := rezCheckRun(t, nil, 4, 34, near, false)
	if !strings.Contains(all, "event:rezzer_check_walk") || strings.Contains(all, "reason:way_blocked") {
		t.Fatalf("want the walk away from the pack allowed: %s", all[max(0, len(all)-1500):])
	}
}

// Restore a leader's gather while two potential rescuers are out of sight.
// Only one of them has an observed spot on this visit.
func TestResurrectorCheckAcrossRestores(t *testing.T) {
	member := func(o *actionsv1.EncounterObservationResponse) {
		for _, g := range []uint64{5, 6} {
			o.Party.Group.Members = append(o.Party.Group.Members, &partyv1.Member{Guid: g, Online: true})
			q := proto.Clone(o.Players["4"]).(*actionsv1.EncounterPlayer)
			q.Guid, q.ClassKnown, q.ClassId = g, true, 5
			q.PositionKnown, q.X, q.Y = g == 6, 14, 30
			o.Players[fallbackGUID(g)] = q
		}
	}
	outOfSight := func(i int, o *actionsv1.EncounterObservationResponse) {
		o.Players["5"].Present, o.Players["6"].Present = false, false
	}
	previous := func(t *testing.T) (*behavior.SessionRestore, map[string]any) {
		t.Helper()
		p, _, _ := releaseRun(t, "", 2, nil, member, func(i int, o *actionsv1.EncounterObservationResponse) {
			if i > 0 {
				outOfSight(i, o)
			}
		})
		st, err := p.host.State(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		cp := st.Checkpoint
		tasks := cp["data"].(map[string]any)["tasks"].(map[string]any)["data"].(map[string]any)
		tasks["releaseClock"] = float64(3600000)
		tasks["rezUnseen"] = map[string]any{"5": float64(3450000), "6": float64(3450000)}
		return &behavior.SessionRestore{Checkpoint: cp, FromSessionID: "earlier"}, tasks
	}
	t.Run("clock restart keeps elapsed time and checks the member with a spot", func(t *testing.T) {
		restore, _ := previous(t)
		_, plan, bodies := releaseRun(t, "0", 1, restore, member, outOfSight)
		if !planHistoryHas(plan, "rezzer_check_walk", "") || releaseOrders(bodies, "3") != 0 {
			t.Fatalf("want a walk before release despite one rescuer without coordinates: %v %v", bodies, plan)
		}
	})
	t.Run("seeing the rescuer without coordinates starts a fresh wait", func(t *testing.T) {
		restore, tasks := previous(t)
		tasks["rezChecked"] = map[string]any{"6": float64(3500000)}
		tasks["releaseClock"] = float64(0)
		tasks["rezUnseen"] = map[string]any{"5": float64(-150000), "6": float64(-150000)}
		_, plan, bodies := releaseRun(t, "0", 3, restore, member, func(i int, o *actionsv1.EncounterObservationResponse) {
			outOfSight(i, o)
			o.Players["6"].Present, o.Players["6"].PositionKnown = i == 0, false
		})
		if planHistoryHas(plan, "rezzer_check_walk", "") || releaseOrders(bodies, "3") != 0 {
			t.Fatalf("used a previous check after seeing a living priest: %v %v", bodies, plan)
		}
	})
	t.Run("another visit discards positions and checks", func(t *testing.T) {
		restore, tasks := previous(t)
		tasks["releaseVisit"] = "999"
		tasks["releaseClock"] = float64(0)
		tasks["rezUnseen"] = map[string]any{"5": float64(-150000), "6": float64(-150000)}
		_, plan, bodies := releaseRun(t, "0", 3, restore, member, outOfSight)
		if planHistoryHas(plan, "rezzer_check_walk", "") || releaseOrders(bodies, "3") != 0 {
			t.Fatalf("new visit inherited a previous visit's last sighting: %v %v", bodies, plan)
		}
	})
}
