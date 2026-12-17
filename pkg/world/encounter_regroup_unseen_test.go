package world

import (
	"context"
	"strings"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// DMW 16 Dec 16:33: the tank was revived at the entrance, 500 yd from the
// party; neither saw the other and the plan gathered at the entrance for
// ever. A leader that observes no party member for regroup_unseen_ms walks
// to where the party was last seen and anchors there.
func TestLeaderPlanWalksToThePartyItCannotSee(t *testing.T) {
	walk, plan := regroupAfter(t, func(o *actionsv1.EncounterObservationResponse) {})
	if walk == nil {
		t.Fatalf("want the leader to walk back to the unseen party: %+v", plan)
	}
	dest, _ := walk["destination"].(map[string]any)
	if x, _ := dest["x"].(float64); x < 11 || x > 13 {
		t.Fatalf("want the walk to the party's last-known spot (12,10): %v", walk)
	}
	if !planHistoryHas(plan, "regroup_walk", "") {
		t.Fatalf("want the regroup noted: %+v", plan)
	}
}

// Grommash, review of 952: a member seen only dead is no regroup point (the
// corpse pile), and a sighting from another visit of the map is stale.
func TestLeaderPlanRegroupIgnoresBodiesAndOtherVisits(t *testing.T) {
	t.Run("dead member", func(t *testing.T) {
		walk, plan := regroupAfter(t, func(o *actionsv1.EncounterObservationResponse) {
			o.Players["3"].AliveKnown, o.Players["3"].Alive = true, proto.Bool(false)
		})
		if walk != nil {
			t.Fatalf("want no walk to a member seen only dead: %v %+v", walk, plan)
		}
	})
	t.Run("ghost member", func(t *testing.T) {
		walk, plan := regroupAfter(t, func(o *actionsv1.EncounterObservationResponse) {
			o.Players["3"].PlayerFlags = 0x10
		})
		if walk != nil {
			t.Fatalf("want no walk to a ghost: %v %+v", walk, plan)
		}
	})
	// Grommash, 952: seen alive, then seen dead there, then out of view.
	t.Run("member seen dead after the sighting", func(t *testing.T) {
		walk, plan := regroupAfter(t, func(o *actionsv1.EncounterObservationResponse) {
			o.Players["3"].AliveKnown, o.Players["3"].Alive = true, proto.Bool(true)
		}, func(o *actionsv1.EncounterObservationResponse) {
			o.Players["3"].Alive = proto.Bool(false)
		})
		if walk != nil {
			t.Fatalf("want no walk to a member since seen dead: %v %+v", walk, plan)
		}
	})
	t.Run("other visit", func(t *testing.T) {
		walk, plan := regroupAfter(t, nil)
		if walk != nil {
			t.Fatalf("want no walk to a sighting from another visit: %v %+v", walk, plan)
		}
	})
}

// regroupAfter: the leader sees member 3 at (12,10) (seen adjusts it first),
// then is moved to (200,10) and sees nobody. A nil seen moves the leader into
// a new visit of the same map instead.
func regroupAfter(t *testing.T, seen func(*actionsv1.EncounterObservationResponse), then ...func(*actionsv1.EncounterObservationResponse)) (map[string]any, map[string]any) {
	t.Helper()
	src := strings.Replace(rangedRouteSource(t, ""), "regroup_unseen_ms=20000", "regroup_unseen_ms=0", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	delete(o.Targets, fallbackGUID(fallbackNPC))
	o.Players["3"].X, o.Players["3"].Y = 12, 10
	o.Players["3"].AliveKnown, o.Players["3"].Alive = true, proto.Bool(true)
	if seen != nil {
		seen(o)
	}
	p.decide(observeSparseEncounter(t, p, o)) // the party seen at (12,10)
	for _, f := range then {
		f(o)
		p.decide(observeSparseEncounter(t, p, o))
	}
	// Revived far away: the leader no longer sees any member.
	o.Players["4"].X, o.Players["4"].Y = 200, 10
	o.Players["3"].Present = false
	if seen == nil {
		o.VisitId++
	}
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "rg", "spellId": 3018, "settleMs": 0, "markIcon": 0, "maxAdvances": 0})
	var walk, plan map[string]any
	for i := 0; i < 8 && walk == nil; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		task, _ := d.Output["task"].(map[string]any)
		if x, _ := task["plan"].(map[string]any); x != nil {
			plan = x
		}
		if task["kind"] == "go_to" {
			walk = task
		}
		if a, _ := d.Output["action"].(map[string]any); a != nil && (a["capability"] == "send_party_message" || a["capability"] == "set_raid_mark") {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
	}
	return walk, plan
}

// A leader that still sees a member does not walk off: the ordinary gather
// handles stragglers.
func TestLeaderPlanSeeingAMemberDoesNotRegroupWalk(t *testing.T) {
	src := strings.Replace(rangedRouteSource(t, ""), "regroup_unseen_ms=20000", "regroup_unseen_ms=0", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	delete(o.Targets, fallbackGUID(fallbackNPC))
	o.Players["3"].X, o.Players["3"].Y = 60, 10
	o.Players["3"].AliveKnown, o.Players["3"].Alive = true, proto.Bool(true)
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "rg", "spellId": 3018, "settleMs": 0, "markIcon": 0, "maxAdvances": 0})
	for i := 0; i < 8; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		task, _ := d.Output["task"].(map[string]any)
		if x, _ := task["plan"].(map[string]any); x != nil && planHistoryHas(x, "regroup_walk", "") {
			t.Fatalf("want no regroup walk while a member is seen: %+v", x)
		}
		if a, _ := d.Output["action"].(map[string]any); a != nil && (a["capability"] == "send_party_message" || a["capability"] == "set_raid_mark") {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
	}
}

// Grommash, review of 952: the leader's own death forgets the sighting; a
// living member seen after the rez is where it walks (the 16:33 case).
func TestLeaderPlanRegroupsOnTheSightingAfterItsRez(t *testing.T) {
	src := strings.Replace(rangedRouteSource(t, ""), "regroup_unseen_ms=20000", "regroup_unseen_ms=0", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	delete(o.Targets, fallbackGUID(fallbackNPC))
	me, m := o.Players["4"], o.Players["3"]
	m.AliveKnown, m.Alive = true, proto.Bool(true)
	m.X, m.Y = 12, 10
	p.decide(observeSparseEncounter(t, p, o)) // seen at (12,10)
	me.AliveKnown, me.Alive = true, proto.Bool(false)
	m.Present = false
	p.decide(observeSparseEncounter(t, p, o)) // the leader died: forgotten
	me.Alive = proto.Bool(true)
	me.X, me.Y = 200, 10
	m.Present = true
	m.X, m.Y = 150, 10
	p.decide(observeSparseEncounter(t, p, o)) // revived; a living member at (150,10)
	m.Present = false
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "rg", "spellId": 3018, "settleMs": 0, "markIcon": 0, "maxAdvances": 0})
	var walk map[string]any
	for i := 0; i < 8 && walk == nil; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		if task, _ := d.Output["task"].(map[string]any); task["kind"] == "go_to" {
			walk = task
		}
		if a, _ := d.Output["action"].(map[string]any); a != nil && (a["capability"] == "send_party_message" || a["capability"] == "set_raid_mark") {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
	}
	dest, _ := walk["destination"].(map[string]any)
	if x, _ := dest["x"].(float64); walk == nil || x < 149 || x > 151 {
		t.Fatalf("want the walk to the member seen after the rez (150,10): %v", walk)
	}
}
