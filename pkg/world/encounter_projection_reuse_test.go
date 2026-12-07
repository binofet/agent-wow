package world

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

func TestEncounterReusesPurePatrolProjectionsWithinOneDecision(t *testing.T) {
	path := filepath.Join(t.TempDir(), "intent.lua")
	if err := os.WriteFile(path, []byte(patrolPullIntent), 0600); err != nil {
		t.Fatal(err)
	}
	raw, err := exec.Command("python3", "-B", "../../dev/encounter-bundle", "--intent", path).CombinedOutput()
	if err != nil {
		t.Fatal(err, string(raw))
	}
	source := string(raw)
	const marker = "local patrol_policy = encounter_patrol"
	if strings.Count(source, marker) != 1 {
		t.Fatal("canonical patrol composition missing")
	}
	source = strings.Replace(source, marker, `local projection_calls={}
local original_clearances=encounter_movement_points.creature_clearances
encounter_movement_points.creature_clearances=function(obs,engaged)
 projection_calls[obs.selfGuid]=(projection_calls[obs.selfGuid] or 0)+1
 return original_clearances(obs,engaged)
end
local original_monitor=encounter_patrol.monitor
encounter_patrol.monitor=function(input)
 projection_calls.monitor=(projection_calls.monitor or 0)+1
 return original_monitor(input)
end
`+marker, 1)
	const result = "return {decide=decide, on_event=on_event,"
	if strings.Count(source, result) != 1 {
		t.Fatal("canonical encounter callback missing")
	}
	source = strings.Replace(source, result, `local measured_decide=decide
local function measured(frame)
 projection_calls={}
 local out=measured_decide(frame)
 out.projectionCalls=projection_calls
 return out
end
return {decide=measured, on_event=on_event,`, 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, source)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	p := &fallbackPolicyTest{t: t, host: host}
	obs := patrolRaw(t)
	obs["navigation"].(map[string]any)["movementPointsSupported"] = true
	obs["groundEffectsSupported"] = true
	targets := obs["targets"].(map[string]any)
	for i := 0; i < 24; i++ {
		id := strconv.Itoa(100 + i)
		n := patrolCreature(float64(40+i), "1")
		n["guid"], n["unitFlagsKnown"] = id, true
		targets[id] = n
	}
	check := func(sequence string, revision string) {
		t.Helper()
		out := p.decide(sequence).Output
		calls := out["projectionCalls"].(map[string]any)
		// One maximum-clearance projection per party member, plus the distinct
		// own-body projection which excludes engaged creatures from the route.
		if calls["monitor"] != float64(1) || calls["4"] != float64(2) || calls["3"] != float64(1) {
			t.Fatal("recomputed the same patrol projection in one decision", calls)
		}
		entities := out["patrolMonitor"].(map[string]any)["entities"].(map[string]any)
		if len(entities) != 26 || entities["100"].(map[string]any)["positionRevision"] != revision {
			t.Fatal("projection reuse discarded or froze observed entities", len(entities), entities["100"])
		}
	}
	seq := rawPatrolObserve(t, p, obs)
	check(seq, "1")
	// Reuse is only within a callback, never a sample-rate limit or a stale
	// cross-decision cache. Even the same observation gets a new timed monitor.
	check(seq, "1")
	targets["100"].(map[string]any)["positionRevision"] = "2"
	targets["100"].(map[string]any)["x"] = 39.0
	check(rawPatrolObserve(t, p, obs), "2")
}
