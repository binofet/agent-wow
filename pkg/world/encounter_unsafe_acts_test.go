package world

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

func unsafeActsPolicy(t *testing.T, edit func(string) string) *fallbackPolicyTest {
	t.Helper()
	src := rangedRouteSource(t, "")
	if edit != nil {
		src = edit(src)
	}
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	return &fallbackPolicyTest{t: t, host: host}
}

// Khadgar, DMW 16 Dec: the safety checks turned "unsafe" into waiting and
// skips (boss_way_blocked, then a 3-minute skip). A pack a refused walk names
// is pulled from the anchor next; then the way is open.
func TestRefusedWalkPullsTheBlockingPackNext(t *testing.T) {
	p, o := unsafeActsPolicy(t, nil), leaderPlanObservation()
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "clear", "spellId": 3018, "settleMs": 0, "markIcon": 0})
	o.Players["3"].X = 12
	boss := o.Targets[fallbackGUID(fallbackNPC)]
	boss.Entry = 4242
	boss.X, boss.Y = 55, 10
	settleSurvey(t, p, p.decide(observeSparseEncounter(t, p, o)), anchorFloor)
	settleSight(t, p, p.decide(observeSparseEncounter(t, p, o)), func(int) bool { return true })
	settleSurvey(t, p, p.decide(observeSparseEncounter(t, p, o)), anchorFloor)
	const pack = 0xf130002cca000777
	addFallbackTarget(o, pack, 0, 1000)
	q := o.Targets[fallbackGUID(pack)]
	q.FactionTemplateHostileToSelf = proto.Bool(true)
	q.LevelKnown, q.Level = true, proto.Uint32(60)
	q.X, q.Y, q.Z = 40, 22, boss.Z
	settleSight(t, p, p.decide(observeSparseEncounter(t, p, o)), func(int) bool { return true })
	var last string
	for i := 0; i < 16; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "send_party_message" {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
		pl := planOf(t, d.Output)
		last = fmt.Sprint(pl)
		if strings.Contains(last, "event:way_blocker_first") && fmt.Sprint(pl["targetGuid"]) == fallbackGUID(pack) {
			return
		}
	}
	t.Fatalf("want the pack that blocked the walk pulled next: %s", last[max(0, len(last)-2000):])
}

// Khadgar, DMW 16 Dec 11:55-12:04 and 12:07-12:16: a body pull's step waited
// out of combat (four minutes, then the driver cancelled the plan) and the
// parent's never-stop ladder could not run under it. A waiting step ends at
// the idle bound, its target is not stepped again at once, and the ladder acts.
func TestWaitingBossStepEndsAtTheIdleBound(t *testing.T) {
	p := unsafeActsPolicy(t, func(s string) string {
		return strings.Replace(s, "boss_wait_idle_ms=45000,boss_wait_min_ms=10000,", "boss_wait_idle_ms=0,boss_wait_min_ms=0,", 1)
	})
	o := leaderPlanObservation()
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "clear", "spellId": 3018, "settleMs": 0, "markIcon": 0})
	o.Players["3"].X = 12
	boss := o.Targets[fallbackGUID(fallbackNPC)]
	boss.Entry = 4242
	boss.X, boss.Y = 55, 10
	settleSurvey(t, p, p.decide(observeSparseEncounter(t, p, o)), anchorFloor)
	settleSight(t, p, p.decide(observeSparseEncounter(t, p, o)), func(int) bool { return true })
	settleSurvey(t, p, p.decide(observeSparseEncounter(t, p, o)), anchorFloor)
	settleSight(t, p, p.decide(observeSparseEncounter(t, p, o)), func(int) bool { return true })
	var last string
	started := false
	for i := 0; i < 20; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "send_party_message" {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
		last = fmt.Sprint(planOf(t, d.Output))
		if !started && strings.Contains(last, "event:boss_step_started") {
			started = true
			// The party is not ready (the tank hurt): the step waits.
			self := o.Players[fallbackGUID(fallbackSelf)]
			self.HealthKnown, self.Health, self.MaxHealth = true, 50, 100
		}
		if strings.Contains(last, "event:boss_wait_cut") {
			break
		}
	}
	if !started || !strings.Contains(last, "event:boss_wait_cut") || !strings.Contains(last, "reason:boss_wait_idle") {
		t.Fatalf("want the waiting body pull step ended at the idle bound: %s", last[max(0, len(last)-2000):])
	}
	for i := 0; i < 6; i++ {
		last = fmt.Sprint(planOf(t, p.decide(observeSparseEncounter(t, p, o)).Output))
	}
	if n := strings.Count(last, "event:boss_step_started"); n != 1 {
		t.Fatalf("want the cut target not stepped again at once, got %d starts: %s", n, last[max(0, len(last)-2000):])
	}
}
