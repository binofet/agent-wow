package world

import (
	"context"
	"encoding/json"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/encoding/protojson"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func patrolProduction(t *testing.T) *fallbackPolicyTest {
	t.Helper()
	intent := `return {role="tank",patrol={id="cleared-test",groupGuid="7",leaderGuid="4",mapId=0,visitId="1",anchor={x=0,y=0,z=0},laneStart={x=0,y=0,z=0},laneEnd={x=5,y=0,z=0},laneWidthYards=0,freshnessMs=2500,lookaheadMs=2500,tankAnchors={{x=-8,y=0,z=0}},clearedAreas={{center={x=-4,y=0,z=0},radiusYards=12}},partyTetherYards=30}}`
	path := filepath.Join(t.TempDir(), "intent.lua")
	if err := os.WriteFile(path, []byte(intent), 0600); err != nil {
		t.Fatal(err)
	}
	code, err := exec.Command("python3", "-B", "../../dev/encounter-bundle", "--intent", path).CombinedOutput()
	if err != nil {
		t.Fatal(err, string(code))
	}
	vm, err := behavior.NewSession(context.Background(), fallbackSession, string(code))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(vm.Close)
	return &fallbackPolicyTest{t: t, host: vm}
}
func patrolRaw(t *testing.T) map[string]any {
	t.Helper()
	o := fallbackObservation()
	o.Party = nil
	raw, err := (protojson.MarshalOptions{EmitUnpopulated: true}).Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err = json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	fact := patrolFacts()["observation"].(map[string]any)
	m["party"] = fact["party"]
	m["party"].(map[string]any)["group"].(map[string]any)["leaderGuid"] = "4"
	m["players"] = fact["players"]
	for id, p := range m["players"].(map[string]any) {
		v := p.(map[string]any)
		v["healthKnown"], v["health"], v["maxHealth"], v["powerKnown"], v["power"], v["maxPower"], v["positionAgeMs"] = true, 1000, 1000, true, 1000, 1000, "45000"
		v["classKnown"], v["classId"], v["powerType"] = true, 5, 0
		if id == "4" {
			v["classId"], v["powerType"], v["groundRunSpeed"] = 1, 1, 7
		}
	}
	m["navigation"] = map[string]any{"bodyMovementSupported": true, "creatureClearancesSupported": true, "movementOwner": map[string]any{"active": false}, "motionUnconfirmed": false}
	m["nearbyCreaturesComplete"] = true
	m["meleeKnown"], m["activeMeleeTargetGuid"] = true, "100"
	m["targets"] = map[string]any{}
	m["engagement"] = map[string]any{}
	return m
}
func patrolCreature(x float64, revision string) map[string]any {
	return map[string]any{"guid": "100", "entry": 800, "present": true, "aliveKnown": true, "alive": true, "attackable": true, "mapKnown": true, "mapId": 0, "positionKnown": true, "positionRevision": revision, "positionAgeMs": "0", "x": x, "y": 0, "z": 0, "levelKnown": true, "level": 10, "factionTemplateHostileToSelf": true, "healthKnown": true, "health": 500, "maxHealth": 500, "combatReachKnown": true, "combatReach": 1.5}
}
func rawPatrolObserve(t *testing.T, p *fallbackPolicyTest, m map[string]any) string {
	t.Helper()
	seq, err := p.host.Enqueue(behavior.Event{Kind: "encounter_observation", Value: m})
	if err != nil {
		t.Fatal(err)
	}
	return fallbackGUID(seq)
}
func TestPatrolFullBundleCombatRepositionPreservesQueueLeaseAndUnknown(t *testing.T) {
	p := patrolProduction(t)
	m := patrolRaw(t)
	targets := m["targets"].(map[string]any)
	fight := patrolCreature(2, "1")
	fight["engaged"] = true
	targets["100"] = fight
	m["engagement"].(map[string]any)["100"] = map[string]any{"victimGuid": "4"}
	roamer := patrolCreature(25, "1")
	roamer["guid"], roamer["entry"] = "200", 801
	targets["200"] = roamer
	far := patrolCreature(200, "1")
	far["guid"], far["entry"], far["positionAgeMs"] = "300", 802, "60000"
	far["trajectory"] = map[string]any{"known": true, "stopped": true}
	targets["300"] = far
	first := p.decide(rawPatrolObserve(t, p, m)).Output
	time.Sleep(120 * time.Millisecond)
	roamer["x"], roamer["positionRevision"] = 24.0, "2"
	decision := p.decide(rawPatrolObserve(t, p, m))
	out := decision.Output
	action, _ := out["action"].(map[string]any)
	if action["capability"] != "move_body" {
		t.Fatal("did not propose actual combat anchor step", out)
	}
	if out["focusGuid"] != "100" || out["encounterOwnership"] == nil || len(out["queue"].([]any)) != len(first["queue"].([]any)) {
		t.Fatal("movement abandoned current queue/lease", out)
	}
	id, err := p.host.ReserveAction(decision)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionUnknown, Payload: map[string]any{"capability": "move_body"}}}); err != nil {
		t.Fatal(err)
	}
	roamer["positionRevision"] = "3"
	later := p.decide(rawPatrolObserve(t, p, m)).Output
	a, _ := later["action"].(map[string]any)
	if a["capability"] == "move_body" || later["patrolMonitor"] == nil || len(p.host.Outstanding()) != 1 {
		t.Fatal("unknown movement replayed or stopped monitoring", later)
	}
}
func TestPatrolFullBundleHoldsTypedShootWithoutInventingEngagement(t *testing.T) {
	p := patrolProduction(t)
	m := patrolRaw(t)
	m["activeMeleeTargetGuid"] = "0"
	targets := m["targets"].(map[string]any)
	target := patrolCreature(25, "1")
	targets["100"] = target
	m["spells"] = map[string]any{"3018": map[string]any{"known": true, "metadataKnown": true, "ready": true, "available": true, "capability": "generic", "castTimeMs": 0}}
	p.decide(rawPatrolObserve(t, p, m))
	time.Sleep(120 * time.Millisecond)
	target["x"], target["positionRevision"] = 24.0, "2"
	if _, err := p.host.Enqueue(behavior.Event{Kind: "command", Value: map[string]any{"task": "cast_spell", "id": "typed-shoot", "spellId": 3018, "targets": map[string]any{"mask": 2, "objectGuid": "100"}, "requirements": map[string]any{"stationary": false}}}); err != nil {
		t.Fatal(err)
	}
	out := p.decide(rawPatrolObserve(t, p, m)).Output
	if out["newPullHeld"] == nil || out["action"] != nil {
		t.Fatal("typed objectGuid Shoot bypassed patrol hold", out)
	}
	if len(p.host.Outstanding()) != 0 {
		t.Fatal("held proposal reserved a native action")
	}
}

func TestPatrolCombatAnchorCannotReplaceReactiveTaunt(t *testing.T) {
	p := patrolProduction(t)
	m := patrolRaw(t)
	targets := m["targets"].(map[string]any)
	fight := patrolCreature(2, "1")
	fight["engaged"] = true
	targets["100"] = fight
	m["engagement"].(map[string]any)["100"] = map[string]any{"victimGuid": "3"}
	roamer := patrolCreature(25, "1")
	roamer["guid"], roamer["entry"] = "200", 801
	targets["200"] = roamer
	taunt := map[string]any{"355": map[string]any{"known": true, "metadataKnown": true, "ready": true, "available": true, "familyId": 355, "rank": 1, "castTimeMs": 0, "powerType": 1, "cost": "0", "maxRange": 30, "globalCooldownMs": 1500}}
	m["spells"] = map[string]any{}
	p.decide(rawPatrolObserve(t, p, m))
	m["spells"] = taunt
	time.Sleep(120 * time.Millisecond)
	roamer["x"], roamer["positionRevision"] = 24.0, "2"
	out := p.decide(rawPatrolObserve(t, p, m)).Output
	action, _ := out["action"].(map[string]any)
	if out["patrolSpatial"].(map[string]any)["phase"] != "reposition" || action["capability"] != "cast_spell" || action["spellId"] != float64(355) {
		t.Fatal("patrol movement replaced reactive defense", out)
	}
}
