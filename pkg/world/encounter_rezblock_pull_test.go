package world

import (
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
	"google.golang.org/protobuf/proto"
)

// A dead member holds every pull. When the healer reports that the corpse
// approach is blocked ("rezblock|<patient>|<blocker>", support.lua), the
// leader's plan pulls the named blocker first instead of waiting forever.
// DMW 2026-12-16 04:22-04:30: Arlen's corpse approach was refused 1,841 times.
func TestLeaderPlanPullsTheHealersNamedRezBlocker(t *testing.T) {
	const healer = uint64(5)
	blocker := uint64(0xf130002cca000234)
	run := func(t *testing.T, mutate func(o *actionsv1.EncounterObservationResponse)) map[string]any {
		t.Helper()
		p, o := startLeaderPlan(t, map[string]any{"task": "clear_area", "id": "rez", "markIcon": 0, "areaYards": 50, "maxAdvances": 0})
		o.Party.Group.Members = append(o.Party.Group.Members, &partyv1.Member{Guid: healer, Online: true})
		o.Players["5"] = fallbackPlayer(healer)
		h := o.Players["5"]
		h.PositionKnown, h.MovementKnown, h.X, h.Y, h.Z = true, true, 12, 10, 10
		dead := o.Players["3"]
		dead.X, dead.AliveKnown, dead.Alive = 12, true, proto.Bool(false)
		// The blocker stands farther than the nearest target.
		addFallbackTarget(o, blocker, 0, 1000)
		b := o.Targets[fallbackGUID(blocker)]
		b.FactionTemplateHostileToSelf = proto.Bool(true)
		b.LevelKnown, b.Level = true, proto.Uint32(60)
		b.X, b.Y, b.Z = 10, 42, o.Targets[fallbackGUID(fallbackNPC)].Z
		if mutate != nil {
			mutate(o)
		}
		withFields(o)
		var plan map[string]any
		for i := 0; i < 6; i++ {
			d := p.decide(observeSparseEncounter(t, p, o))
			if task, _ := d.Output["task"].(map[string]any); task["kind"] == "clear_area" {
				plan, _ = task["plan"].(map[string]any)
			}
		}
		if plan == nil {
			t.Fatal("no plan status")
		}
		return plan
	}
	message := func(sender uint64, body string) func(o *actionsv1.EncounterObservationResponse) {
		return func(o *actionsv1.EncounterObservationResponse) {
			o.Party.Messages = []*actionsv1.PartyAddonMessage{{SenderGuid: sender, Sequence: 1, Body: body}}
		}
	}
	rezblock := "rezblock|3|" + fallbackGUID(blocker)
	t.Run("without a report the dead member holds the pull", func(t *testing.T) {
		plan := run(t, nil)
		if u, _ := plan["unready"].(map[string]any); u == nil || u["guid"] != "3" || plan["stage"] == "survey" {
			t.Fatalf("want the plan waiting on the dead member: %+v", plan)
		}
	})
	t.Run("the healer's report pulls the named blocker first", func(t *testing.T) {
		plan := run(t, message(healer, rezblock))
		if !planHistoryHas(plan, "rezblock_pull", "") || plan["unready"] != nil || plan["targetGuid"] != fallbackGUID(blocker) {
			t.Fatalf("want the blocker %s pulled first: %+v", fallbackGUID(blocker), plan)
		}
	})
	// Khadgar, 918 review: a corpse by its blocker lies well outside the
	// 10 yd gather radius. Away from the anchor, the dead patient still
	// holds the pull, and the report still pulls the blocker.
	corpseFar := func(o *actionsv1.EncounterObservationResponse) { o.Players["3"].X = 40 }
	t.Run("a corpse 30 yd out still holds the pull", func(t *testing.T) {
		plan := run(t, corpseFar)
		if u, _ := plan["unready"].(map[string]any); u == nil || u["guid"] != "3" || u["reason"] != "not_rested" || plan["stage"] == "survey" {
			t.Fatalf("want the plan waiting on the far dead member: %+v", plan)
		}
	})
	t.Run("a corpse 30 yd out: the report pulls the blocker", func(t *testing.T) {
		plan := run(t, func(o *actionsv1.EncounterObservationResponse) { corpseFar(o); message(healer, rezblock)(o) })
		if !planHistoryHas(plan, "rezblock_pull", "") || plan["unready"] != nil || plan["targetGuid"] != fallbackGUID(blocker) {
			t.Fatalf("want the blocker pulled for the far corpse: %+v", plan)
		}
	})
	t.Run("a non-member's report is ignored", func(t *testing.T) {
		plan := run(t, message(77, rezblock))
		if planHistoryHas(plan, "rezblock_pull", "") || plan["rezBlocked"] != nil {
			t.Fatalf("want no reaction to a non-member: %+v", plan)
		}
	})
	t.Run("an unpullable blocker keeps the wait and says why", func(t *testing.T) {
		plan := run(t, func(o *actionsv1.EncounterObservationResponse) {
			message(healer, rezblock)(o)
			o.Targets[fallbackGUID(blocker)].Attackable = false
		})
		rb, _ := plan["rezBlocked"].(map[string]any)
		if planHistoryHas(plan, "rezblock_pull", "") || rb == nil || rb["reason"] != "blocker_not_pullable" || rb["blockerGuid"] != fallbackGUID(blocker) {
			t.Fatalf("want a visible blocker_not_pullable wait: %+v", plan)
		}
	})
	t.Run("another member down keeps the wait", func(t *testing.T) {
		plan := run(t, func(o *actionsv1.EncounterObservationResponse) {
			message(healer, rezblock)(o)
			o.Players["5"].AliveKnown, o.Players["5"].Alive = true, proto.Bool(false)
		})
		rb, _ := plan["rezBlocked"].(map[string]any)
		if planHistoryHas(plan, "rezblock_pull", "") || rb == nil || rb["reason"] != "other_member_down" {
			t.Fatalf("want other_member_down: %+v", plan)
		}
	})
}
