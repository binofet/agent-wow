package world

import (
	"context"
	"strings"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// Live in Dire Maul West, clear_area plans with areaYards 50 ended while live
// packs and pylon guards 55-180 yd away were visible to the leader. A hostile
// observed outside the area is the frontier: the plan advances toward it.
func TestClearAreaAdvancesTowardAHostileObservedBeyondTheArea(t *testing.T) {
	p, o, d := advancePlan(t, 100, map[string]any{"areaYards": 50}) // 90 yd east of the anchor
	if plan := planOf(t, d.Output); plan["result"] != nil || plan["targetGuid"] != fallbackGUID(fallbackNPC) {
		t.Fatalf("want an advance toward the hostile at 90 yd, not an end: %+v", plan)
	}
	plan := settleAdvanceRoute(t, p, o, d, [3]float64{10, 10, 10}, [3]float64{100, 10, 10})
	to, _ := plan["advanceTo"].(map[string]any)
	if plan["phase"] != "advancing_anchor" || to == nil || to["x"].(float64) <= 10 {
		t.Fatalf("want the anchor advanced toward the hostile: %+v", plan)
	}
}

// With no observed hostile at all and exploring turned off
// (explore_when_empty=false), the plan ends as before.
func TestClearAreaEndsWhenNoHostileIsObserved(t *testing.T) {
	p, o := noExplorePolicy(t), leaderPlanObservation()
	delete(o.Targets, fallbackGUID(fallbackNPC))
	o.Players["3"].X = 12
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 50, "maxAdvances": 3})
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if plan := planOf(t, out); out["action"] != nil || plan["result"] != "nothing_left_to_advance_toward" {
		t.Fatalf("want the plan to end with nothing observed: %+v", out)
	}
}

// An objective entry (a pylon guard) is the frontier over nearer plain trash.
func TestClearAreaFrontierPrefersObjectiveEntries(t *testing.T) {
	for _, prefer := range []bool{true, false} {
		src := strings.Replace(rangedRouteSource(t, ""), "{entry=11480,mapId=429}", "{entry=11480,mapId=0}", 1)
		if !prefer {
			src = strings.Replace(src, "frontier_prefer_objectives=true", "frontier_prefer_objectives=false", 1)
		}
		host, err := behavior.NewSession(context.Background(), fallbackSession, src)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(host.Close)
		p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
		o.Targets[fallbackGUID(fallbackNPC)].X = 80 // plain trash, 70 yd east
		o.Players["3"].X = 12
		guard := uint64(0xf130002cd8000002)
		addFallbackTarget(o, guard, 0, 1000)
		g := o.Targets[fallbackGUID(guard)]
		g.Entry, g.X, g.Y, g.Z = 11480, -110, 10, 10 // Arcane Aberration, 120 yd west
		g.FactionTemplateHostileToSelf = proto.Bool(true)
		g.LevelKnown, g.Level = true, proto.Uint32(60)
		p.decide(observeSparseEncounter(t, p, o))
		waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 50, "maxAdvances": 1})
		d := p.decide(observeSparseEncounter(t, p, o))
		want := fallbackGUID(guard)
		if !prefer {
			want = fallbackGUID(fallbackNPC)
		}
		if plan := planOf(t, d.Output); plan["targetGuid"] != want {
			t.Fatalf("prefer=%v: want frontier %s: %+v", prefer, want, plan)
		}
	}
}
