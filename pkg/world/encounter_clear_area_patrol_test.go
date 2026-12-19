package world

import (
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"google.golang.org/protobuf/proto"
)

// Live, Dire Maul West 14 Dec: the clear_area plan rested the party at the
// ramp top after four upper-floor pulls, inside the east-west line Illyanna
// and Ferra patrol, and they walked into the resting party. The plan had
// observed them moving. An observed patrol's path is now a danger zone.

const clearPatrolNPC = uint64(0xf130002c37000009)

// addPatrol adds a hostile level 60 creature the plan observes but has not
// yet seen move.
func addPatrol(o *actionsv1.EncounterObservationResponse, x, y float32) *actionsv1.EncounterCreature {
	addFallbackTarget(o, clearPatrolNPC, 0, 1000)
	c := o.Targets[fallbackGUID(clearPatrolNPC)]
	c.X, c.Y, c.Z = x, y, 10
	c.FactionTemplateHostileToSelf = proto.Bool(true)
	c.LevelKnown, c.Level = true, proto.Uint32(60)
	return c
}

// walkPatrol observes the creature at each y along x, one observation each.
func walkPatrol(t *testing.T, p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse, c *actionsv1.EncounterCreature, x float32, ys ...float32) {
	t.Helper()
	for _, y := range ys {
		c.X, c.Y = x, y
		p.decide(observeSparseEncounter(t, p, o))
	}
}

// A north-south patrol along x=50, observed from y=70 down to y=-50 and back.
func patrolLoop() []float32 {
	var ys []float32
	for y := float32(70); y >= -50; y -= 3 {
		ys = append(ys, y)
	}
	for y := float32(-50); y <= 70; y += 3 {
		ys = append(ys, y)
	}
	return ys
}

func advancePlanWithPatrol(t *testing.T, dead bool) map[string]any {
	t.Helper()
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)].X = 110
	o.Players["3"].X = 12
	c := addPatrol(o, 50, 70)
	walkPatrol(t, p, o, c, 50, patrolLoop()...)
	if dead {
		c.Alive = proto.Bool(false)
		p.decide(observeSparseEncounter(t, p, o))
		// Its corpse stays out of the route's way.
		c.X, c.Y = 50, 200
	}
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 1})
	return settleAdvanceRoute(t, p, o, p.decide(observeSparseEncounter(t, p, o)), [3]float64{10, 10, 10}, [3]float64{110, 10, 10})
}

// The route east crosses the observed patrol line: the advance anchor stops
// outside its aggro range plus the patrol margin (20+3+10 yd) of the path the
// patrol can walk next: last seen at y=70, its path down to y=25.
func TestClearAreaAdvanceStopsShortOfAnObservedPatrolPath(t *testing.T) {
	plan := advancePlanWithPatrol(t, false)
	to, _ := plan["advanceTo"].(map[string]any)
	if to == nil || plan["phase"] != "advancing_anchor" || to["x"].(float64) > 22.5 {
		t.Fatalf("want the advance to stop before the patrol's margin: %+v", plan)
	}
	patrols, _ := plan["patrols"].([]any)
	if len(patrols) != 1 || patrols[0].(map[string]any)["guid"] != fallbackGUID(clearPatrolNPC) {
		t.Fatalf("want the observed patrol in the plan: %+v", plan["patrols"])
	}
	if !planHistoryHas(plan, "advance_route", "") {
		t.Fatalf("want the advance route noted: %+v", plan["history"])
	}
}

// The patrol is observed dead: its zone is released and the advance is the
// ordinary 40 yd walk.
func TestClearAreaReleasesADeadPatrolsZone(t *testing.T) {
	plan := advancePlanWithPatrol(t, true)
	to, _ := plan["advanceTo"].(map[string]any)
	if to == nil || to["x"].(float64) < 48 || plan["patrols"] != nil {
		t.Fatalf("want the full advance once the patrol is dead: %+v", plan)
	}
}

// No patrol: a hostile that stands still (small jitter included) is never a
// patrol, and the advance is unchanged.
func TestClearAreaWithoutAPatrolIsUnchanged(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)].X = 110
	o.Players["3"].X = 12
	c := addPatrol(o, 50, 70)
	for i := 0; i < 10; i++ {
		c.X = 50 + float32(i%2)*.5
		p.decide(observeSparseEncounter(t, p, o))
	}
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 1})
	plan := settleAdvanceRoute(t, p, o, p.decide(observeSparseEncounter(t, p, o)), [3]float64{10, 10, 10}, [3]float64{110, 10, 10})
	to, _ := plan["advanceTo"].(map[string]any)
	if to == nil || plan["phase"] != "advancing_anchor" || to["x"].(float64) < 77 || to["x"].(float64) > 80 || plan["patrols"] != nil {
		t.Fatalf("want the ordinary advance without a patrol: %+v", plan)
	}
}

// The live case: the party advanced, then a patrol is observed walking a line
// through the new anchor. The plan does not rest there: it goes back to the
// anchor it already cleared, outside the patrol's margin.
func TestClearAreaLeavesAnAnchorInAnObservedPatrolPath(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)].X = 110
	o.Players["3"].X = 12
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 2})
	plan := settleAdvanceRoute(t, p, o, p.decide(observeSparseEncounter(t, p, o)), [3]float64{10, 10, 10}, [3]float64{110, 10, 10})
	to, _ := plan["advanceTo"].(map[string]any)
	if to == nil {
		t.Fatalf("want an advance: %+v", plan)
	}
	// The tank arrives; the walk ends. The rest of the party is still on its
	// way (live: the healer drinking), so the plan waits at the new anchor.
	o.Players["4"].X, o.Players["4"].PositionRevision = float32(to["x"].(float64)), 12
	waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": "adv-a3"})
	plan = planOf(t, p.decide(observeSparseEncounter(t, p, o)).Output)
	if !planHistoryHas(plan, "anchor_advanced", "") || plan["phase"] != "waiting_for_party_ready" {
		t.Fatalf("want the party gathering at the advanced anchor: %+v", plan)
	}
	// Meanwhile a creature is observed patrolling a line through that anchor.
	c := addPatrol(o, 50, 70)
	walkPatrol(t, p, o, c, 50, patrolLoop()...)
	plan = planOf(t, p.decide(observeSparseEncounter(t, p, o)).Output)
	if !planHistoryHas(plan, "anchor_advanced", "") || !planHistoryHas(plan, "patrol_anchor_retreat", "") {
		t.Fatalf("want the advanced anchor left for the cleared one: %+v", plan["history"])
	}
	anchor, _ := plan["anchor"].(map[string]any)
	if anchor["x"].(float64) != 10 || anchor["y"].(float64) != 10 {
		t.Fatalf("want the anchor back where the party started: %+v", plan)
	}
	if plan["phase"] == "waiting_for_party_ready" || plan["phase"] != "returning_to_anchor" {
		t.Fatalf("rested inside the patrol's margin: %+v", plan)
	}
}

// The plan's own start lies in an observed patrol path and no cleared anchor
// is known: the patrol comes to the anchor, so the plan ambushes it there
// (DMW 15 Dec 16:28: ending left the party in the open, unwatched).
func TestClearAreaAmbushesAPatrolWhosePathReachesItsStart(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)].X = 110
	c := addPatrol(o, 30, 70)
	// Observed from outside its path: a leader with no plan standing in it
	// would step out (patrol_evade) before the plan starts. The patrol ends
	// its loop at (30,70), beyond evade range of the start (10,10).
	o.Players["4"].X = -60
	walkPatrol(t, p, o, c, 30, patrolLoop()...)
	o.Players["4"].X = 10
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20})
	plan := planOf(t, p.decide(observeSparseEncounter(t, p, o)).Output)
	if plan["result"] != nil || !planHistoryHas(plan, "anchor_in_patrol_path", "") || !planHistoryHas(plan, "patrol_ambush_planned", "anchor_in_patrol_path") {
		t.Fatalf("want the patrol ambushed at the anchor: %+v", plan)
	}
}

// Illyanna patrols the upper floor near the area being cleared: her
// registered boss step starts before the nearer trash is cleared near her path.
func TestClearAreaStartsAPatrollingBossStepFirst(t *testing.T) {
	p, o := newFallbackPolicyTest(t, ""), leaderPlanObservation()
	o.MapId = proto.Uint32(429)
	for _, pl := range o.Players {
		pl.MapId = proto.Uint32(429)
		pl.X, pl.Y, pl.Z = 96, 520, 28.6
	}
	trash := o.Targets[fallbackGUID(fallbackNPC)]
	trash.MapId = proto.Uint32(429)
	trash.X, trash.Y, trash.Z = 100, 510, 28.6
	boss := addPatrol(o, -50, 547)
	boss.MapId, boss.Entry, boss.Z = proto.Uint32(429), 11488, 28.6
	for x := float32(-50); x <= 85; x += 5 {
		boss.X = x
		p.decide(observeSparseEncounter(t, p, o))
	}
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "clear", "spellId": 3018, "settleMs": 0})
	plan := planOf(t, p.decide(observeSparseEncounter(t, p, o)).Output)
	step, _ := plan["boss"].(map[string]any)
	if plan["result"] != nil || step == nil || step["kind"] != "boss_script" || step["script"] != "dmw_illyanna" ||
		!planHistoryHas(plan, "boss_step_started", "patrol_path") {
		t.Fatalf("want the patrolling boss's step before the trash: %+v", plan)
	}
}

// DMW 15 Dec (Gazlowe's deep dive): every point a patrol had ever walked was
// danger, so the cubby next to the Ironbark loop was never left (16,724 s
// idle). Danger is the patrol's path near where it is now: on the far end
// of a long loop, the near end does not block the advance.
func TestClearAreaAdvanceIgnoresTheFarEndOfAPatrolsLoop(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)].X = 110
	o.Players["3"].X = 12
	c := addPatrol(o, 50, 90)
	// Sample the same crossing and turns without spending the idle budget on setup.
	walkPatrol(t, p, o, c, 50, 90, 60, 30, 10, -20, -50, -90, -50, -20, 10, 30, 60, 90, 60, 30, 10, -20, -50, -90)
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 1})
	plan := settleAdvanceRoute(t, p, o, p.decide(observeSparseEncounter(t, p, o)), [3]float64{10, 10, 10}, [3]float64{110, 10, 10})
	to, _ := plan["advanceTo"].(map[string]any)
	if to == nil || plan["phase"] != "advancing_anchor" || to["x"].(float64) < 48 {
		t.Fatalf("want the ordinary advance while the patrol is 100 yd away: %+v", plan)
	}
}

// The same patrol now walking the near end blocks the advance.
func TestClearAreaAdvanceStopsShortOfAPatrolWalkingTheNearEnd(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)].X = 110
	o.Players["3"].X = 12
	c := addPatrol(o, 50, 90)
	// Sample the same crossing and turns without spending the idle budget on setup.
	walkPatrol(t, p, o, c, 50, 90, 60, 30, 10, -20, -50, -90, -50, -20, 10, 30)
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 1})
	plan := settleAdvanceRoute(t, p, o, p.decide(observeSparseEncounter(t, p, o)), [3]float64{10, 10, 10}, [3]float64{110, 10, 10})
	to, _ := plan["advanceTo"].(map[string]any)
	if to == nil || plan["phase"] != "advancing_anchor" || to["x"].(float64) > 17 {
		t.Fatalf("want the advance to stop before the patrol: %+v", plan)
	}
}

// DMW 15 Dec 23:03: standing mobs that wandered, or walked home after a pull,
// over 14-15 yd were patrols with a 34 yd zone, so the party would not stand
// within 34 yd of them and two of them held each other's body pull. A
// creature whose movement spans under 20 yd is standing: its zone is its
// own aggro range where it is now.
func TestClearAreaTreatsAWandererAsStanding(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)].X = 110
	o.Players["3"].X = 12
	// Wandering 41-49 yd north of the route; last seen 35 yd from it.
	c := addPatrol(o, 50, 45)
	for _, xy := range [][2]float32{{50, 45}, {44, 49}, {38, 45}, {44, 41}, {50, 45}, {44, 49}, {38, 45}} {
		c.X, c.Y = xy[0], xy[1]
		p.decide(observeSparseEncounter(t, p, o))
	}
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 1})
	plan := settleAdvanceRoute(t, p, o, p.decide(observeSparseEncounter(t, p, o)), [3]float64{10, 10, 10}, [3]float64{110, 10, 10})
	to, _ := plan["advanceTo"].(map[string]any)
	if to == nil || plan["phase"] != "advancing_anchor" || to["x"].(float64) < 48 {
		t.Fatalf("want the ordinary advance past a wanderer 35 yd off the route: %+v", plan)
	}
}

// Khadgar, DMW 16 Dec 03:24: three ambushes on an Ironbark 153 yd from the
// anchor each timed out. A patrol whose path passes the anchor but which is
// observed farther than patrol_ambush_max_yards away now is not ambushed.
func TestClearAreaDoesNotAmbushAPatrolFarAway(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)].X = 110
	c := addPatrol(o, 30, 70)
	o.Players["4"].X = -60
	walkPatrol(t, p, o, c, 30, patrolLoop()...)
	// Seen last 150 yd out (the same patroller, far along a longer loop).
	c.X, c.Y = 10, 160
	c.PositionRevision++
	o.Players["4"].X = 10
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20})
	plan := planOf(t, p.decide(observeSparseEncounter(t, p, o)).Output)
	if planHistoryHas(plan, "patrol_ambush_planned", "") {
		t.Fatalf("ambushed a patrol 150 yd away: %+v", plan)
	}
}

// Khadgar, DMW 17 Dec 01:04: an Ironbark Protector walked toward the route
// of an advance, observed only far from it; the advance stopped 50 yd ahead
// of it on its own line and it walked onto the party. Here a patrol walks
// south along x=70, observed from y=150 down to y=80 (70 yd and more from
// the eastward route along y=10, so no walked point is near it). Its leg
// ahead crosses the route near x=70: the advance stops before it.
func TestLeaderPlanAdvanceStopsBeforeAPatrolsLegAhead(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)].X = 90 // the frontier, 80 yd east
	o.Players["3"].X = 12
	c := addPatrol(o, 70, 150)
	walkPatrol(t, p, o, c, 70, 150, 145, 140, 135, 130, 125, 120, 115, 110, 105, 100, 95, 90, 85, 80)
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 1})
	d := p.decide(observeSparseEncounter(t, p, o))
	plan := settleAdvanceRoute(t, p, o, d, [3]float64{10, 10, 10}, [3]float64{90, 10, 10})
	to, _ := plan["advanceTo"].(map[string]any)
	if to != nil && to["x"].(float64) >= 50 {
		t.Fatalf("want the advance to stop before the patrol's leg ahead (x 70): advanceTo %+v %+v", to, plan["history"])
	}
	if !planHistoryHas(plan, "advance_route", "") {
		t.Fatalf("fixture: want an advance route: %+v", plan)
	}
	stopped := false
	for _, raw := range plan["history"].([]any) {
		if h, _ := raw.(map[string]any); h["event"] == "advance_route" && h["stop"] == "patrol_leg" {
			stopped = true
		}
	}
	if !stopped {
		t.Fatalf("want the advance stopped at patrol_leg: %+v", plan["history"])
	}
}

// A north-south patrol has approached the lane. Check what its current
// observation says before projecting its previous heading onto our route.
func TestLeaderPlanPatrolLegUsesCurrentGeometry(t *testing.T) {
	for _, tc := range []struct {
		name     string
		z        float32
		path     [][3]float32
		missing  bool
		maxSafeX float64
		age      uint64
	}{
		{"patrol overhead", 30, nil, false, 0, 0},
		{"out of sight", 10, nil, true, 0, 0},
		// A short announced segment can end before the intersection.
		// The patrol is still moving along its observed heading.
		{"continues south", 10, [][3]float32{{70, 80, 10}, {70, 65, 10}, {70, 45, 10}}, false, 39, 0},
		{"server turned east", 10, [][3]float32{{70, 80, 10}, {120, 80, 10}}, false, 0, 0},
		{"server crosses ahead", 10, [][3]float32{{70, 80, 10}, {55, 80, 10}, {55, 10, 10}}, false, 22, 0},
		{"descends to the route", 30, [][3]float32{{70, 80, 30}, {55, 45, 10}, {55, 10, 10}}, false, 22, 0},
		{"expired path", 10, [][3]float32{{70, 80, 10}, {55, 10, 10}}, false, 0, 10000},
		{"past the turn", 10, [][3]float32{{55, 10, 10}, {55, 80, 10}, {120, 80, 10}}, false, 0, 7000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
			o.Targets[fallbackGUID(fallbackNPC)].X = 90
			o.Players["3"].X = 12
			c := addPatrol(o, 70, 150)
			c.Z = tc.z
			walkPatrol(t, p, o, c, 70, 150, 135, 120, 105, 90, 80)
			if tc.missing {
				delete(o.Targets, fallbackGUID(clearPatrolNPC))
			}
			if tc.path != nil {
				c.Trajectory = &worldv1.CreatureTrajectory{Known: true, DurationMs: 10000, AgeMs: tc.age, LinearPathKnown: true}
				for _, pt := range tc.path {
					c.Trajectory.LinearPath = append(c.Trajectory.LinearPath, &worldv1.CreatureTrajectoryPoint{X: pt[0], Y: pt[1], Z: pt[2]})
				}
			}
			p.decide(observeSparseEncounter(t, p, o))
			waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 20, "maxAdvances": 1})
			d := p.decide(observeSparseEncounter(t, p, o))
			plan := settleAdvanceRoute(t, p, o, d, [3]float64{10, 10, 10}, [3]float64{90, 10, 10})
			for _, raw := range plan["history"].([]any) {
				h := raw.(map[string]any)
				if h["event"] != "advance_route" {
					continue
				}
				to, _ := plan["advanceTo"].(map[string]any)
				if tc.maxSafeX > 0 {
					if h["stop"] != "patrol_leg" || to != nil && to["x"].(float64) > tc.maxSafeX {
						t.Fatalf("must stop before patrol lane: %+v", h)
					}
				} else if to == nil || to["x"].(float64) < 55 || h["stop"] == "patrol_leg" {
					t.Fatalf("clear lane blocked: %+v", h)
				}
				return
			}
			t.Fatalf("missing advance route: %+v", plan["history"])
		})
	}
}
