package world

import (
	"context"
	"fmt"
	"strings"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// DMW 16 Dec 06:11-06:55: the healer died with nobody alive able to
// resurrect. By the party-healer rule she waits until the leader instructs a
// release; nobody did, and every plan waited in gather for 44 minutes. The
// leader now orders the release after release_order_ms (60 s), once per death,
// and only while no living member can resurrect.
func TestLeaderOrdersTheReleaseOfAMemberNobodyCanRaise(t *testing.T) {
	run := func(t *testing.T, orderMs string, mutate ...func(o *actionsv1.EncounterObservationResponse)) (map[string]any, []string) {
		t.Helper()
		src := rangedRouteSource(t, "")
		if orderMs != "" {
			src = strings.Replace(src, "release_order_ms=60000", "release_order_ms="+orderMs, 1)
		}
		host, err := behavior.NewSession(context.Background(), fallbackSession, src)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(host.Close)
		p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
		o.Players["3"].X = 12
		dead := o.Players["3"]
		dead.AliveKnown, dead.Alive = true, proto.Bool(false)
		dead.ClassKnown, dead.ClassId = true, 5 // the priest
		for _, f := range mutate {
			f(o)
		}
		p.decide(observeSparseEncounter(t, p, o))
		waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "rel", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 50, "maxAdvances": 0})
		var plan map[string]any
		var bodies []string
		for i := 0; i < 6; i++ {
			d := p.decide(observeSparseEncounter(t, p, o))
			if task, _ := d.Output["task"].(map[string]any); task["kind"] == "clear_area" {
				plan, _ = task["plan"].(map[string]any)
			}
			if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "send_party_message" {
				b, _ := a["body"].(string)
				bodies = append(bodies, b)
			}
		}
		return plan, bodies
	}
	ordered := func(bodies []string) int {
		n := 0
		for _, b := range bodies {
			if strings.HasPrefix(b, "release|") && strings.HasSuffix(b, "|3") {
				n++
			}
		}
		return n
	}
	t.Run("past the wait the leader orders the release once", func(t *testing.T) {
		plan, bodies := run(t, "0")
		if !planHistoryHas(plan, "release_ordered", "") || ordered(bodies) == 0 {
			t.Fatalf("want a release order for the dead priest: %v %+v", bodies, plan)
		}
	})
	t.Run("within the wait no order", func(t *testing.T) {
		plan, bodies := run(t, "")
		if planHistoryHas(plan, "release_ordered", "") || ordered(bodies) != 0 {
			t.Fatalf("want no release order within release_order_ms: %v", bodies)
		}
	})
	t.Run("a living resurrector means no order", func(t *testing.T) {
		plan, bodies := run(t, "0", func(o *actionsv1.EncounterObservationResponse) {
			self := o.Players["4"]
			self.ClassKnown, self.ClassId = true, 2 // the leader is a paladin
		})
		if planHistoryHas(plan, "release_ordered", "") || ordered(bodies) != 0 {
			t.Fatalf("want no release order while a living member can resurrect: %v", bodies)
		}
	})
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
