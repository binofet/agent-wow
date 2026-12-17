package world

import (
	"context"
	"strings"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// DMW 16 Dec 17:21: a boss portal left Arlen on a ledge off the mesh; her
// follow reported "first contact does not connect" for 17 min while the
// party waited. A member whose follow keeps failing climbs its own ladder:
// floor survey, walkable steps, one relog, then a published routeFault.
func TestMemberWithAFailingFollowClimbsItsOwnRecoveryLadder(t *testing.T) {
	src := strings.Replace(rangedRouteSource(t, ""), "M.unrouted_tuning={start_ms=20000,rung_ms=15000,", "M.unrouted_tuning={start_ms=0,rung_ms=0,", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, pullBackObservation()
	o.Players["3"].X, o.Players["3"].Y = 200, 10 // the leader, far away
	o.Navigation.OwnerGuid = 3
	o.Navigation.Phase = "last_seen_follow_replan_wait"
	var phases []string
	for i := 0; i < 16; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		task, _ := d.Output["task"].(map[string]any)
		id, _ := task["id"].(string)
		if ph, _ := task["phase"].(string); strings.HasPrefix(id, "unrouted.") && strings.HasPrefix(ph, "regaining_floor_") {
			phases = append(phases, strings.TrimPrefix(ph, "regaining_floor_"))
		}
		// Each rung finds no way back.
		if a, _ := d.Output["action"].(map[string]any); a != nil {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
	}
	// The relog rung needs a safe party (relog_party_safe); refused here, the
	// ladder keeps cycling and says why.
	want := []string{"survey", "walkable", "walkable", "survey", "walkable"}
	if len(phases) < len(want) {
		t.Fatalf("want the ladder %v, got %v", want, phases)
	}
	for i, w := range want {
		if phases[i] != w {
			t.Fatalf("want rung %d %s, got %v", i+1, w, phases)
		}
	}
	st, err := p.host.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	tasks, _ := st.Checkpoint["data"].(map[string]any)["tasks"].(map[string]any)
	data, _ := tasks["data"].(map[string]any)
	fault, _ := data["routeFault"].(map[string]any)
	if fault == nil || fault["relogBlocked"] == nil {
		t.Fatalf("want a published routeFault naming why it did not relog: %v %v", fault, data["unrouted"])
	}
}

// A member whose follow works, or whose leader is near, does nothing.
func TestMemberNearItsLeaderDoesNotClimbTheLadder(t *testing.T) {
	src := strings.Replace(rangedRouteSource(t, ""), "M.unrouted_tuning={start_ms=20000,rung_ms=15000,", "M.unrouted_tuning={start_ms=0,rung_ms=0,", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, pullBackObservation()
	o.Navigation.OwnerGuid = 3
	o.Navigation.Phase = "last_seen_follow_replan_wait" // leader 10 yd away
	for i := 0; i < 6; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		if task, _ := d.Output["task"].(map[string]any); task["kind"] == "regain_floor" {
			t.Fatalf("want no ladder beside the leader: %v", task)
		}
	}
}
