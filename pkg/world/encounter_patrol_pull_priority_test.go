package world

import (
	"context"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const patrolPullIntent = `return {role="tank",patrol={id="patrol-first",groupGuid="7",leaderGuid="4",mapId=0,visitId="1",anchor={x=0,y=0,z=0},laneStart={x=0,y=0,z=0},laneEnd={x=30,y=0,z=0},laneWidthYards=0,freshnessMs=1000,lookaheadMs=5000}}
`

func patrolPullFixture(t *testing.T, freshness ...string) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	intent := patrolPullIntent
	if len(freshness) == 1 {
		intent = strings.Replace(intent, "freshnessMs=1000", "freshnessMs="+freshness[0], 1)
	}
	return patrolPullFixtureIntent(t, intent)
}

func patrolPullFixtureIntent(t *testing.T, intent string) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "intent.lua")
	if err := os.WriteFile(path, []byte(intent), 0600); err != nil {
		t.Fatal(err)
	}
	raw, err := exec.Command("python3", "-B", "../../dev/encounter-bundle", "--intent", path).CombinedOutput()
	if err != nil {
		t.Fatal(err, string(raw))
	}
	h, err := behavior.NewSession(context.Background(), fallbackSession, string(raw))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	p := &fallbackPolicyTest{t: t, host: h}
	o := fallbackObservation()
	o.NearbyCreaturesComplete = true
	o.Party = &actionsv1.EncounterParty{Group: fallbackRoster(true)}
	o.Party.Group.LeaderGuid = 4
	o.Players["3"] = fallbackPlayer(3)
	for _, u := range o.Players {
		u.HealthKnown = true
		u.Health = 100
		u.MaxHealth = 100
		u.PowerKnown = true
		u.Power = 100
		u.MaxPower = 100
		u.CombatKnown = true
	}
	o.Targets = map[string]*actionsv1.EncounterCreature{}
	o.Engagement = map[string]*actionsv1.EncounterEngagement{}
	for _, u := range o.Players {
		u.PositionKnown = true
		u.PositionRevision = 1
		u.PositionAgeKnown = true
		u.LevelKnown = true
		u.Level = 10
		u.MovementKnown = true
	}
	for i := uint64(0); i < 2; i++ {
		addFallbackTarget(o, fallbackNPC+i, 0, 1000)
		n := o.Targets[fallbackGUID(fallbackNPC+i)]
		n.Entry = 800
		n.LevelKnown = true
		n.Level = proto.Uint32(10)
		n.UnitFlagsKnown = true
		n.PositionRevision = 1
		n.PositionAgeMs = proto.Uint64(0)
		n.FactionTemplateHostileToSelf = proto.Bool(true)
		n.X = 24 - float32(i)*4
	}
	o.Targets[fallbackGUID(fallbackNPC)].Health = 100 // ordinary queue prefers the stationary future pack
	o.Spells = map[string]*actionsv1.EncounterSpell{"3018": {Known: true, Ready: true, Available: true, MetadataKnown: true, Capability: "generic", MinRange: 5, MaxRange: 35}}
	o.MeleeKnown = true
	p.decide(observeRanged(t, p, o, true))
	waitTaskCommand(t, p, map[string]any{"task": "lead_objective", "id": "patrol-first-pull", "sessionId": fallbackSession, "selfGuid": "4", "groupGuid": "7", "visitId": "1", "mapId": 0, "anchor": map[string]any{"x": 0, "y": 0, "z": 0}, "radiusYards": 50, "entries": []any{800}, "minHealthPercent": 80, "minManaPercent": 65, "pullSpellId": 3018, "pullMinRangeYards": 8})
	return p, o
}
func ordinaryPatrol(n *actionsv1.EncounterCreature) {
	n.Trajectory = &worldv1.CreatureTrajectory{Known: true, LinearPathKnown: true, NodeCount: 1, LinearPath: []*worldv1.CreatureTrajectoryPoint{{X: n.X}, {X: 15}}, DurationMs: 10000, DestinationKnown: true, DestinationX: 15}
}
func movePatrolSample(n *actionsv1.EncounterCreature) {
	time.Sleep(2 * time.Millisecond)
	n.X -= .02
	n.PositionRevision++
	ordinaryPatrol(n)
}
func TestPatrolFirstChangesActualNextPullAndLeadShot(t *testing.T) {
	p, o := patrolPullFixture(t)
	stationary, patrol := fallbackGUID(fallbackNPC), fallbackGUID(fallbackNPC+1)
	n := o.Targets[patrol]
	first := p.decide(observeRanged(t, p, o, true))
	if first.Output["leadObjective"].(map[string]any)["selectedGuid"] != stationary {
		t.Fatal("fixture lacks prior untouched stationary choice", first.Output)
	}
	movePatrolSample(n)
	next := p.decide(observeRanged(t, p, o, true))
	if next.Output["nextPullGuid"] != patrol || next.Output["leadObjective"].(map[string]any)["selectedGuid"] != patrol {
		t.Fatal("patrol guidance did not change actual queue/objective", next.Output)
	}
	rangedReady(o, fallbackNPC+1)
	d := p.decide(observeRanged(t, p, o, true))
	a, _ := d.Output["action"].(map[string]any)
	if a["capability"] != "approach_target" || a["targetGuid"] != patrol {
		t.Fatal("first selected approach was not the patrol", d.Output)
	}
	settleRangedAim(t, p, d, patrol, false)
	rangedReady(o, fallbackNPC+1)
	d = p.decide(observeRanged(t, p, o, true))
	a, _ = d.Output["action"].(map[string]any)
	targets, _ := a["targets"].(map[string]any)
	if a["capability"] != "cast_spell" || a["spellId"] != float64(3018) || targets["objectGuid"] != patrol || d.Output["actionRequestId"] == nil {
		t.Fatal("actual first shot was not the observed patrol", d.Output)
	}
	if o.Targets[patrol].Engaged || d.Output["focusGuid"] != patrol {
		t.Fatal("pull planning manufactured engagement", d.Output)
	}
}
func TestPatrolFirstRejectsCombatChaseForcedAndStaleMotion(t *testing.T) {
	for _, kind := range []string{"foreign_chase", "combat_flag", "knockback_only", "protected", "stale_pose", "scope"} {
		t.Run(kind, func(t *testing.T) {
			p, o := patrolPullFixture(t)
			n := o.Targets[fallbackGUID(fallbackNPC+1)]
			adverse := func() {
				switch kind {
				case "foreign_chase":
					n.AttackObservation = &actionsv1.EncounterAttackObservation{VictimKnown: true, VictimGuid: 99}
				case "combat_flag":
					n.UnitFlags = 0x80000
				case "knockback_only":
					n.Trajectory.LinearPathKnown = false
				case "protected":
					n.Protected = true
				case "stale_pose":
					n.PositionAgeMs = proto.Uint64(5000)
					n.Trajectory.AgeMs = 5000
				case "scope":
					o.VisitId = 2
				}
			}
			ordinaryPatrol(n)
			adverse()
			p.decide(observeRanged(t, p, o, true))
			movePatrolSample(n)
			adverse()
			d := p.decide(observeRanged(t, p, o, true))
			plan, _ := d.Output["patrolPlan"].(map[string]any)
			if plan["priorityApplied"] == true || plan["phase"] == "isolate_patrol" {
				t.Fatal("non-roaming/replaced evidence promoted a new pull", kind, d.Output)
			}
		})
	}
}

func TestPatrolFirstKeepsCurrentFightAndControlledSurvivor(t *testing.T) {
	for _, controlled := range []bool{false, true} {
		p, o := patrolPullFixture(t)
		n := o.Targets[fallbackGUID(fallbackNPC+1)]
		ordinaryPatrol(n)
		p.decide(observeRanged(t, p, o, true))
		movePatrolSample(n)
		addFallbackTarget(o, fallbackNPC, 4, 100)
		o.Targets[fallbackGUID(fallbackNPC)].Protected = controlled
		d := p.decide(observeRanged(t, p, o, true))
		if d.Output["nextPullGuid"] != nil || func() any { v, _ := d.Output["patrolPlan"].(map[string]any); return v["priorityApplied"] }() == true {
			t.Fatal("future patrol replaced witnessed encounter/CC survivor", d.Output)
		}
	}
}
func TestPatrolFirstKeepsUnknownObjectiveAndExplicitHumanOrder(t *testing.T) {
	for _, kind := range []string{"unknown_shot", "explicit_order"} {
		t.Run(kind, func(t *testing.T) {
			p, o := patrolPullFixture(t)
			stationary := fallbackGUID(fallbackNPC)
			p.decide(observeRanged(t, p, o, true))
			rangedReady(o, fallbackNPC)
			if kind == "unknown_shot" {
				d := p.decide(observeRanged(t, p, o, true))
				a, _ := d.Output["action"].(map[string]any)
				if a["capability"] == "approach_target" {
					settleRangedAim(t, p, d, stationary, false)
					rangedReady(o, fallbackNPC)
					d = p.decide(observeRanged(t, p, o, true))
					a, _ = d.Output["action"].(map[string]any)
				}
				if a["capability"] != "cast_spell" {
					t.Fatal(d.Output)
				}
				id, e := p.host.ReserveAction(d)
				if e != nil {
					t.Fatal(e)
				}
				_, e = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionUnknown, Payload: map[string]any{"capability": "cast_spell", "policy_request_id": d.Output["actionRequestId"], "target_guid": stationary, "spell_id": 3018}}})
				if e != nil {
					t.Fatal(e)
				}
			} else {
				waitTaskCommand(t, p, map[string]any{"task": "engage", "targetGuid": stationary})
			}
			n := o.Targets[fallbackGUID(fallbackNPC+1)]
			ordinaryPatrol(n)
			p.decide(observeRanged(t, p, o, true))
			movePatrolSample(n)
			d := p.decide(observeRanged(t, p, o, true))
			if d.Output["nextPullGuid"] == fallbackGUID(fallbackNPC+1) || d.Output["leadObjective"].(map[string]any)["selectedGuid"] != stationary {
				t.Fatal("patrol replaced entered/explicit choice", kind, d.Output)
			}
			if kind == "unknown_shot" {
				v, e := p.host.State(context.Background())
				if e != nil {
					t.Fatal(e)
				}
				if len(v.Pending) != 1 || v.Pending[0].Outcome != behavior.ActionUnknown {
					t.Fatal("old UNKNOWN custody disappeared", v.Pending)
				}
			}
		})
	}
}

func TestPatrolFirstLocalRecedingRoamerPrecedesReachableStationary(t *testing.T) {
	p, o := patrolPullFixture(t)
	waitTaskCommand(t, p, map[string]any{"task": "lead_objective", "id": "future-local-work", "sessionId": fallbackSession, "selfGuid": "4", "groupGuid": "7", "visitId": "1", "mapId": 0, "anchor": map[string]any{"x": 0, "y": 0, "z": 0}, "radiusYards": 100, "entries": []any{800}, "minHealthPercent": 80, "minManaPercent": 65, "pullSpellId": 3018, "pullMinRangeYards": 8})
	n := o.Targets[fallbackGUID(fallbackNPC+1)]
	n.X = 90
	n.PositionRevision++ // A new received location cannot borrow the earlier revision.
	ordinaryPatrol(n)
	n.Trajectory.DestinationX = 95
	n.Trajectory.LinearPath[1].X = 95
	d := p.decide(observeRanged(t, p, o, true))
	plan, _ := d.Output["patrolPlan"].(map[string]any)
	leader, _ := d.Output["leadObjective"].(map[string]any)
	if d.Output["nextPullGuid"] != fallbackGUID(fallbackNPC+1) || plan["priorityApplied"] != true || leader["selectedGuid"] != fallbackGUID(fallbackNPC+1) || leader["phase"] != "guardian_selected" || d.Output["action"] != nil {
		t.Fatal("local moving-away patrol was skipped for reachable stationary pack or chased", d.Output)
	}
	if d.Output["patrolMonitor"].(map[string]any)["holdNewPull"] != false {
		t.Fatal("fixture is merely an imminent feet/lane collision", d.Output)
	}
	// Joel's progress requirement replaces the old passive wait outside bow
	// range: an authorized in-area patrol gets the existing bounded approach.
	d = p.decide(observeRanged(t, p, o, true))
	a, _ := d.Output["action"].(map[string]any)
	if a["capability"] != "approach_target" || a["targetGuid"] != fallbackGUID(fallbackNPC+1) || a["rangeYards"] != float64(35) || a["minRangeYards"] != float64(8) || a["requireLos"] != true || d.Output["actionRequestId"] == nil {
		t.Fatal("authorized far patrol remained an indefinite passive wait", d.Output)
	}
}
func TestPatrolFirstObservedDeathAllowsStationaryNext(t *testing.T) {
	p, o := patrolPullFixture(t)
	n := o.Targets[fallbackGUID(fallbackNPC+1)]
	ordinaryPatrol(n)
	p.decide(observeRanged(t, p, o, true))
	rangedReady(o, fallbackNPC+1)
	d := p.decide(observeRanged(t, p, o, true))
	settleRangedAim(t, p, d, fallbackGUID(fallbackNPC+1), false)
	rangedReady(o, fallbackNPC+1)
	d = p.decide(observeRanged(t, p, o, true))
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionConfirmed, Payload: map[string]any{"capability": "cast_spell", "policy_request_id": d.Output["actionRequestId"], "target_guid": fallbackGUID(fallbackNPC + 1), "spell_id": 3018, "transport_written": true, "server_cast_go": true}}})
	if err != nil {
		t.Fatal(err)
	}
	n.Alive = proto.Bool(false)
	n.Health = 0
	d = p.decide(observeRanged(t, p, o, true))
	if d.Output["nextPullGuid"] != fallbackGUID(fallbackNPC) || d.Output["leadObjective"].(map[string]any)["selectedGuid"] != fallbackGUID(fallbackNPC) {
		t.Fatal("actual patrol death did not release stationary next choice", d.Output)
	}
}

func TestPatrolFirstStillYieldsToUsefulHealing(t *testing.T) {
	p, o := patrolPullFixture(t)
	n := o.Targets[fallbackGUID(fallbackNPC+1)]
	ordinaryPatrol(n)
	heal := standingHealObservation()
	o.Healing = heal.Healing
	o.WorldObservationRevision = 1
	o.Spells["2050"] = heal.Spells["2050"]
	o.Players["3"].Health = 20
	d := p.decide(observeRanged(t, p, o, true))
	a, _ := d.Output["action"].(map[string]any)
	if a["capability"] != "heal" || a["targetGuid"] != "3" || a["spellId"] != float64(2050) || d.Output["actionRequestId"] != nil {
		t.Fatal("patrol priority displaced useful healing", d.Output)
	}
}

func TestPatrolFirstRetainsReceivedOrdinaryLegBeyondRawPoseFreshness(t *testing.T) {
	p, o := patrolPullFixture(t, "1")
	time.Sleep(10 * time.Millisecond)
	n := o.Targets[fallbackGUID(fallbackNPC+1)]
	ordinaryPatrol(n)
	n.PositionAgeMs = proto.Uint64(5)
	n.Trajectory.AgeMs = 5
	d := p.decide(observeRanged(t, p, o, true))
	plan, _ := d.Output["patrolPlan"].(map[string]any)
	if d.Output["nextPullGuid"] != fallbackGUID(fallbackNPC+1) || plan["priorityApplied"] != true || n.GetPositionAgeMs() != 5 {
		t.Fatal("valid received OOC leg was erased or raw pose age fabricated", d.Output)
	}
}

func TestPatrolFirstKeepsOriginalReceivedPathEpochAndIdentity(t *testing.T) {
	for _, kind := range []string{"frozen_age", "regressed_age", "changed_duration", "changed_points"} {
		t.Run(kind, func(t *testing.T) {
			host := urgencyModule(t, "encounter-patrol.lua", "return module.decide(frame.input)")
			input := patrolFacts()
			input["requireOrdinaryOutOfCombatMotion"] = true
			n := patrolNPC(input)
			n["x"], n["unitFlagsKnown"] = 5, true
			n["trajectory"] = map[string]any{"known": true, "linearPathKnown": true, "nodeCount": 1, "linearPath": []any{map[string]any{"x": 5}, map[string]any{"x": 10}}, "durationMs": 1000, "ageMs": "0", "destinationKnown": true, "destinationX": 10}
			first, err := host.Decide(context.Background(), input)
			if err != nil {
				t.Fatal(err)
			}
			if first.Output["plan"].(map[string]any)["phase"] != "isolate_patrol" {
				t.Fatal("fixture lacks qualified received leg", first.Output)
			}
			input["memory"] = first.Output["memory"]
			input["nowMs"], input["sequence"] = 3000, "2"
			path := n["trajectory"].(map[string]any)
			if kind == "regressed_age" {
				n["positionAgeMs"] = "1"
				path["ageMs"] = "1"
			}
			if kind == "changed_duration" {
				path["durationMs"] = 10000
			}
			if kind == "changed_points" {
				path["durationMs"] = 10000
				path["linearPath"] = []any{map[string]any{"x": 5}, map[string]any{"x": 11}}
				path["destinationX"] = 11
			}
			next, err := host.Decide(context.Background(), input)
			if err != nil {
				t.Fatal(err)
			}
			if next.Output["plan"].(map[string]any)["phase"] == "isolate_patrol" {
				t.Fatal("same-revision expired/changed leg was refreshed", kind, next.Output)
			}
			row := next.Output["memory"].(map[string]any)["tracks"].(map[string]any)["100"].(map[string]any)
			if row["atMs"] != float64(1000) {
				t.Fatal("old epoch was changed", row)
			}
			input["memory"] = next.Output["memory"]
			input["nowMs"] = 3100
			n["positionRevision"] = "2"
			n["positionAgeMs"] = "0"
			path["ageMs"] = "0"
			resumed, err := host.Decide(context.Background(), input)
			if err != nil {
				t.Fatal(err)
			}
			if resumed.Output["plan"].(map[string]any)["phase"] != "isolate_patrol" {
				t.Fatal("new actual received leg remained permanently blocked", resumed.Output)
			}
		})
	}
}

// A short received leg that the next decision must see as current, then as
// expired. Lua measures a leg against its own clock from the observation's
// capture, so the leg must outlast a slow first decision: 50 ms failed at
// random under -race on shared CI runners (16 Dec). The speed is unchanged.
const (
	shortPatrolLegMs    = 1500
	shortPatrolLegYards = .6
	expiredPatrolLegMs  = shortPatrolLegMs + 100
)

func TestPatrolFirstRetainsKnownLocalRoamerAcrossWaypointPause(t *testing.T) {
	p, o := patrolPullFixture(t)
	patrol := fallbackGUID(fallbackNPC + 1)
	n := o.Targets[patrol]
	ordinaryPatrol(n)
	n.Trajectory.DurationMs = shortPatrolLegMs
	n.Trajectory.LinearPath[1].X = n.X - shortPatrolLegYards
	n.Trajectory.DestinationX = n.X - shortPatrolLegYards
	first := p.decide(observeRanged(t, p, o, true))
	if first.Output["nextPullGuid"] != patrol {
		t.Fatal("fixture lacks observed local patrol priority", first.Output)
	}
	// A received 2.958s leg in the live run expired before the next 7–20s
	// waypoint update. Scale time only: identity stays known, prediction expires.
	time.Sleep(expiredPatrolLegMs * time.Millisecond)
	n.PositionAgeMs = proto.Uint64(expiredPatrolLegMs)
	n.Trajectory.AgeMs = expiredPatrolLegMs
	d := p.decide(observeRanged(t, p, o, true))
	plan, _ := d.Output["patrolPlan"].(map[string]any)
	evidence, _ := plan["evidence"].(map[string]any)
	if d.Output["nextPullGuid"] != patrol || plan["priorityApplied"] != true || evidence["motionSource"] != "previously_observed_ooc_roamer" || evidence["requiresCurrentObservation"] != true {
		t.Fatal("expired leg erased known local patrol priority", d.Output)
	}
	if d.Output["action"] != nil || d.Output["actionRequestId"] != nil {
		t.Fatal("historical roaming was treated as a current executable pose", d.Output)
	}
	if n.GetPositionAgeMs() != expiredPatrolLegMs || n.Trajectory.GetAgeMs() != expiredPatrolLegMs {
		t.Fatal("retaining patrol identity refreshed received facts")
	}
	// A newly received leg reacquires geometry without replaying a prior shot.
	movePatrolSample(n)
	n.PositionAgeMs = proto.Uint64(0)
	d = p.decide(observeRanged(t, p, o, true))
	plan = d.Output["patrolPlan"].(map[string]any)
	evidence = plan["evidence"].(map[string]any)
	if d.Output["nextPullGuid"] != patrol || evidence["motionSource"] != "received_ordinary_path" || evidence["requiresCurrentObservation"] == true {
		t.Fatal("actual new leg did not reacquire patrol geometry", d.Output)
	}
}

func TestPatrolFirstKnownRoamerRetentionKeepsItsIdentityAndLocalScope(t *testing.T) {
	for _, kind := range []string{"same_actor", "death", "entry", "visit", "area", "outside_area", "absent", "combat", "foreign_target"} {
		t.Run(kind, func(t *testing.T) {
			host := urgencyModule(t, "encounter-patrol.lua", "return module.decide(frame.input)")
			input := patrolFacts()
			input["requireOrdinaryOutOfCombatMotion"] = true
			input["workingArea"] = map[string]any{"id": "local-work", "anchor": map[string]any{"x": 0, "y": 0, "z": 0}, "radiusYards": 50}
			n := patrolNPC(input)
			n["x"], n["unitFlagsKnown"] = 5, true
			n["trajectory"] = map[string]any{"known": true, "linearPathKnown": true, "nodeCount": 1, "linearPath": []any{map[string]any{"x": 5}, map[string]any{"x": 10}}, "durationMs": 1000, "ageMs": "0", "destinationKnown": true, "destinationX": 10}
			first, err := host.Decide(context.Background(), input)
			if err != nil {
				t.Fatal(err)
			}
			if first.Output["plan"].(map[string]any)["phase"] != "isolate_patrol" {
				t.Fatal("fixture lacks witnessed local roamer", first.Output)
			}
			input["memory"] = first.Output["memory"]
			input["nowMs"], input["sequence"] = 3000, "2"
			n["positionAgeMs"] = "2000"
			n["trajectory"].(map[string]any)["ageMs"] = "2000"
			switch kind {
			case "death":
				n["alive"] = false
			case "entry":
				n["entry"] = 801
			case "visit":
				input["observation"].(map[string]any)["visitId"] = "2"
			case "area":
				input["workingArea"].(map[string]any)["id"] = "new-work"
			case "outside_area":
				n["positionRevision"], n["x"] = "2", 200
			case "absent":
				n["present"] = false
			case "combat":
				n["unitFlags"] = 0x80000
			case "foreign_target":
				n["attackObservation"] = map[string]any{"targetKnown": true, "targetGuid": "99"}
			}
			d, err := host.Decide(context.Background(), input)
			if err != nil {
				t.Fatal(err)
			}
			plan := d.Output["plan"].(map[string]any)
			if (plan["phase"] == "isolate_patrol") != (kind == "same_actor") {
				t.Fatal("historical patrol classification crossed its actual identity/local scope", kind, d.Output)
			}
			if kind == "same_actor" {
				evidence := plan["evidence"].(map[string]any)
				if evidence["currentMotionKnown"] != false || evidence["requiresCurrentObservation"] != true || evidence["lastObservedRoamingAtMs"] != float64(1000) {
					t.Fatal("retained roaming was promoted into new current movement evidence", d.Output)
				}
			}
		})
	}
}

func TestPatrolFirstHistoricalRoamerCannotStartMeleeObjective(t *testing.T) {
	p, o := patrolPullFixture(t, "1")
	waitTaskCommand(t, p, map[string]any{"task": "lead_objective", "id": "melee-local-work", "sessionId": fallbackSession, "selfGuid": "4", "groupGuid": "7", "visitId": "1", "mapId": 0, "anchor": map[string]any{"x": 0, "y": 0, "z": 0}, "radiusYards": 50, "entries": []any{800}, "minHealthPercent": 80, "minManaPercent": 65})
	patrol := fallbackGUID(fallbackNPC + 1)
	n := o.Targets[patrol]
	ordinaryPatrol(n)
	n.Trajectory.DurationMs = shortPatrolLegMs
	n.Trajectory.LinearPath[1].X, n.Trajectory.DestinationX = n.X-shortPatrolLegYards, n.X-shortPatrolLegYards
	first := p.decide(observeRanged(t, p, o, true))
	if first.Output["nextPullGuid"] != patrol {
		t.Fatal("fixture lacks observed roamer priority", first.Output)
	}
	time.Sleep(expiredPatrolLegMs * time.Millisecond)
	n.PositionAgeMs, n.Trajectory.AgeMs = proto.Uint64(expiredPatrolLegMs), expiredPatrolLegMs
	d := p.decide(observeRanged(t, p, o, true))
	plan := d.Output["patrolPlan"].(map[string]any)
	if plan["evidence"].(map[string]any)["requiresCurrentObservation"] != true || d.Output["nextPullGuid"] != patrol {
		t.Fatal("expired leg lost historical local patrol priority", d.Output)
	}
	if d.Output["action"] != nil || d.Output["actionRequestId"] != nil || d.Output["leadObjective"].(map[string]any)["phase"] != "waiting_for_patrol_observation" {
		t.Fatal("historical roaming authorized an ordinary melee approach or attack", d.Output)
	}
}
