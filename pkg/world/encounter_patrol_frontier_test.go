package world

import (
	"testing"

	"google.golang.org/protobuf/proto"
)

// DMW run 3b, 15 Dec 2026: two Ironbark Protectors patrol a ring 32 yd from
// the entrance anchor. Every advance route crossed their observed path, so
// clear_area skipped all 25 frontier candidates and ended with
// nothing_left_to_advance_toward while the patrols and everything behind
// them stayed alive. A live, pullable patrol whose path blocks the advance is
// pulled from the anchor first, like a creature whose aggro range blocks it.
func TestLeaderPlanPullsThePatrolWhosePathBlocksTheAdvance(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)].X = 110
	o.Players["3"].X = 12
	patrol := uint64(0xf130002c37000003)
	addFallbackTarget(o, patrol, 0, 1000)
	walker := o.Targets[fallbackGUID(patrol)]
	walker.FactionTemplateHostileToSelf = proto.Bool(true)
	walker.LevelKnown, walker.Level = true, proto.Uint32(60)
	// Observed walking a path 37 yd north of the anchor, just outside its
	// danger band, then away.
	for _, y := range []float32{60, 53, 47, 53, 60} {
		walker.X, walker.Y, walker.Z = 10, y, 10
		walker.PositionRevision++
		p.decide(observeSparseEncounter(t, p, o))
	}
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 1})
	d := p.decide(observeSparseEncounter(t, p, o))
	plan := settleAdvanceRoute(t, p, o, d, [3]float64{10, 10, 10}, [3]float64{10, 80, 10}, [3]float64{110, 80, 10})
	if plan["advanceTo"] != nil {
		t.Fatalf("advanced across the observed patrol path: %+v", plan)
	}
	if plan["frontierPull"] != fallbackGUID(patrol) || plan["phase"] != "pulling_frontier_blocker" {
		t.Fatalf("want the patrol whose path blocks the advance chosen for a pull: %+v", plan)
	}
}
