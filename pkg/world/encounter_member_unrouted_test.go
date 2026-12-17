package world

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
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

// Grommash, review of 954 (B): walkable points are random navmesh with no
// clearances. The step goes to a point clear of an unengaged pack's reach
// and, with none, the rung ends without a step.
func TestWalkableStepKeepsOutOfAnUnengagedPacksReach(t *testing.T) {
	run := func(t *testing.T, pts []any) (behavior.Decision, map[string]any) {
		p, o := regainFloorPolicy(t)
		delete(o.Targets, fallbackGUID(fallbackNPC))
		self := o.Players["4"]
		const pack = 0xf130002cca000777
		addFallbackTarget(o, pack, 0, 1000)
		c := o.Targets[fallbackGUID(pack)]
		c.X, c.Y, c.Z = self.X+30, self.Y, self.Z
		c.FactionTemplateHostileToSelf = proto.Bool(true)
		c.LevelKnown, c.Level = true, proto.Uint32(60)
		p.decide(observeSparseEncounter(t, p, o))
		waitTaskCommand(t, p, map[string]any{"task": "regain_floor", "id": "walk-pack", "walkable": map[string]any{"radius": 30}})
		d := p.decide(observeSparseEncounter(t, p, o))
		if a, _ := d.Output["action"].(map[string]any); a == nil || a["capability"] != "walkable_points" {
			t.Fatalf("want a walkable read: %+v", d.Output)
		}
		settleFlightpointDecision(t, p, d, behavior.ActionConfirmed, map[string]any{"points": pts})
		var task map[string]any
		for i := 0; i < 3; i++ {
			d = p.decide(observeSparseEncounter(t, p, o))
			task = taskStatus(t, d.Output)
			if d.Output["action"] != nil || task["phase"] == "complete" {
				break
			}
		}
		return d, task
	}
	at := func(x, y float64) map[string]any { return map[string]any{"x": x, "y": y, "z": float64(10)} }
	t.Run("takes the clear point", func(t *testing.T) {
		// Self at (10,10); the pack at (40,10). (35,10) is in its reach, (-15,10) is not.
		d, task := run(t, []any{at(35, 10), at(-15, 10)})
		a, _ := d.Output["action"].(map[string]any)
		if a == nil || a["capability"] != "move_body" {
			t.Fatalf("want a step: %+v %+v", d.Output["action"], task)
		}
		if x, _ := a["x"].(float64); x > 10 {
			t.Fatalf("want the step away from the pack, toward (-15,10): %+v", a)
		}
	})
	t.Run("only the pack's point", func(t *testing.T) {
		d, task := run(t, []any{at(35, 10)})
		if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "move_body" {
			t.Fatalf("want no step into the pack's reach: %+v", a)
		}
		if task["reason"] != "no_safe_walkable_point" && task["result"] != "no_safe_walkable_point" && !strings.Contains(fmt.Sprint(task), "no_safe_walkable_point") {
			t.Fatalf("want the rung ended no_safe_walkable_point: %+v", task)
		}
	})
}

// Grommash, review of 954 (A, D): with a safe party the ladder relogs, and a
// member still stuck after its relog (a new visit, same ledge) does not relog
// again: one relog per body per relog gap.
func TestStuckMemberRelogsOncePerGap(t *testing.T) {
	src := strings.Replace(rangedRouteSource(t, ""), "M.unrouted_tuning={start_ms=20000,rung_ms=15000,", "M.unrouted_tuning={start_ms=0,rung_ms=0,", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, pullBackObservation()
	o.Players["3"].X, o.Players["3"].Y = 200, 10
	for _, pl := range o.Players {
		pl.CombatKnown, pl.InCombat = true, false
	}
	o.Navigation.BodyMovementSupported = true
	o.Navigation.OwnerGuid = 3
	o.Navigation.Phase = "last_seen_follow_replan_wait"
	// Standing still on the ledge: its anchor is witnessed every tick.
	self := o.Players["4"]
	self.MovementKnown, self.Moving = true, false
	self.PositionRevision = 16
	relogs := 0
	for i := 0; i < 80; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		a, _ := d.Output["action"].(map[string]any)
		if a == nil {
			continue
		}
		if a["capability"] == "self_relog" {
			relogs++
			if a["reason"] != "unroutable_to_leader" {
				t.Fatalf("want the unrouted relog: %+v", a)
			}
			settleFlightpointDecision(t, p, d, behavior.ActionSettledUnverified, map[string]any{})
			o.VisitId++ // re-entered, still on the ledge
			continue
		}
		settleSignal(t, p, d, behavior.ActionSettledUnverified)
	}
	if relogs != 1 {
		t.Fatalf("want exactly one relog in the gap, got %d", relogs)
	}
}

// Grommash, review of 954 (C): a member that is moving is not stuck, whatever
// phase its follow reports between route plans.
func TestMovingMemberDoesNotClimbTheLadder(t *testing.T) {
	src := strings.Replace(rangedRouteSource(t, ""), "M.unrouted_tuning={start_ms=20000,rung_ms=15000,", "M.unrouted_tuning={start_ms=50,rung_ms=0,", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, pullBackObservation()
	o.Players["3"].X, o.Players["3"].Y = 200, 10
	o.Navigation.OwnerGuid = 3
	o.Navigation.Phase = "last_seen_follow_replan_wait"
	self := o.Players["4"]
	steps := 0
	for i := 0; i < 12; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		if task, _ := d.Output["task"].(map[string]any); task["kind"] == "regain_floor" {
			steps++
		}
		if a, _ := d.Output["action"].(map[string]any); a != nil {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
		time.Sleep(20 * time.Millisecond)
		self.X += 6 // walking toward the leader
		self.PositionRevision++
	}
	if steps > 2 {
		t.Fatalf("want no ladder while the member walks on, got %d regain_floor ticks", steps)
	}
}

// Grommash, re-review of 954: the ladder's own steps along a ledge (no closer
// to the leader) are not progress; the ladder still climbs to its relog rung
// and the published routeFault.
func TestLadderStepsAlongALedgeStillReachTheRouteFault(t *testing.T) {
	src := strings.Replace(rangedRouteSource(t, ""), "M.unrouted_tuning={start_ms=20000,rung_ms=15000,", "M.unrouted_tuning={start_ms=0,rung_ms=0,", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, pullBackObservation()
	o.Players["3"].X, o.Players["3"].Y = 200, 10
	o.Navigation.OwnerGuid = 3
	o.Navigation.Phase = "last_seen_follow_replan_wait"
	self := o.Players["4"]
	for i := 0; i < 24; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		if a, _ := d.Output["action"].(map[string]any); a != nil {
			if a["capability"] == "walkable_points" {
				// The step lands 10 yd along the ledge: no closer to the leader.
				self.Y += 10
				self.PositionRevision++
			}
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
	}
	st, err := p.host.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	tasks, _ := st.Checkpoint["data"].(map[string]any)["tasks"].(map[string]any)
	data, _ := tasks["data"].(map[string]any)
	if data["routeFault"] == nil {
		t.Fatalf("want the ladder to reach its routeFault despite its own steps: %v", data["unrouted"])
	}
}
