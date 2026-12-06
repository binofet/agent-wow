package world

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

func patrolFacts() map[string]any {
	p := func(x, y float64) map[string]any { return map[string]any{"x": x, "y": y, "z": 0} }
	player := func(guid string, x float64) map[string]any {
		return map[string]any{"guid": guid, "x": x, "y": 0, "z": 0, "present": true, "aliveKnown": true, "alive": true,
			"positionKnown": true, "positionRevision": "1", "positionAgeKnown": true, "positionAgeMs": "0",
			"movementKnown": true, "levelKnown": true, "level": 10, "mapKnown": true, "mapId": 0}
	}
	return map[string]any{
		"nowMs": 1000, "sequence": "1", "clearances": map[string]any{"100": 3},
		"specification": map[string]any{"id": "inspected-door", "groupGuid": "7", "leaderGuid": "3", "mapId": 0, "visitId": "1",
			"anchor": p(0, 0), "laneStart": p(0, 0), "laneEnd": p(10, 0), "laneWidthYards": 0, "freshnessMs": 1000},
		"queue": []any{map[string]any{"targetGuid": "200", "encounterScope": "future_pull"}, map[string]any{"targetGuid": "100", "encounterScope": "future_pull"}},
		"observation": map[string]any{"sessionId": "patrol", "selfGuid": "4", "visitId": "1", "mapId": 0, "nearbyCreaturesComplete": true,
			"party": map[string]any{"group": map[string]any{"known": true, "inGroup": true, "groupGuid": "7", "leaderGuid": "3",
				"members": []any{map[string]any{"guid": "4", "online": true}, map[string]any{"guid": "3", "online": true}}}},
			"players": map[string]any{"4": player("4", 0), "3": player("3", 0)},
			"targets": map[string]any{"100": map[string]any{"entry": 1, "present": true, "aliveKnown": true, "alive": true, "attackable": true,
				"mapKnown": true, "mapId": 0, "factionTemplateHostileToSelf": true, "positionKnown": true, "positionRevision": "1", "positionAgeMs": "0",
				"x": -10, "y": 0, "z": 0, "trajectory": map[string]any{"known": true, "durationMs": 1000, "destinationKnown": true, "destinationX": 20}}}},
	}
}

func patrolNPC(input map[string]any) map[string]any {
	return input["observation"].(map[string]any)["targets"].(map[string]any)["100"].(map[string]any)
}

func TestPatrolObservedCrossingRecommendsExistingQueueWithoutMutatingIt(t *testing.T) {
	host := urgencyModule(t, "encounter-patrol.lua", "return module.decide(frame.input)")
	input := patrolFacts()
	decide := func() map[string]any {
		t.Helper()
		before, _ := json.Marshal(input)
		out, err := host.Decide(context.Background(), input)
		if err != nil {
			t.Fatal(err)
		}
		after, _ := json.Marshal(input)
		if string(before) != string(after) {
			t.Fatal("patrol helper mutated observations or queue")
		}
		input["memory"] = out.Output["memory"]
		return out.Output["plan"].(map[string]any)
	}
	if out := decide(); out["phase"] != "hold" {
		t.Fatal(out)
	}
	// Both received endpoints are outside. Their chord is only a possible
	// route: an unreported turn could pass around the working area instead.
	input["nowMs"], input["sequence"] = 1100, "2"
	patrolNPC(input)["x"], patrolNPC(input)["positionRevision"] = 20, "2"
	out := decide()
	if out["phase"] != "hold" || out["targetGuid"] != nil {
		t.Fatal(out)
	}
	input["nowMs"], input["sequence"] = 1200, "3"
	patrolNPC(input)["x"], patrolNPC(input)["positionRevision"] = 5, "3"
	out = decide()
	if out["phase"] != "isolate_patrol" || out["targetGuid"] != "100" {
		t.Fatal("actual in-area sample did not permit isolation guidance", out)
	}
	if out["gameEffectClaimed"] != false {
		t.Fatal(out)
	}
	// Re-reading the same pose is not a new sighting, even if a caller
	// incorrectly gives its age as zero or advances health/sequence.
	input["nowMs"], input["sequence"] = 2300, "4"
	patrolNPC(input)["health"] = 900
	if out = decide(); out["phase"] != "no_observed_patrol_conflict" {
		t.Fatal("expired duplicate pose retained a spatial veto", out)
	}
	row := input["memory"].(map[string]any)["tracks"].(map[string]any)["100"].(map[string]any)
	if row["revision"] != "3" || row["atMs"] != float64(1200) || row["continuous"] != false {
		t.Fatal("duplicate pose refreshed or erased history", row)
	}
}

func TestPatrolUncertainAndOwnedWorkDoNotBecomeNewPulls(t *testing.T) {
	for _, change := range []string{"lost", "incomplete", "protected", "pending", "active", "active-scope-change", "radius", "regressed", "replacement", "party-lost"} {
		t.Run(change, func(t *testing.T) {
			host := urgencyModule(t, "encounter-patrol.lua", "return module.decide(frame.input)")
			input := patrolFacts()
			patrolNPC(input)["x"] = 5
			step := func() map[string]any {
				t.Helper()
				out, err := host.Decide(context.Background(), input)
				if err != nil {
					t.Fatal(err)
				}
				input["memory"] = out.Output["memory"]
				return out.Output["plan"].(map[string]any)
			}
			step()
			input["nowMs"] = 1100
			patrolNPC(input)["x"], patrolNPC(input)["positionRevision"] = 8, "2"
			if got := step(); got["phase"] != "isolate_patrol" {
				t.Fatal(got)
			}
			input["nowMs"] = 1200
			obs := input["observation"].(map[string]any)
			want := "hold"
			switch change {
			case "lost":
				delete(obs["targets"].(map[string]any), "100")
			case "incomplete":
				obs["nearbyCreaturesComplete"] = false
			case "protected":
				input["queue"].([]any)[1].(map[string]any)["protected"] = true
			case "pending":
				input["pending"] = true
			case "active":
				input["inCombat"], want = true, "current_encounter"
			case "active-scope-change":
				input["inCombat"], want = true, "current_encounter"
				input["specification"].(map[string]any)["visitId"] = "2"
			case "radius":
				input["clearances"] = map[string]any{}
			case "regressed":
				patrolNPC(input)["positionRevision"] = "1"
			case "replacement":
				patrolNPC(input)["entry"] = 2
			case "party-lost":
				delete(obs["players"].(map[string]any), "3")
			}
			if got := step(); got["phase"] != want || got["targetGuid"] != nil {
				t.Fatal(got)
			}
		})
	}
}

func TestPatrolUsesPartyFootprintAndResetsDifferentScope(t *testing.T) {
	host := urgencyModule(t, "encounter-patrol.lua", "return module.decide(frame.input)")
	input := patrolFacts()
	obs := input["observation"].(map[string]any)
	obs["players"].(map[string]any)["3"].(map[string]any)["y"] = 20
	patrolNPC(input)["x"], patrolNPC(input)["y"] = 0, 18
	decide := func() map[string]any {
		t.Helper()
		out, err := host.Decide(context.Background(), input)
		if err != nil {
			t.Fatal(err)
		}
		input["memory"] = out.Output["memory"]
		return out.Output["plan"].(map[string]any)
	}
	decide()
	input["nowMs"] = 1100
	patrolNPC(input)["y"], patrolNPC(input)["positionRevision"] = 22, "2"
	if got := decide(); got["phase"] != "isolate_patrol" {
		t.Fatal("ignored support position", got)
	}
	// A lane restage changes only patrol memory, never encounter membership.
	input["specification"].(map[string]any)["id"] = "another-inspected-door"
	if got := decide(); got["targetGuid"] != nil {
		t.Fatal("old motion admitted in new area", got)
	}
}

func TestPatrolOldPoseReplayCannotManufactureMotion(t *testing.T) {
	host := urgencyModule(t, "encounter-patrol.lua", "return module.decide(frame.input)")
	input := patrolFacts()
	npc := patrolNPC(input)
	npc["x"], npc["trajectory"] = 5, map[string]any{"known": true, "stopped": true}
	for _, step := range []struct {
		at       int
		revision string
		x        int
	}{{1000, "10", 5}, {1100, "11", 5}, {1200, "9", -10}, {1300, "11", 5}} {
		input["nowMs"], npc["positionRevision"], npc["x"] = step.at, step.revision, step.x
		out, err := host.Decide(context.Background(), input)
		if err != nil {
			t.Fatal(err)
		}
		input["memory"] = out.Output["memory"]
		if out.Output["plan"].(map[string]any)["targetGuid"] != nil {
			t.Fatal("stale replay became observed movement", out.Output)
		}
		if step.revision == "9" {
			tracks := out.Output["memory"].(map[string]any)["tracks"].(map[string]any)
			if tracks["100"].(map[string]any)["revision"] != "11" {
				t.Fatal("regressed revision replaced accepted sighting", tracks)
			}
		}
	}
}

func TestPatrolVisibilityGapRetainsRevisionFloorAndBreaksContinuity(t *testing.T) {
	host := urgencyModule(t, "encounter-patrol.lua", "return module.decide(frame.input)")
	input := patrolFacts()
	npc := patrolNPC(input)
	npc["x"], npc["trajectory"] = 5, map[string]any{"known": true, "stopped": true}
	obs := input["observation"].(map[string]any)
	step := func() map[string]any {
		t.Helper()
		out, err := host.Decide(context.Background(), input)
		if err != nil {
			t.Fatal(err)
		}
		input["memory"] = out.Output["memory"]
		return out.Output["plan"].(map[string]any)
	}
	npc["positionRevision"] = "10"
	step()
	input["nowMs"], npc["positionRevision"] = 1100, "11"
	step()
	input["nowMs"], obs["targets"] = 1200, map[string]any{}
	step()
	tracks := input["memory"].(map[string]any)["tracks"].(map[string]any)
	if tracks["100"].(map[string]any)["revision"] != "11" {
		t.Fatal("lost the accepted floor", tracks)
	}
	obs["targets"] = map[string]any{"100": npc}
	input["nowMs"], npc["x"], npc["positionRevision"], npc["positionAgeMs"] = 1300, 20, "9", "430"
	if got := step(); got["targetGuid"] != nil {
		t.Fatal(got)
	}
	input["nowMs"], npc["x"], npc["positionRevision"], npc["positionAgeMs"] = 1400, 5, "11", "300"
	if got := step(); got["targetGuid"] != nil {
		t.Fatal("replayed old pose counted as movement", got)
	}
	input["nowMs"], npc["positionRevision"], npc["positionAgeMs"] = 1500, "12", "0"
	step()
	input["nowMs"], npc["x"], npc["positionRevision"], npc["trajectory"] = 1600, 8, "13", map[string]any{"known": true}
	if got := step(); got["phase"] != "isolate_patrol" {
		t.Fatal("fresh movement did not restore guidance", got)
	}
}

func TestPatrolPartyPoseProvenanceAndCombatChase(t *testing.T) {
	for _, mode := range []string{"moving", "unknown-movement", "unknown-age", "unknown-level", "peer-estimate", "own-estimate-without-nav", "own-written", "old-stopped", "combat-chase"} {
		t.Run(mode, func(t *testing.T) {
			host := urgencyModule(t, "encounter-patrol.lua", "return module.decide(frame.input)")
			input := patrolFacts()
			patrolNPC(input)["x"] = 5
			obs := input["observation"].(map[string]any)
			peer := obs["players"].(map[string]any)["3"].(map[string]any)
			own := obs["players"].(map[string]any)["4"].(map[string]any)
			want := "hold"
			switch mode {
			case "moving":
				peer["moving"] = true
			case "unknown-movement":
				delete(peer, "movementKnown")
			case "unknown-age":
				delete(peer, "positionAgeKnown")
			case "unknown-level":
				delete(peer, "levelKnown")
			case "peer-estimate":
				peer["positionEstimated"] = true
			case "own-estimate-without-nav":
				own["positionEstimated"] = true
			case "own-written":
				own["positionEstimated"] = true
				obs["navigation"] = map[string]any{"motionUnconfirmed": false}
				want = "isolate_patrol"
			case "old-stopped":
				peer["positionAgeMs"] = "1000000"
				want = "isolate_patrol"
			case "combat-chase":
				input["engaged"] = map[string]any{"100": true}
				input["inCombat"] = true
				want = "current_encounter"
			}
			for n := 0; n < 2; n++ {
				input["nowMs"] = 1000 + n*100
				patrolNPC(input)["x"], patrolNPC(input)["positionRevision"] = 5+n*3, []string{"1", "2"}[n]
				out, err := host.Decide(context.Background(), input)
				if err != nil {
					t.Fatal(err)
				}
				input["memory"] = out.Output["memory"]
				if n == 1 && out.Output["plan"].(map[string]any)["phase"] != want {
					t.Fatal(out.Output)
				}
			}
			if mode == "combat-chase" {
				input["engaged"], input["inCombat"], input["nowMs"] = map[string]any{}, false, 1200
				patrolNPC(input)["trajectory"] = map[string]any{"known": true, "stopped": true}
				patrolNPC(input)["positionRevision"] = "3"
				out, err := host.Decide(context.Background(), input)
				if err != nil {
					t.Fatal(err)
				}
				if out.Output["plan"].(map[string]any)["phase"] != "no_observed_patrol_conflict" {
					t.Fatal("combat chase became a patrol after reset", out.Output)
				}
			}
		})
	}
}

func TestPatrolFightRetiresHistoryBeforeUnverifiedPartyEarlyReturn(t *testing.T) {
	host := urgencyModule(t, "encounter-patrol.lua", "return module.decide(frame.input)")
	input := patrolFacts()
	npc := patrolNPC(input)
	npc["x"], npc["trajectory"] = 5, map[string]any{"known": true, "stopped": true}
	step := func() map[string]any {
		t.Helper()
		out, err := host.Decide(context.Background(), input)
		if err != nil {
			t.Fatal(err)
		}
		input["memory"] = out.Output["memory"]
		return out.Output["plan"].(map[string]any)
	}
	step()
	peer := input["observation"].(map[string]any)["players"].(map[string]any)["3"].(map[string]any)
	peer["moving"] = true
	input["nowMs"], input["inCombat"], input["engaged"] = 1100, true, map[string]any{"100": true}
	npc["x"], npc["positionRevision"], npc["trajectory"] = 8, "2", map[string]any{"known": true}
	if got := step(); got["phase"] != "current_encounter" {
		t.Fatal(got)
	}
	peer["moving"] = false
	input["nowMs"], input["inCombat"], input["engaged"] = 1200, false, map[string]any{}
	npc["positionRevision"], npc["trajectory"] = "3", map[string]any{"known": true, "stopped": true}
	if got := step(); got["phase"] != "no_observed_patrol_conflict" {
		t.Fatal("hidden combat chase survived early return", got)
	}
}

func TestPatrolReadinessGapRequiresTwoNewSightings(t *testing.T) {
	for _, missing := range []string{"moving-party", "missing-targets", "missing-queue"} {
		t.Run(missing, func(t *testing.T) {
			host := urgencyModule(t, "encounter-patrol.lua", "return module.decide(frame.input)")
			input := patrolFacts()
			npc := patrolNPC(input)
			obs := input["observation"].(map[string]any)
			npc["x"], npc["trajectory"] = 5, map[string]any{"known": true, "stopped": true}
			step := func() map[string]any {
				t.Helper()
				out, err := host.Decide(context.Background(), input)
				if err != nil {
					t.Fatal(err)
				}
				input["memory"] = out.Output["memory"]
				return out.Output["plan"].(map[string]any)
			}
			npc["positionRevision"] = "10"
			step()
			input["nowMs"], npc["positionRevision"] = 1100, "11"
			step()
			peer := obs["players"].(map[string]any)["3"].(map[string]any)
			queue := input["queue"]
			input["nowMs"] = 1200
			switch missing {
			case "moving-party":
				peer["moving"] = true
				obs["targets"] = map[string]any{}
			case "missing-targets":
				delete(obs, "targets")
			case "missing-queue":
				delete(input, "queue")
			}
			step()
			peer["moving"] = false
			obs["targets"] = map[string]any{"100": npc}
			input["queue"] = queue
			input["nowMs"], npc["x"], npc["positionRevision"], npc["trajectory"] = 1300, 8, "12", map[string]any{"known": true}
			if got := step(); got["targetGuid"] != nil {
				t.Fatal("first post-gap sighting used interrupted baseline", got)
			}
			input["nowMs"], npc["x"], npc["positionRevision"] = 1400, 9, "13"
			if got := step(); got["phase"] != "isolate_patrol" {
				t.Fatal("two genuine new sightings failed", got)
			}
		})
	}
}

func TestPatrolUnknownMovingCreatureFactsHold(t *testing.T) {
	for _, field := range []string{"factionTemplateHostileToSelf", "aliveKnown"} {
		t.Run(field, func(t *testing.T) {
			host := urgencyModule(t, "encounter-patrol.lua", "return module.decide(frame.input)")
			input := patrolFacts()
			delete(patrolNPC(input), field)
			out, err := host.Decide(context.Background(), input)
			if err != nil {
				t.Fatal(err)
			}
			if out.Output["plan"].(map[string]any)["phase"] != "hold" {
				t.Fatal(out.Output)
			}
		})
	}
}

func TestPatrolFullBundleKeepsActualFightAndQueueAcrossPolicyReload(t *testing.T) {
	intent := `return {patrol={id="door",groupGuid="7",leaderGuid="3",mapId=0,visitId="1",anchor={x=0,y=0,z=0},laneStart={x=0,y=0,z=0},laneEnd={x=10,y=0,z=0},laneWidthYards=0,freshnessMs=1000}}`
	path := filepath.Join(t.TempDir(), "intent.lua")
	if err := os.WriteFile(path, []byte(intent), 0600); err != nil {
		t.Fatal(err)
	}
	data, err := exec.Command("python3", "-B", "../../dev/encounter-bundle", "--intent", path).CombinedOutput()
	if err != nil {
		t.Fatalf("production composition: %v: %s", err, data)
	}
	source := string(data)
	host, err := behavior.NewSession(context.Background(), fallbackSession, source)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p := &fallbackPolicyTest{t: t, host: host}
	o := fallbackObservation()
	o.NearbyCreaturesComplete = true
	o.Party = &actionsv1.EncounterParty{Group: fallbackRoster(true)}
	o.Players["3"] = fallbackPlayer(3)
	for _, player := range o.Players {
		player.PositionKnown, player.LevelKnown, player.Level = true, true, 10
		player.PositionRevision, player.PositionAgeKnown, player.MovementKnown = 1, true, true
	}
	addFallbackTarget(o, fallbackNPC, 0, 500)
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.Entry, npc.LevelKnown, npc.Level = 1, true, proto.Uint32(10)
	npc.PositionRevision, npc.PositionAgeMs = 1, proto.Uint64(0)
	npc.FactionTemplateHostileToSelf = proto.Bool(true)
	npc.Trajectory = &worldv1.CreatureTrajectory{Known: true, DurationMs: 1000, DestinationKnown: true, DestinationX: 20}
	first := p.decide(p.observe(o)).Output
	if plan, _ := first["patrolPlan"].(map[string]any); plan["priorityApplied"] == true || plan["targetGuid"] != nil {
		t.Fatal("unqualified movement became a pull priority", first)
	}
	time.Sleep(2 * time.Millisecond) // distinct received pose time, not a scheduling deadline
	npc.X, npc.PositionRevision, npc.UnitFlagsKnown = 8, 2, true
	npc.Trajectory = &worldv1.CreatureTrajectory{Known: true, LinearPathKnown: true, NodeCount: 1, LinearPath: []*worldv1.CreatureTrajectoryPoint{{X: 8}, {X: 20}}, DurationMs: 1000, DestinationKnown: true, DestinationX: 20}
	second := p.decide(p.observe(o)).Output
	if second["patrolPlan"].(map[string]any)["phase"] != "isolate_patrol" {
		t.Fatal(second)
	}
	if !reflect.DeepEqual(first["queue"], second["queue"]) {
		t.Fatal("guidance changed target queue")
	}
	stale := p.decide("1").Output
	if got := stale["patrolPlan"].(map[string]any); got["phase"] != "hold" || got["reason"] != "current_encounter_sequence_required" {
		t.Fatal("stale caller got a patrol recommendation", stale)
	}
	// Policy reload retains its normal encounter checkpoint and patrol memory.
	if _, err := p.host.Reload(context.Background(), source+"\n-- patrol reload", p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	addFallbackTarget(o, fallbackNPC+1, fallbackLeader, 100)
	out := p.decide(p.observe(o)).Output
	if out["patrolPlan"].(map[string]any)["phase"] != "current_encounter" || out["focusGuid"] != fallbackGUID(fallbackNPC+1) {
		t.Fatal("patrol guidance displaced an actual attacker", out)
	}
}
