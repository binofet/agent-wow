package world

import (
	"context"
	"fmt"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// Khadgar, DMW 16 Dec 09:46-10:01 (c1127-c1129): fifteen minutes with no
// pull. Every plan kept trying: shots refused for line of sight, advances
// refused at the Ironbark paths, plans ended at anchor_in_patrol_path. From
// ladder_start_ms the plan climbs the never-stop ladder. With nothing skipped
// the retry rung cannot act and falls through at once (Grommash, review of
// 926) to the intercept: an ambush of the nearest observed patrol wherever it
// walks, even one too far for an ordinary ambush. The plan reports the rung.
func TestClearAreaPastTheIdleBudgetInterceptsAPatrol(t *testing.T) {
	src := strings.Replace(rangedRouteSource(t, ""), "ladder_start_ms=30000", "ladder_start_ms=0", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	delete(o.Targets, fallbackGUID(fallbackNPC))
	o.Players["3"].X = 12
	c := addPatrol(o, 30, 70)
	o.Players["4"].X = -60
	walkPatrol(t, p, o, c, 30, patrolLoop()...)
	// Seen last 150 yd out: too far for the ordinary ambush.
	c.X, c.Y = 10, 160
	c.PositionRevision++
	o.Players["4"].X = 10
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "ns", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 0})
	var walk map[string]any
	var outs []any
	for i := 0; i < 12 && walk == nil; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		task, _ := d.Output["task"].(map[string]any)
		outs = append(outs, task["kind"], task["phase"])
		if task["kind"] == "go_to" {
			walk = task
		}
		if a, _ := d.Output["action"].(map[string]any); a != nil && (a["capability"] == "send_party_message" || a["capability"] == "set_raid_mark") {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
	}
	if walk == nil {
		t.Fatalf("want the tank to walk out to intercept the patrol: %v", outs)
	}
	// No server path to predict: the walk goes straight at the patrol and
	// stops inside reach of it (10,160).
	dest, _ := walk["destination"].(map[string]any)
	x, _ := dest["x"].(float64)
	y, _ := dest["y"].(float64)
	if d := (x-10)*(x-10) + (y-160)*(y-160); d > 27*27 {
		t.Fatalf("want the walk to stop inside reach of the patrol: %v", walk)
	}
}

// Grommash, review of 926: the first attack attempt must come inside Joel's
// 60 s. The ladder starts at ladder_start_ms; its first acting rung (a retry,
// pulled by choose_target at once, or an intercept) is bounded by
// ladder_intercept_ms before the next rung. Both lie inside the budget.
func TestNeverStopLadderActsInsideTheIdleBudget(t *testing.T) {
	src := rangedRouteSource(t, "")
	tuning := func(name string) int {
		t.Helper()
		i := strings.Index(src, name+"=")
		if i < 0 {
			t.Fatalf("no %s in plan_tuning", name)
		}
		var v int
		for _, c := range src[i+len(name)+1:] {
			if c < '0' || c > '9' {
				break
			}
			v = v*10 + int(c-'0')
		}
		return v
	}
	budget, start, rung, intercept := tuning("idle_budget_ms"), tuning("ladder_start_ms"), tuning("ladder_rung_ms"), tuning("ladder_intercept_ms")
	if start >= budget || start+rung >= budget || intercept > rung+5000 {
		t.Fatalf("the ladder's first attempts must fall inside the %d ms budget: start %d, rung %d, intercept %d", budget, start, rung, intercept)
	}
}

// DMW 16 Dec 10:12 and 10:16: the ladder relogged the tank at 219 s and then
// 102 s idle, twice in four minutes, while targets were in reach and only the
// pulls missed. The relog rung is the last resort: after ladder_relog_ms idle,
// at most once per ladder_relog_gap_ms.
func TestNeverStopLadderRelogsOnlyAsALastResort(t *testing.T) {
	src := rangedRouteSource(t, "")
	src = strings.Replace(src, "ladder_start_ms=30000", "ladder_start_ms=0", 1)
	src = strings.Replace(src, "ladder_rung_ms=15000", "ladder_rung_ms=0", 1)
	run := func(t *testing.T, src string) []string {
		t.Helper()
		host, err := behavior.NewSession(context.Background(), fallbackSession, src)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(host.Close)
		p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
		// Nothing to pull, nothing skipped, no patrol: only step and relog act.
		delete(o.Targets, fallbackGUID(fallbackNPC))
		o.Players["3"].X = 12
		for _, q := range o.Players { // A safe party: every member alive and out of combat.
			q.AliveKnown, q.Alive, q.CombatKnown, q.InCombat = true, proto.Bool(true), true, false
		}
		p.decide(observeSparseEncounter(t, p, o))
		waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "ns", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 0})
		var floors []string
		seen := map[any]bool{}
		for i := 0; i < 40; i++ {
			d := p.decide(observeSparseEncounter(t, p, o))
			task, _ := d.Output["task"].(map[string]any)
			if task["kind"] == "regain_floor" && !seen[task["id"]] {
				seen[task["id"]] = true
				if task["phase"] == "regaining_floor_relog" {
					floors = append(floors, "relog")
				} else {
					floors = append(floors, "step")
				}
			}
			// Every floor action fails, so each rung's child ends at once.
			if a, _ := d.Output["action"].(map[string]any); a != nil {
				id, err := p.host.ReserveAction(d)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id,
					Outcome: behavior.ActionFailed, Payload: map[string]any{"capability": a["capability"], "policy_request_id": d.Output["actionRequestId"], "error": "test_refused"}}}); err != nil {
					t.Fatal(err)
				}
			}
		}
		return floors
	}
	if got := run(t, src); len(got) == 0 || strings.Contains(strings.Join(got, ","), "relog") {
		t.Fatalf("want walkable steps and no relog before ladder_relog_ms: %v", got)
	}
	got := strings.Join(run(t, strings.Replace(src, "ladder_relog_ms=300000", "ladder_relog_ms=0", 1)), ",")
	if strings.Count(got, "relog") != 1 {
		t.Fatalf("want exactly one relog past ladder_relog_ms within ladder_relog_gap_ms: %v", got)
	}
}

// The intercept of a patrol already within intercept_meet_yards of the tank
// engages it at once, with no walk.
func TestNeverStopInterceptEngagesAPatrolAlreadyInReach(t *testing.T) {
	// The proximity guard (patrol_evade_yards) is off: this test is the intercept alone.
	src := strings.Replace(rangedRouteSource(t, ""), "ladder_start_ms=30000", "ladder_start_ms=0", 1)
	src = strings.Replace(src, "patrol_evade_yards=20,", "patrol_evade_yards=false,", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	delete(o.Targets, fallbackGUID(fallbackNPC))
	o.Players["3"].X = 12
	c := addPatrol(o, 30, 70)
	walkPatrol(t, p, o, c, 30, patrolLoop()...)
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "ns", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 10, "maxAdvances": 0})
	c.X, c.Y = 30, 25 // 25 yd from the tank at (10,10): inside 27.
	c.PositionRevision++
	var seen string
	for i := 0; i < 12 && !strings.Contains(seen, "boss_engaged"); i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		seen += fmt.Sprint(d.Output)
		if a, _ := d.Output["action"].(map[string]any); a != nil && (a["capability"] == "send_party_message" || a["capability"] == "set_raid_mark") {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
	}
	if !strings.Contains(seen, "boss_engaged") || strings.Contains(seen, "intercept_walk") {
		t.Fatalf("want the patrol in reach engaged at once, with no walk: %s", seen[max(0, len(seen)-2500):])
	}
}

// Khadgar, DMW 16 Dec 10:36-10:39: the intercept walked to the patrol path's
// point nearest the anchor and timed out there three times, because a 240 yd
// loop did not bring the patrol back within 45 s. It aims ahead instead:
// where the patrol's server path puts it when the tank can get there.
func TestNeverStopInterceptAimsAheadOfThePatrol(t *testing.T) {
	src := strings.Replace(rangedRouteSource(t, ""), "ladder_start_ms=30000", "ladder_start_ms=0", 1)
	src = strings.Replace(src, "patrol_evade_yards=20,", "patrol_evade_yards=false,", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	delete(o.Targets, fallbackGUID(fallbackNPC))
	o.Players["3"].X = 12
	o.Players["4"].GroundRunSpeed = proto.Float32(7)
	c := addPatrol(o, 30, 70)
	walkPatrol(t, p, o, c, 30, patrolLoop()...)
	// Walking north away from the anchor at 3 yd/s: a 60 yd leg of 20 s.
	c.X, c.Y = 30, 60
	c.PositionRevision++
	c.Trajectory = &worldv1.CreatureTrajectory{Known: true, DurationMs: 20000, AgeMs: 0, DestinationKnown: true,
		DestinationX: 30, DestinationY: 120, DestinationZ: 10, LinearPathKnown: true,
		LinearPath: []*worldv1.CreatureTrajectoryPoint{{X: 30, Y: 60, Z: 10}, {X: 30, Y: 120, Z: 10}}}
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "ns", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 10, "maxAdvances": 0})
	var walk map[string]any
	for i := 0; i < 12 && walk == nil; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		if task, _ := d.Output["task"].(map[string]any); task["kind"] == "go_to" {
			walk = task
		}
		if a, _ := d.Output["action"].(map[string]any); a != nil && (a["capability"] == "send_party_message" || a["capability"] == "set_raid_mark") {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
	}
	dest, _ := walk["destination"].(map[string]any)
	// From (10,10) at 7 yd/s the tank meets it about 14 s on, near (30,102).
	if y, _ := dest["y"].(float64); y < 95 || y > 110 {
		t.Fatalf("want the walk aimed ahead of the patrol on its path (y about 102): %v", walk)
	}
}

// DMW 16 Dec 10:55 (live): the patrol stood paused at a waypoint (no server
// path to predict), so every intercept walk went to the same nearest path
// point and the patrol never came. With no path, the tank walks straight at
// the patrol and stops inside reach.
func TestNeverStopInterceptWalksAtAPausedPatrol(t *testing.T) {
	src := strings.Replace(rangedRouteSource(t, ""), "ladder_start_ms=30000", "ladder_start_ms=0", 1)
	src = strings.Replace(src, "patrol_evade_yards=20,", "patrol_evade_yards=false,", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	delete(o.Targets, fallbackGUID(fallbackNPC))
	o.Players["3"].X = 12
	c := addPatrol(o, 30, 70)
	walkPatrol(t, p, o, c, 30, patrolLoop()...)
	c.X, c.Y = 30, 90 // paused at the far end of its loop: 81 yd away.
	c.PositionRevision++
	c.Trajectory = nil
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "ns", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 10, "maxAdvances": 0})
	var walk map[string]any
	for i := 0; i < 12 && walk == nil; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		if task, _ := d.Output["task"].(map[string]any); task["kind"] == "go_to" {
			walk = task
		}
		if a, _ := d.Output["action"].(map[string]any); a != nil && (a["capability"] == "send_party_message" || a["capability"] == "set_raid_mark") {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
	}
	dest, _ := walk["destination"].(map[string]any)
	x, _ := dest["x"].(float64)
	y, _ := dest["y"].(float64)
	// 22 yd short of (30,90) on the line from (10,10).
	if d := (x-30)*(x-30) + (y-90)*(y-90); d < 18*18 || d > 26*26 || y < 50 {
		t.Fatalf("want the walk to stop just inside reach of the paused patrol: %v", walk)
	}
}

// DMW 16 Dec 11:02-11:05 (live): four intercepts in a row went after one
// patrol that walked where the tank could not meet it, each timing out.
// After a timed-out intercept the ladder leaves that patrol for
// intercept_miss_ms.
func TestNeverStopInterceptLeavesAPatrolItCouldNotMeet(t *testing.T) {
	src := strings.Replace(rangedRouteSource(t, ""), "ladder_start_ms=30000", "ladder_start_ms=0", 1)
	src = strings.Replace(src, "patrol_evade_yards=20,", "patrol_evade_yards=false,", 1)
	src = strings.Replace(src, "ladder_go_get_ms=45000,", "ladder_go_get_ms=1,", 1)
	src = strings.Replace(src, "ladder_rung_ms=15000,", "ladder_rung_ms=0,", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	delete(o.Targets, fallbackGUID(fallbackNPC))
	o.Players["3"].X = 12
	c := addPatrol(o, 30, 70)
	walkPatrol(t, p, o, c, 30, patrolLoop()...)
	c.X, c.Y = 10, 160
	c.PositionRevision++
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "ns", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 0})
	subs := map[string]bool{}
	var all string
	for i := 0; i < 40; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		out := fmt.Sprint(d.Output)
		all += out
		for _, m := range regexp.MustCompile(`id:(ns-b[0-9]+) kind:boss_pull`).FindAllStringSubmatch(out, -1) {
			subs[m[1]] = true
		}
		a, _ := d.Output["action"].(map[string]any)
		switch {
		case a == nil:
		case a["capability"] == "send_party_message" || a["capability"] == "set_raid_mark":
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		default:
			id, err := p.host.ReserveAction(d)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id,
				Outcome: behavior.ActionFailed, Payload: map[string]any{"capability": a["capability"], "policy_request_id": d.Output["actionRequestId"], "error": "test_refused"}}}); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !strings.Contains(all, "intercept_timed_out") || len(subs) != 1 {
		t.Fatalf("want one intercept of the patrol, timed out and not repeated: %v", subs)
	}
}

// interceptRun starts a clear_area whose ladder intercepts the patrol paused
// at (10,160), 150 yd from the tank at (10,10); setup may add creatures and
// edit the source. It returns every decision's output, joined.
func interceptRun(t *testing.T, edit func(string) string, setup func(p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse), decisions int, holdWalk bool) string {
	t.Helper()
	src := strings.Replace(rangedRouteSource(t, ""), "ladder_start_ms=30000", "ladder_start_ms=0", 1)
	src = strings.Replace(src, "patrol_evade_yards=20,", "patrol_evade_yards=false,", 1)
	if edit != nil {
		src = edit(src)
	}
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	delete(o.Targets, fallbackGUID(fallbackNPC))
	o.Players["3"].X = 12
	c := addPatrol(o, 30, 70)
	walkPatrol(t, p, o, c, 30, patrolLoop()...)
	c.X, c.Y = 10, 160
	c.PositionRevision++
	if setup != nil {
		setup(p, o)
	}
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "ns", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 0})
	var all string
	type held struct {
		id  uint64
		cap any
		req any
	}
	var pending []held
	refuse := func(id uint64, capability, req any) {
		if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id,
			Outcome: behavior.ActionFailed, Payload: map[string]any{"capability": capability, "policy_request_id": req, "error": "test_refused"}}}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < decisions; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		all += fmt.Sprint(d.Output)
		cancelled := strings.Contains(all, "intercept_walk_cancelled")
		if cancelled {
			for _, h := range pending {
				refuse(h.id, h.cap, h.req)
			}
			pending = nil
		}
		a, _ := d.Output["action"].(map[string]any)
		switch {
		case a == nil:
		case a["capability"] == "send_party_message" || a["capability"] == "set_raid_mark":
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		case !holdWalk:
		case a["capability"] == "movement_owner" && cancelled:
			mode, _ := a["mode"].(string)
			owner, _ := a["owner"].(string)
			tok := ""
			if mode == "acquire" {
				tok = "tok"
			}
			settleWaitOwnership(t, p, d, behavior.ActionConfirmed, mode, owner, tok)
			o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
		default:
			// The walk's reads are held (the walk runs) until its cancel,
			// then refused so the cancelled walk can finish.
			id, err := p.host.ReserveAction(d)
			if err != nil {
				t.Fatal(err)
			}
			if cancelled {
				refuse(id, a["capability"], d.Output["actionRequestId"])
			} else {
				pending = append(pending, held{id, a["capability"], d.Output["actionRequestId"]})
			}
		}
		time.Sleep(3 * time.Millisecond)
	}
	return all
}

// Grommash, review of 928 (A): the walk out to the meet point is checked,
// not only its end. A pack standing beside the straight way from the tank
// to the patrol, within its danger radius, refuses that aim: no walk.
func TestNeverStopInterceptWalkAvoidsAPackBesideTheWayOut(t *testing.T) {
	if all := interceptRun(t, nil, nil, 12, false); !strings.Contains(all, "intercept_walk") {
		t.Fatalf("control: want the walk out with nothing beside the way: %.600s", all)
	}
	pack := func(_ *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse) {
		addFallbackTarget(o, 0xf130002cca000777, 0, 1000)
		b := o.Targets[fallbackGUID(0xf130002cca000777)]
		b.FactionTemplateHostileToSelf = proto.Bool(true)
		b.LevelKnown, b.Level = true, proto.Uint32(60)
		b.X, b.Y, b.Z = 22, 70, 10 // 12 yd beside the line x=10, far from both ends
	}
	// The straight way to the paused patrol passes the pack: refused. The
	// patrol path's nearest point (30,10) is clear, and so is the way to it.
	all := interceptRun(t, nil, pack, 12, false)
	if strings.Contains(all, "to:map[x:10 y:138") || !strings.Contains(all, "to:map[x:30 y:10") {
		t.Fatalf("want the walk to the clear meet point, not past the pack: %s", all[max(0, len(all)-1500):])
	}
}

// Grommash, review of 928 (A): other patrols count, at their current
// positions; the old avoid list left every observed patrol out. Here patrol B
// is held by crowd control (not a target) but stands beside the way out.
func TestNeverStopInterceptWalkAvoidsAnotherPatrolOnTheWay(t *testing.T) {
	other := func(p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse) {
		const b = 0xf130002cca000888
		addFallbackTarget(o, b, 0, 1000)
		q := o.Targets[fallbackGUID(b)]
		q.FactionTemplateHostileToSelf = proto.Bool(true)
		q.LevelKnown, q.Level = true, proto.Uint32(60)
		q.Z = 10
		walkPatrol(t, p, o, q, 60, patrolLoop()...) // a patrol in the book
		q.X, q.Y = 18, 100                          // now 8 yd beside the way out
		q.PositionRevision++
		q.Protected = true
	}
	all := interceptRun(t, nil, other, 12, false)
	if strings.Contains(all, "to:map[x:10 y:138") || !strings.Contains(all, "to:map[x:30 y:10") {
		t.Fatalf("want the walk to the clear meet point, not past the other patrol: %s", all[max(0, len(all)-1500):])
	}
}

// Grommash, review of 928 (B): the go-get bound holds while a meet walk is
// still running: at ladder_go_get_ms the walk is cancelled and the step ends.
func TestNeverStopInterceptBoundCancelsARunningWalk(t *testing.T) {
	all := interceptRun(t, func(s string) string { return strings.Replace(s, "ladder_go_get_ms=45000,", "ladder_go_get_ms=60,", 1) }, nil, 80, true)
	if !strings.Contains(all, "intercept_walk_cancelled") || !strings.Contains(all, "intercept_timed_out") {
		t.Fatalf("want the running walk cancelled at the bound and the step timed out: cancelled=%v timedout=%v walks=%d %s", strings.Contains(all, "intercept_walk_cancelled"), strings.Contains(all, "intercept_timed_out"), strings.Count(all, "event:intercept_walk "), all[max(0, len(all)-600):])
	}
}

// DMW 16 Dec 16:18 wipe: the intercept went for one patrol while a second
// patrol's path ran beside it, and both came. A meet point within another
// observed patrol's path reach is refused, so neither patrol is intercepted
// here and the ladder falls through to its next rung.
func TestNeverStopInterceptSkipsAPatrolBesideAnotherPatrolsPath(t *testing.T) {
	src := strings.Replace(rangedRouteSource(t, ""), "ladder_start_ms=30000", "ladder_start_ms=0", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	delete(o.Targets, fallbackGUID(fallbackNPC))
	o.Players["3"].X = 12
	c := addPatrol(o, 30, 70)
	o.Players["4"].X = -60
	walkPatrol(t, p, o, c, 30, patrolLoop()...)
	const b = 0xf130002cca000999
	addFallbackTarget(o, b, 0, 1000)
	q := o.Targets[fallbackGUID(b)]
	q.FactionTemplateHostileToSelf = proto.Bool(true)
	q.LevelKnown, q.Level = true, proto.Uint32(60)
	q.Z = 10
	walkPatrol(t, p, o, q, 42, patrolLoop()...) // 12 yd beside the first path
	c.X, c.Y = 10, 160
	c.PositionRevision++
	q.X, q.Y = 24, 160 // and now 14 yd beside it
	q.PositionRevision++
	o.Players["4"].X = 10
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "ns", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 0})
	var plan map[string]any
	for i := 0; i < 12; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		task, _ := d.Output["task"].(map[string]any)
		if task["kind"] == "go_to" {
			t.Fatalf("want no intercept walk beside another patrol's path: %v", task)
		}
		if x, _ := task["plan"].(map[string]any); x != nil {
			plan = x
		}
		if a, _ := d.Output["action"].(map[string]any); a != nil && (a["capability"] == "send_party_message" || a["capability"] == "set_raid_mark") {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
	}
	if !planHistoryHas(plan, "intercept_skipped", "") {
		t.Fatalf("want the intercept skipped and noted: %+v", plan)
	}
}

// DMW 16 Dec 17:09: four patrollers walking together each blocked the
// others' meet points, so none was ever intercepted. A creature walking with
// the patrol comes with it anyway: it does not block the intercept.
func TestNeverStopInterceptTakesAPatrolWithItsCompanion(t *testing.T) {
	src := strings.Replace(rangedRouteSource(t, ""), "ladder_start_ms=30000", "ladder_start_ms=0", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	delete(o.Targets, fallbackGUID(fallbackNPC))
	o.Players["3"].X = 12
	c := addPatrol(o, 30, 70)
	o.Players["4"].X = -60
	const b = 0xf130002cca000999
	addFallbackTarget(o, b, 0, 1000)
	q := o.Targets[fallbackGUID(b)]
	q.FactionTemplateHostileToSelf = proto.Bool(true)
	q.LevelKnown, q.Level = true, proto.Uint32(60)
	q.Z = 10
	// The two walk the loop side by side, 3 yd apart.
	for _, y := range patrolLoop() {
		c.X, c.Y = 30, y
		q.X, q.Y = 33, y
		p.decide(observeSparseEncounter(t, p, o))
	}
	c.X, c.Y = 10, 160
	c.PositionRevision++
	q.X, q.Y = 13, 160
	q.PositionRevision++
	o.Players["4"].X = 10
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "ns", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 0})
	var walk map[string]any
	for i := 0; i < 12 && walk == nil; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		task, _ := d.Output["task"].(map[string]any)
		if task["kind"] == "go_to" {
			walk = task
		}
		if a, _ := d.Output["action"].(map[string]any); a != nil && (a["capability"] == "send_party_message" || a["capability"] == "set_raid_mark") {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
	}
	if walk == nil {
		t.Fatal("want the intercept to go for the pair walking together")
	}
}

// Grommash, re-review of 951: a separate patrol walking the other way on a
// parallel path, caught passing 6 yd beside the candidate, is not walking
// with it: its path still blocks the meet points.
func TestNeverStopInterceptRefusesAPatrolPassingTheOtherWay(t *testing.T) {
	src := strings.Replace(rangedRouteSource(t, ""), "ladder_start_ms=30000", "ladder_start_ms=0", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	delete(o.Targets, fallbackGUID(fallbackNPC))
	o.Players["3"].X = 12
	c := addPatrol(o, 30, 70)
	o.Players["4"].X = -60
	const b = 0xf130002cca000999
	addFallbackTarget(o, b, 0, 1000)
	q := o.Targets[fallbackGUID(b)]
	q.FactionTemplateHostileToSelf = proto.Bool(true)
	q.LevelKnown, q.Level = true, proto.Uint32(60)
	q.Z = 10
	// The same loop, 6 yd off, walked the opposite way.
	loop := patrolLoop()
	for i, y := range loop {
		c.X, c.Y = 30, y
		q.X, q.Y = 36, loop[len(loop)-1-i]
		p.decide(observeSparseEncounter(t, p, o))
	}
	// Caught passing: c walking toward +y, q toward -y, side by side.
	for _, y := range []float32{148, 151, 154, 157, 160} {
		c.X, c.Y = 10, y
		c.PositionRevision++
		q.X, q.Y = 16, 320-y
		q.PositionRevision++
		p.decide(observeSparseEncounter(t, p, o))
	}
	o.Players["4"].X = 10
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "ns", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 0})
	for i := 0; i < 12; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		task, _ := d.Output["task"].(map[string]any)
		if task["kind"] == "go_to" {
			t.Fatalf("want no intercept while a patrol passes the other way: %v", task)
		}
		if a, _ := d.Output["action"].(map[string]any); a != nil && (a["capability"] == "send_party_message" || a["capability"] == "set_raid_mark") {
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		}
	}
}
