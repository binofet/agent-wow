package world

import (
	"context"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// When the closest ambush stand has no walkable floor, an outbound route
// refusal should try the next observed stand before waiting at the anchor.
func TestClearAreaSkipsRefusedAmbushStands(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	delete(o.Targets, fallbackGUID(fallbackNPC))
	o.Players["3"].X = 12
	c := addPatrol(o, 10, 85)
	c.PositionAgeMs = proto.Uint64(100)
	// From the anchor at y=10 only y=44 and y=50 are within the pull
	// lane after leaving 22 yd for the shot. Visit the farther one first.
	walkPatrol(t, p, o, c, 10, 85, 72, 50, 44, 50)
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "stand", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 45, "maxAdvances": 0})
	for i, y := range []float64{22, 28} {
		child := expectPatrolAmbush(t, p, o, fallbackGUID(clearPatrolNPC))
		stand, _ := child["firingPoint"].(map[string]any)
		if stand["y"] != y {
			t.Fatalf("want ambush stand at y=%v, got %+v", y, child)
		}
		if i == 1 {
			// A policy reload must retain the first refusal as well as the
			// current child so the last fallback is the anchor.
			if _, err := p.host.Reload(context.Background(), rangedRouteSource(t, "")+"\n-- second stand", p.host.Status().Revision); err != nil {
				t.Fatal(err)
			}
		}
		c.Y = 44 // The patrol closes into range of the stand.
		c.PositionRevision++
		d := pullAction(t, p, o, "movement_owner")
		owner := "task:" + child["id"].(string)
		settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "acquire", owner, "token")
		o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: owner, RemainingMs: 3000}
		rangedReadReceipt(t, p, pullAction(t, p, o, "instance_entry_status"), rangedStatusReply(o), behavior.ActionConfirmed)
		d = pullAction(t, p, o, "plan_route_leg")
		if leg := d.Output["action"].(map[string]any); leg["y"] != y {
			t.Fatalf("want route to stand at y=%v, got %+v", y, leg)
		}
		rangedReadReceipt(t, p, d, nil, behavior.ActionFailed)
		d = pullAction(t, p, o, "movement_owner")
		if d.Output["action"].(map[string]any)["mode"] != "release" || d.Output["task"].(map[string]any)["reason"] != "route_read_refused" {
			t.Fatalf("want a refused route and release, got %+v", d.Output)
		}
		settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "release", owner, "")
		o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
		c.Y = 50
		c.PositionRevision++
		p.decide(observeSparseEncounter(t, p, o)) // Retire the failed child.
	}
	if child := expectPatrolAmbush(t, p, o, fallbackGUID(clearPatrolNPC)); child["firingPoint"] != nil {
		t.Fatalf("want an ambush from the anchor after both refusals, got %+v", child)
	}
}
