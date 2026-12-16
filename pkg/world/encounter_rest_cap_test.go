package world

import (
	"context"
	"strings"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// Joel's rule: the next pull within 60 s of combat end. DMW 16 Dec
// 02:50:21-02:52:10, the clear held 109 s for the healer's mana alone. After
// rest_cap_ms the plan pulls anyway, preferring a target without pack mates.
func TestClearAreaRestNeverHoldsThePullPastTheCap(t *testing.T) {
	run := func(t *testing.T, restCap string) (map[string]any, string) {
		t.Helper()
		src := rangedRouteSource(t, "")
		if restCap != "" {
			src = strings.Replace(src, "rest_cap_ms=30000", "rest_cap_ms="+restCap, 1)
		}
		host, err := behavior.NewSession(context.Background(), fallbackSession, src)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(host.Close)
		p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
		o.Players["3"].X = 12
		// The healer is low on mana.
		healer := o.Players["3"]
		healer.PowerKnown, healer.PowerType, healer.Power, healer.MaxPower = true, 0, 100, 1000
		// The nearer target has two pack mates; a lone one stands farther.
		npc := o.Targets[fallbackGUID(fallbackNPC)]
		for i, q := range [][2]float32{{33, 12}, {30, 14}} {
			g := uint64(0xf130002c37000010) + uint64(i)
			addFallbackTarget(o, g, 0, 1000)
			m := o.Targets[fallbackGUID(g)]
			m.FactionTemplateHostileToSelf = proto.Bool(true)
			m.LevelKnown, m.Level = true, proto.Uint32(60)
			m.X, m.Y, m.Z = q[0], q[1], npc.Z
		}
		lone := uint64(0xf130002c37000020)
		addFallbackTarget(o, lone, 0, 1000)
		l := o.Targets[fallbackGUID(lone)]
		l.FactionTemplateHostileToSelf = proto.Bool(true)
		l.LevelKnown, l.Level = true, proto.Uint32(60)
		l.X, l.Y, l.Z = 10, 42, npc.Z
		p.decide(observeSparseEncounter(t, p, o))
		waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "rest", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 50, "maxAdvances": 0})
		var plan map[string]any
		for i := 0; i < 6; i++ {
			d := p.decide(observeSparseEncounter(t, p, o))
			if task, _ := d.Output["task"].(map[string]any); task["kind"] == "clear_area" {
				plan, _ = task["plan"].(map[string]any)
			}
		}
		return plan, fallbackGUID(lone)
	}
	t.Run("default cap still rests", func(t *testing.T) {
		plan, _ := run(t, "")
		if plan == nil || planHistoryHas(plan, "rest_cap_pull", "") {
			t.Fatalf("want no capped pull within the default 30 s: %+v", plan)
		}
		u, _ := plan["unready"].(map[string]any)
		if u == nil || u["reason"] != "not_rested" {
			t.Fatalf("want the plan waiting for rest: %+v", plan)
		}
	})
	t.Run("past the cap the plan pulls a lone target", func(t *testing.T) {
		plan, lone := run(t, "0")
		if !planHistoryHas(plan, "rest_cap_pull", "") || plan["unready"] != nil {
			t.Fatalf("want the pull no longer held for rest: %+v", plan)
		}
		if plan["stage"] != "survey" || plan["targetGuid"] != lone {
			t.Fatalf("want the lone target %s first: %+v", lone, plan)
		}
	})
}
