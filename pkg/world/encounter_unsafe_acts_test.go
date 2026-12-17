package world

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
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
		return strings.Replace(s, "boss_wait_idle_ms=45000,\n    boss_wait_min_ms=10000,", "boss_wait_idle_ms=0,\n    boss_wait_min_ms=0,", 1)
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

// bossWaitRun starts the body pull step and holds it in boss_wait (the
// tank hurt, so the party is not ready), then calls move before each
// decision; it returns the plan text once boss_wait_cut appears or after
// the given decisions.
func bossWaitRun(t *testing.T, edit func(string) string, decisions int, move func(boss *actionsv1.EncounterCreature), idleFirst time.Duration) string {
	t.Helper()
	p, o := unsafeActsPolicy(t, edit), leaderPlanObservation()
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
	// The party is not ready (the tank hurt): the step waits in boss_wait.
	self := o.Players[fallbackGUID(fallbackSelf)]
	self.HealthKnown, self.Health, self.MaxHealth = true, 50, 100
	time.Sleep(idleFirst)
	var last string
	started := false
	for i := 0; i < decisions; i++ {
		if started {
			move(boss)
			boss.PositionRevision++
			time.Sleep(15 * time.Millisecond)
		}
		d := p.decide(observeSparseEncounter(t, p, o))
		if a, _ := d.Output["action"].(map[string]any); a != nil && a["capability"] == "send_party_message" {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
		last = fmt.Sprint(planOf(t, d.Output))
		if !started && strings.Contains(last, "event:boss_step_started") {
			started = true
			if idleFirst > 0 && strings.Contains(last, "event:boss_wait_cut") {
				t.Fatalf("want the step's own wait before any cut, not a cut on its first tick: %s", last[max(0, len(last)-1500):])
			}
		}
		if strings.Contains(last, "event:boss_wait_cut") {
			break
		}
	}
	if !started {
		t.Fatalf("the body pull step never started: %s", last)
	}
	return last
}

// Grommash, review of 933: a step whose target walks in toward the anchor
// is not cut while it closes; the same step with the target standing still
// is cut once its own wait passes the bound.
func TestBossWaitCutSparesAClosingPatrol(t *testing.T) {
	edit := func(s string) string {
		s = strings.Replace(s, "boss_wait_idle_ms=45000,\n    boss_wait_min_ms=10000,", "boss_wait_idle_ms=0,\n    boss_wait_min_ms=40,", 1)
		return strings.Replace(s, "boss_wait_cap_ms=30000,", "boss_wait_cap_ms=600000,", 1)
	}
	closing := bossWaitRun(t, edit, 14, func(b *actionsv1.EncounterCreature) { b.X -= 2.5 }, 0)
	if strings.Contains(closing, "event:boss_wait_cut") || !strings.Contains(closing, "stage:boss_wait") {
		t.Fatalf("want the step still waiting, no cut, while the target closes on the anchor: %s", closing[max(0, len(closing)-1500):])
	}
	stalled := bossWaitRun(t, edit, 14, func(*actionsv1.EncounterCreature) {}, 0)
	if !strings.Contains(stalled, "event:boss_wait_cut") {
		t.Fatalf("want the cut for a target that stands still: %s", stalled[max(0, len(stalled)-1500):])
	}
}

// The absolute cap ends a step even while its target keeps closing.
func TestBossWaitCutHasAnAbsoluteCap(t *testing.T) {
	edit := func(s string) string {
		s = strings.Replace(s, "boss_wait_idle_ms=45000,\n    boss_wait_min_ms=10000,", "boss_wait_idle_ms=0,\n    boss_wait_min_ms=40,", 1)
		return strings.Replace(s, "boss_wait_cap_ms=30000,", "boss_wait_cap_ms=60,", 1)
	}
	last := bossWaitRun(t, edit, 14, func(b *actionsv1.EncounterCreature) { b.X -= 2.5 }, 0)
	if !strings.Contains(last, "event:boss_wait_cut") || !strings.Contains(last, "capped:true") {
		t.Fatalf("want the capped cut: %s", last[max(0, len(last)-1500):])
	}
}

// Grommash, review of 933: the blocker chain (a blocker's own blocker...) is
// bounded per original target; past way_blocker_depth the original is
// skipped (decaying, timeout_skip_ms) and the chain ends.
func TestWayBlockerChainIsBounded(t *testing.T) {
	p := unsafeActsPolicy(t, func(s string) string { return strings.Replace(s, "way_blocker_depth=3}", "way_blocker_depth=1}", 1) })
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
	for i, at := range [][2]float32{{40, 22}, {24, 30}} {
		g := uint64(0xf130002cca000777) + uint64(i)
		addFallbackTarget(o, g, 0, 1000)
		q := o.Targets[fallbackGUID(g)]
		q.FactionTemplateHostileToSelf = proto.Bool(true)
		q.LevelKnown, q.Level = true, proto.Uint32(60)
		q.X, q.Y, q.Z = at[0], at[1], boss.Z
		q.Entry = uint32(4243 + i)
	}
	var last string
	var seen []string
	defer func() {
		if t.Failed() {
			for _, e := range seen {
				t.Log(e)
			}
		}
	}()
	for i := 0; i < 60 && !strings.Contains(last, "event:way_blocker_chain_ended"); i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		a, _ := d.Output["action"].(map[string]any)
		switch {
		case a == nil:
		case a["capability"] == "send_party_message" || a["capability"] == "set_raid_mark":
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		case a["capability"] == "ground_layers":
			settleSurvey(t, p, d, anchorFloor)
		case a["capability"] == "line_of_sight":
			settleSight(t, p, d, func(int) bool { return true })
		}
		task, _ := d.Output["task"].(map[string]any)
		if pl, _ := task["plan"].(map[string]any); pl != nil {
			last = fmt.Sprint(pl)
			if h, _ := pl["history"].([]any); len(h) > 0 {
				e := fmt.Sprint(h[len(h)-1])
				if len(seen) == 0 || seen[len(seen)-1] != e {
					seen = append(seen, e)
				}
			}
		} else {
			last += fmt.Sprint(task)
			break
		}
	}
	if !strings.Contains(last, "event:way_blocker_chain_ended") || !strings.Contains(last, "way_blocker_chain") {
		t.Fatalf("want the chain ended past its depth and the original skipped: %s", last[max(0, len(last)-2500):])
	}
}

// DMW 16 Dec 13:09-13:12: a step started after the plan had long been idle
// was cut on its first tick (the cap ran from the plan's idle time). The cap
// runs from the step's own wait.
func TestBossWaitCapRunsFromTheStepsOwnWait(t *testing.T) {
	edit := func(s string) string {
		s = strings.Replace(s, "boss_wait_idle_ms=45000,\n    boss_wait_min_ms=10000,", "boss_wait_idle_ms=0,\n    boss_wait_min_ms=60000,", 1)
		return strings.Replace(s, "boss_wait_cap_ms=30000,", "boss_wait_cap_ms=150,", 1)
	}
	last := bossWaitRun(t, edit, 30, func(*actionsv1.EncounterCreature) { time.Sleep(10 * time.Millisecond) }, 300*time.Millisecond)
	if !strings.Contains(last, "capped:true") {
		t.Fatalf("want the capped cut once the step itself has waited the cap: %s", last[max(0, len(last)-1500):])
	}
}
