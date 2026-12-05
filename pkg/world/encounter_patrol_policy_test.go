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
	player := func(x float64) map[string]any {
		return map[string]any{"x": x, "y": 0, "z": 0, "present": true, "aliveKnown": true, "alive": true, "positionKnown": true, "mapKnown": true, "mapId": 0}
	}
	return map[string]any{
		"nowMs": 1000, "sequence": "1", "clearances": map[string]any{"100": 3},
		"specification": map[string]any{"id": "inspected-door", "groupGuid": "7", "leaderGuid": "3", "mapId": 0, "visitId": "1",
			"anchor": p(0, 0), "laneStart": p(0, 0), "laneEnd": p(10, 0), "laneWidthYards": 0, "freshnessMs": 1000},
		"queue": []any{map[string]any{"targetGuid": "200", "encounterScope": "future_pull"}, map[string]any{"targetGuid": "100", "encounterScope": "future_pull"}},
		"observation": map[string]any{"sessionId": "patrol", "selfGuid": "4", "visitId": "1", "mapId": 0, "nearbyCreaturesComplete": true,
			"party": map[string]any{"group": map[string]any{"known": true, "inGroup": true, "groupGuid": "7", "leaderGuid": "3",
				"members": []any{map[string]any{"guid": "4", "online": true}, map[string]any{"guid": "3", "online": true}}}},
			"players": map[string]any{"4": player(0), "3": player(0)},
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
	if out := decide(); out["phase"] != "no_observed_patrol_conflict" {
		t.Fatal(out)
	}
	// Both received endpoints are outside the lane. The observed segment
	// crosses it; neither a straight endpoint prediction nor a period is needed.
	input["nowMs"], input["sequence"] = 1100, "2"
	patrolNPC(input)["x"], patrolNPC(input)["positionRevision"] = 20, "2"
	out := decide()
	if out["phase"] != "isolate_patrol" || out["targetGuid"] != "100" {
		t.Fatal(out)
	}
	if out["gameEffectClaimed"] != false {
		t.Fatal(out)
	}
	// Re-reading the same pose is not a new sighting, even if a caller
	// incorrectly gives its age as zero or advances health/sequence.
	input["nowMs"], input["sequence"] = 2200, "3"
	patrolNPC(input)["health"] = 900
	if out = decide(); out["phase"] != "hold" {
		t.Fatal("duplicate pose refreshed history", out)
	}
}

func TestPatrolUncertainAndOwnedWorkDoNotBecomeNewPulls(t *testing.T) {
	for _, change := range []string{"lost", "incomplete", "protected", "pending", "active", "active-scope-change", "radius", "regressed", "replacement", "party-lost"} {
		t.Run(change, func(t *testing.T) {
			host := urgencyModule(t, "encounter-patrol.lua", "return module.decide(frame.input)")
			input := patrolFacts()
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
			patrolNPC(input)["x"], patrolNPC(input)["positionRevision"] = 20, "2"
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
	patrolNPC(input)["x"], patrolNPC(input)["y"] = 0, 15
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
	patrolNPC(input)["y"], patrolNPC(input)["positionRevision"] = 25, "2"
	if got := decide(); got["phase"] != "isolate_patrol" {
		t.Fatal("ignored support position", got)
	}
	// A lane restage changes only patrol memory, never encounter membership.
	input["specification"].(map[string]any)["id"] = "another-inspected-door"
	if got := decide(); got["targetGuid"] != nil {
		t.Fatal("old motion admitted in new area", got)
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
	}
	addFallbackTarget(o, fallbackNPC, 0, 500)
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.Entry, npc.LevelKnown, npc.Level = 1, true, proto.Uint32(10)
	npc.PositionRevision, npc.PositionAgeMs = 1, proto.Uint64(0)
	npc.FactionTemplateHostileToSelf = proto.Bool(true)
	npc.Trajectory = &worldv1.CreatureTrajectory{Known: true, DurationMs: 1000, DestinationKnown: true, DestinationX: 20}
	first := p.decide(p.observe(o)).Output
	if plan, _ := first["patrolPlan"].(map[string]any); plan["phase"] != "hold" {
		t.Fatal(first)
	}
	time.Sleep(2 * time.Millisecond) // distinct received pose time, not a scheduling deadline
	npc.X, npc.PositionRevision = 8, 2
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
