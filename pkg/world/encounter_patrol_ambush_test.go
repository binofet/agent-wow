package world

import (
	"context"
	"fmt"
	"strings"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"google.golang.org/protobuf/proto"
)

// The Dire Maul entrance tactic: hold in the cubby until one chosen patrol
// member walks into range of the firing point while its companions are far
// away, then run the ordinary ranged pull back to the cubby anchor.
func TestRangedPullAmbushWaitsForThePatrolInRangeAndAwayFromItsCompanions(t *testing.T) {
	p, o := newRangedRoutePolicy(t, "local encounter_intent={role='tank'}\n"), pullBackObservation()
	self := o.Players["4"]
	self.ClassKnown, self.ClassId = true, 1
	self.PositionRevision = 11
	self.GroundRunSpeed = proto.Float32(7)
	o.Navigation.BodyMovementSupported, o.Navigation.CreatureClearancesSupported = true, true
	o.Spells["355"] = &actionsv1.EncounterSpell{Known: true, Ready: true, Available: true, MetadataKnown: true, MaxRange: 30}
	patrol := o.Targets[fallbackGUID(fallbackNPC)]
	patrol.X = 50 // 36 yards from the firing point at (14,10,10)
	const companion = 9001
	addFallbackTarget(o, companion, 0, 1000)
	pair := o.Targets[fallbackGUID(companion)]
	pair.X, pair.Y, pair.Z = 20, 10, 10
	p.decide(observeSparseEncounter(t, p, o)) // Own stopped anchor witness.
	waitTaskCommand(t, p, map[string]any{"task": "ranged_pull", "id": "ambush", "targetGuid": fallbackGUID(fallbackNPC), "spellId": 355,
		"anchor":      map[string]any{"sessionId": fallbackSession, "selfGuid": "4", "visitId": "1", "mapId": 0, "positionRevision": "11", "x": 10, "y": 10, "z": 10},
		"firingPoint": map[string]any{"x": 14, "y": 10, "z": 10},
		"ambush":      map[string]any{"triggerYards": 25, "avoidGuids": []any{fallbackGUID(companion)}, "avoidYards": 30}})
	phase := func(want string) {
		t.Helper()
		out := p.decide(observeSparseEncounter(t, p, o)).Output
		task, _ := out["task"].(map[string]any)
		if task["phase"] != want || out["action"] != nil {
			t.Fatal("ambush phase", want, out)
		}
	}
	phase("waiting_for_patrol_position") // No fresh position is not "in range".
	patrol.Present = false               // Out of view on its loop: keep waiting.
	phase("waiting_for_patrol_position")
	patrol.Present = true
	patrol.PositionAgeMs, pair.PositionAgeMs = proto.Uint64(400), proto.Uint64(400)
	self.HealthKnown, self.Health, self.MaxHealth = true, 500, 1000
	phase("waiting_for_party_ready") // Never fire for a party that is still recovering.
	self.Health = 1000
	phase("waiting_for_patrol_in_range")
	patrol.X = 30 // 16 yards out, but its companion is 6 yards from the firing point.
	phase("waiting_for_patrol_separation")
	// The held ambush survives a policy reload with its own state.
	if _, err := p.host.Reload(context.Background(), rangedRouteSource(t, "local encounter_intent={role='tank'}\n")+"\n-- ambush reload", p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	phase("waiting_for_patrol_separation")
	pair.X = 80
	d := pullAction(t, p, o, "movement_owner")
	if a := d.Output["action"].(map[string]any); a["owner"] != "task:ambush" || a["mode"] != "acquire" {
		t.Fatal("fired ambush did not start the ordinary outbound pull", d.Output)
	}
	if ambush := d.Output["task"].(map[string]any)["ambush"].(map[string]any); ambush["fired"] != true {
		t.Fatal("ambush did not record its firing", d.Output)
	}
}

// A patroller already past its closest approach walks out of spell range
// while the tank walks to the firing point: closing ambushes fire only on a
// fresh reading nearer than the previous one.
func TestRangedPullClosingAmbushFiresOnlyWhileThePatrolApproaches(t *testing.T) {
	p, o := newRangedRoutePolicy(t, "local encounter_intent={role='tank'}\n"), pullBackObservation()
	self := o.Players["4"]
	self.ClassKnown, self.ClassId = true, 1
	self.PositionRevision = 11
	self.GroundRunSpeed = proto.Float32(7)
	o.Navigation.BodyMovementSupported, o.Navigation.CreatureClearancesSupported = true, true
	o.Spells["355"] = &actionsv1.EncounterSpell{Known: true, Ready: true, Available: true, MetadataKnown: true, MaxRange: 30}
	patrol := o.Targets[fallbackGUID(fallbackNPC)]
	patrol.X, patrol.PositionAgeMs = 30, proto.Uint64(400) // 16 yards from the firing point.
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "ranged_pull", "id": "ambush", "targetGuid": fallbackGUID(fallbackNPC), "spellId": 355,
		"anchor":      map[string]any{"sessionId": fallbackSession, "selfGuid": "4", "visitId": "1", "mapId": 0, "positionRevision": "11", "x": 10, "y": 10, "z": 10},
		"firingPoint": map[string]any{"x": 14, "y": 10, "z": 10},
		"ambush":      map[string]any{"triggerYards": 25, "closing": true}})
	phase := func(want string) {
		t.Helper()
		out := p.decide(observeSparseEncounter(t, p, o)).Output
		task, _ := out["task"].(map[string]any)
		if task["phase"] != want || out["action"] != nil {
			t.Fatal("ambush phase", want, out)
		}
	}
	phase("waiting_for_patrol_closing") // One reading has no direction.
	patrol.X = 33
	phase("waiting_for_patrol_closing") // In range but walking away.
	phase("waiting_for_patrol_closing") // A repeated reading is not an approach.
	patrol.PositionAgeMs = proto.Uint64(9000)
	phase("waiting_for_patrol_position") // Sparse updates leave gaps between readings...
	patrol.X, patrol.PositionAgeMs = 31, proto.Uint64(400)
	d := pullAction(t, p, o, "movement_owner") // ...but the next nearer reading is an approach.
	if ambush := d.Output["task"].(map[string]any)["ambush"].(map[string]any); ambush["fired"] != true {
		t.Fatal("approaching patrol did not fire after a stale reading", d.Output)
	}
}

func TestRangedPullClosingAmbushForgetsDirectionOutOfView(t *testing.T) {
	p, o := newRangedRoutePolicy(t, "local encounter_intent={role='tank'}\n"), pullBackObservation()
	self := o.Players["4"]
	self.ClassKnown, self.ClassId = true, 1
	self.PositionRevision = 11
	self.GroundRunSpeed = proto.Float32(7)
	o.Navigation.BodyMovementSupported, o.Navigation.CreatureClearancesSupported = true, true
	o.Spells["355"] = &actionsv1.EncounterSpell{Known: true, Ready: true, Available: true, MetadataKnown: true, MaxRange: 30}
	patrol := o.Targets[fallbackGUID(fallbackNPC)]
	patrol.X, patrol.PositionAgeMs = 33, proto.Uint64(400)
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "ranged_pull", "id": "ambush", "targetGuid": fallbackGUID(fallbackNPC), "spellId": 355,
		"anchor":      map[string]any{"sessionId": fallbackSession, "selfGuid": "4", "visitId": "1", "mapId": 0, "positionRevision": "11", "x": 10, "y": 10, "z": 10},
		"firingPoint": map[string]any{"x": 14, "y": 10, "z": 10},
		"ambush":      map[string]any{"triggerYards": 25, "closing": true}})
	phase := func(want string) {
		t.Helper()
		out := p.decide(observeSparseEncounter(t, p, o)).Output
		task, _ := out["task"].(map[string]any)
		if task["phase"] != want || out["action"] != nil {
			t.Fatal("ambush phase", want, out)
		}
	}
	phase("waiting_for_patrol_closing")
	patrol.Present = false
	phase("waiting_for_patrol_position")
	patrol.Present, patrol.X = true, 31
	phase("waiting_for_patrol_closing") // Out of view resets the direction.
	patrol.X = 29
	d := pullAction(t, p, o, "movement_owner")
	if ambush := d.Output["task"].(map[string]any)["ambush"].(map[string]any); ambush["fired"] != true {
		t.Fatal("approaching patrol did not fire the ambush", d.Output)
	}
}

func TestRangedPullAmbushRejectsMalformedRequests(t *testing.T) {
	for _, ambush := range []map[string]any{
		{"triggerYards": 0},
		{"triggerYards": 25, "avoidGuids": []any{fallbackGUID(fallbackNPC)}, "avoidYards": 30}, // Avoiding the target itself.
		{"triggerYards": 25, "avoidGuids": []any{"9001"}},                                      // No avoid distance.
		{"triggerYards": 25, "closing": "yes"},
	} {
		p, o := newRangedRoutePolicy(t, ""), pullBackObservation()
		o.Players["4"].PositionRevision = 11
		o.Navigation.BodyMovementSupported = true
		p.decide(observeSparseEncounter(t, p, o))
		waitTaskCommand(t, p, map[string]any{"task": "ranged_pull", "id": "ambush", "targetGuid": fallbackGUID(fallbackNPC), "spellId": 355,
			"anchor": map[string]any{"sessionId": fallbackSession, "selfGuid": "4", "visitId": "1", "mapId": 0, "positionRevision": "11", "x": 10, "y": 10, "z": 10},
			"ambush": ambush})
		if task, _ := p.decide(observeSparseEncounter(t, p, o)).Output["task"].(map[string]any); task != nil && task["id"] == "ambush" && task["phase"] != "rejected" {
			t.Fatal("accepted malformed ambush", ambush, task)
		}
	}
}

// Joel, DMW 15 Dec 19:50: "You should know the exact velocity of the patrol
// ... and the time it takes to draw and fire, so start the spell so it goes
// off exactly when you want to hit the target." With the patroller's server
// path observed, the closing ambush judges where it will be when the shot
// lands (cast time + lead), not where it stands now.
func TestRangedPullAmbushTimesTheShotFromThePatrolsPath(t *testing.T) {
	setup := func(fromX float32, toX float64) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
		p, o := newRangedRoutePolicy(t, "local encounter_intent={role='tank'}\n"), pullBackObservation()
		self := o.Players["4"]
		self.ClassKnown, self.ClassId = true, 1
		self.PositionRevision = 11
		self.GroundRunSpeed = proto.Float32(7)
		o.Navigation.BodyMovementSupported, o.Navigation.CreatureClearancesSupported = true, true
		o.Spells["355"] = &actionsv1.EncounterSpell{Known: true, Ready: true, Available: true, MetadataKnown: true, MaxRange: 30, CastTimeMs: 1000}
		patrol := o.Targets[fallbackGUID(fallbackNPC)]
		patrol.X, patrol.PositionAgeMs = fromX, proto.Uint64(100)
		// A 30 yd straight walk at 3 yd/s that has just started.
		patrol.Trajectory = &worldv1.CreatureTrajectory{Known: true, DurationMs: 10000, AgeMs: 0, DestinationKnown: true,
			DestinationX: float32(toX), DestinationY: 10, DestinationZ: 10, LinearPathKnown: true,
			LinearPath: []*worldv1.CreatureTrajectoryPoint{{X: fromX, Y: 10, Z: 10}, {X: float32(toX), Y: 10, Z: 10}}}
		p.decide(observeSparseEncounter(t, p, o))
		waitTaskCommand(t, p, map[string]any{"task": "ranged_pull", "id": "ambush", "targetGuid": fallbackGUID(fallbackNPC), "spellId": 355,
			"anchor":      map[string]any{"sessionId": fallbackSession, "selfGuid": "4", "visitId": "1", "mapId": 0, "positionRevision": "11", "x": 10, "y": 10, "z": 10},
			"firingPoint": map[string]any{"x": 14, "y": 10, "z": 10},
			"ambush":      map[string]any{"triggerYards": 25, "closing": true}})
		return p, o
	}
	// 27 yd out now (beyond 25), walking in at 3 yd/s: 1.4 s later it is at
	// about 23 yd, inside the trigger. The shot is pressed now, on one reading.
	p, o := setup(41, 11)
	d := pullAction(t, p, o, "movement_owner")
	a := d.Output["task"].(map[string]any)["ambush"].(map[string]any)
	// Predicted for the walk to the firing point plus the cast: inside the
	// 25 yd trigger, though it reads 27 yd now.
	if pr, _ := a["predicted"].(float64); a["fired"] != true || a["distance"] != float64(27) || pr > 25 || a["positionSource"] != "observed" {
		t.Fatalf("want the shot timed to land inside range: %+v", a)
	}
	// DMW 15 Dec 20:19: the observed reading is 9 s old (patrol positions
	// arrive per path segment), but the path says where it is: still shot.
	p, o = setup(41, 11)
	o.Targets[fallbackGUID(fallbackNPC)].PositionAgeMs = proto.Uint64(9000)
	o.Targets[fallbackGUID(fallbackNPC)].Trajectory.AgeMs = 0
	d = pullAction(t, p, o, "movement_owner")
	if a := d.Output["task"].(map[string]any)["ambush"].(map[string]any); a["fired"] != true ||
		a["positionSource"] != "path_estimate" || a["positionAgeMs"] != float64(0) {
		t.Fatalf("a stale reading on a known path did not fire as a marked path estimate: %+v", a)
	}
	// Bounded: a path whose end is long past (a missed move packet) is not an
	// estimate; the ambush waits for a position.
	p, o = setup(41, 11)
	o.Targets[fallbackGUID(fallbackNPC)].PositionAgeMs = proto.Uint64(20000)
	o.Targets[fallbackGUID(fallbackNPC)].Trajectory.AgeMs = 13000
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if task, _ := out["task"].(map[string]any); task["phase"] != "waiting_for_patrol_position" || out["action"] != nil {
		t.Fatalf("estimated far past the path's end: %+v", out["task"])
	}
	// A cyclic spline is not estimated either.
	p, o = setup(41, 11)
	o.Targets[fallbackGUID(fallbackNPC)].PositionAgeMs = proto.Uint64(9000)
	o.Targets[fallbackGUID(fallbackNPC)].Trajectory.Cyclic = true
	out = p.decide(observeSparseEncounter(t, p, o)).Output
	if task, _ := out["task"].(map[string]any); task["phase"] != "waiting_for_patrol_position" || out["action"] != nil {
		t.Fatalf("estimated along a cyclic spline: %+v", out["task"])
	}
	// 20 yd out (inside 25) but walking away: never shot.
	p, o = setup(34, 64)
	out = p.decide(observeSparseEncounter(t, p, o)).Output
	if task, _ := out["task"].(map[string]any); !strings.HasPrefix(fmt.Sprint(task["phase"]), "waiting_for_patrol_") || out["action"] != nil {
		t.Fatalf("shot a patroller walking away: task=%+v action=%+v", out["task"], out["action"])
	}
}

// DMW 15 Dec 20:55: Ironbark 2408 was seen only on the far side of its loop
// (1 of 14 samples within 40 yd), so it was never ambushed and its standing
// pull failed. The server's move packet names the waypoints it is walking:
// they join its observed path, and its approach is ambushed.
func TestLeaderPlanAmbushesAPatrolWhoseServerPathComesNear(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	delete(o.Targets, fallbackGUID(fallbackNPC))
	o.Players["3"].X = 12
	patrol := uint64(0xf130002c37000003)
	addFallbackTarget(o, patrol, 0, 1000)
	walker := o.Targets[fallbackGUID(patrol)]
	walker.FactionTemplateHostileToSelf = proto.Bool(true)
	walker.LevelKnown, walker.Level = true, proto.Uint32(60)
	// Seen only 58-70 yd out, walking south toward the anchor at (10,10).
	path := []*worldv1.CreatureTrajectoryPoint{}
	for y := float32(68); y >= 28; y -= 4 {
		path = append(path, &worldv1.CreatureTrajectoryPoint{X: 10, Y: y, Z: 10})
	}
	observe := func(packets int) {
		for i, y := range []float32{80, 74, 68} {
			walker.X, walker.Y, walker.Z = 10, y, 10
			walker.PositionRevision++
			// Each packet names its own leg: distinct durations.
			walker.Trajectory = &worldv1.CreatureTrajectory{Known: true, DurationMs: uint32(14000 + 1000*(i%packets)), DestinationKnown: true,
				DestinationX: 10, DestinationY: 28, DestinationZ: 10, LinearPathKnown: true, LinearPath: path}
			p.decide(observeSparseEncounter(t, p, o))
		}
	}
	// One move packet alone is a random-move spline, not a route.
	observe(1)
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv0", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 45, "maxAdvances": 0})
	for i := 0; i < 4; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		if strings.Contains(fmt.Sprint(d.Output), "patrol_ambush_planned") {
			t.Fatal("one packet qualified the ambush", d.Output)
		}
	}
	waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": "adv0"})
	p.decide(observeSparseEncounter(t, p, o))
	observe(2)
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "adv", "spellId": 3018, "settleMs": 0, "markIcon": 0, "areaYards": 45, "maxAdvances": 0})
	expectPatrolAmbush(t, p, o, fallbackGUID(patrol))
	d := p.decide(observeSparseEncounter(t, p, o))
	out := fmt.Sprint(d.Output)
	for _, want := range []string{"passesWalked:0", "qualifiedBy:server_route"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %s in %s", want, out)
		}
	}
}
