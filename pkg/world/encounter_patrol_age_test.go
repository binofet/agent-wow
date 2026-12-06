package world

import (
	"math"
	"testing"
)

// The creature receive-time/pose pairs and current leg come from the retained
// second-fight tree diagnosis. Party positions, radius and cleared area below
// are explicitly synthetic: this tests prediction, not the original aggro cause.
func agedTreePatrol(t *testing.T) (map[string]any, map[string]any) {
	t.Helper()
	in := patrolFacts()
	obs := in["observation"].(map[string]any)
	obs["selfGuid"] = "3"
	for _, raw := range obs["players"].(map[string]any) {
		p := raw.(map[string]any)
		p["x"], p["y"], p["z"] = -75.0, 195.0, -3.4745212
	}
	spec := in["specification"].(map[string]any)
	spec["freshnessMs"], spec["lookaheadMs"] = 30000, 5000
	spec["laneStart"] = map[string]any{"x": -75, "y": 190, "z": -3.4745212}
	spec["laneEnd"] = map[string]any{"x": -75, "y": 200, "z": -3.4745212}
	spec["tankAnchors"] = []any{map[string]any{"x": -80, "y": 190, "z": -3.4745212}}
	spec["clearedAreas"] = []any{map[string]any{"center": map[string]any{"x": -77, "y": 192, "z": -3.4745212}, "radiusYards": 10}}
	in["clearances"].(map[string]any)["100"] = 22
	npc := patrolNPC(in)
	npc["entry"], npc["x"], npc["y"], npc["z"] = 11459, 12.8024, 215.186, -4.9858027
	npc["trajectory"] = map[string]any{"known": true, "durationMs": 12600, "ageMs": "0", "destinationKnown": true,
		"destinationX": -22.1961, "destinationY": 215.231, "destinationZ": -4.9858036}
	in["nowMs"] = 1917520
	motionStep(t, in)
	in["nowMs"], in["sequence"] = 1930129, "2"
	npc["x"], npc["y"], npc["z"], npc["positionRevision"] = -22.1961, 215.231, -4.9858036, "2"
	npc["trajectory"] = map[string]any{"known": true, "durationMs": 19595, "ageMs": "0", "destinationKnown": true,
		"destinationX": -76.6187, "destinationY": 216.042, "destinationZ": -4.985802}
	motionStep(t, in)
	in["nowMs"], in["sequence"] = 1942016, "3"
	npc["positionAgeMs"] = "11887"
	npc["trajectory"].(map[string]any)["ageMs"] = "11887"
	return in, npc
}

func TestPatrolAgedReceivedTreePoseWarnsBeforeContact(t *testing.T) {
	in, _ := agedTreePatrol(t)
	out := motionStep(t, in)
	monitor := out["monitor"].(map[string]any)
	e := monitor["entities"].(map[string]any)["100"].(map[string]any)
	if monitor["holdNewPull"] != true || e["timeToDangerMs"] == nil || e["timeToDangerMs"].(float64) <= 0 {
		t.Fatal("aged source start hid the approaching tree before contact", e)
	}
	row := out["memory"].(map[string]any)["entities"].(map[string]any)["100"].(map[string]any)
	if row["x"] != -22.1961 || row["y"] != 215.231 || row["atMs"] != float64(1930129) || row["revision"] != "2" {
		t.Fatal("prediction rewrote received facts", row)
	}
	p, ok := e["predictedCurrentPosition"].(map[string]any)
	if !ok || math.Abs(p["x"].(float64)-(-55.19048670790705)) > .001 || e["predictionAgeMs"] != float64(11887) || e["gameEffectClaimed"] != false {
		t.Fatal("current geometry was not explicitly age-advanced prediction", e)
	}
	spatial := out["spatial"].(map[string]any)
	if spatial["phase"] != "reposition" || math.Abs(spatial["currentClearanceYards"].(float64)-(e["closestDistanceYards"].(float64)-22)) > .00001 {
		t.Fatal("spatial response did not use the same approaching geometry", spatial, e)
	}
}

func TestPatrolAgedProjectionRejectsUnknownStaleAndContradictoryEvidence(t *testing.T) {
	for _, mode := range []string{"stale", "removed", "first-pose", "replacement", "expired-trajectory", "turned-trajectory", "transport-trajectory"} {
		t.Run(mode, func(t *testing.T) {
			in, npc := agedTreePatrol(t)
			obs := in["observation"].(map[string]any)
			switch mode {
			case "stale":
				in["specification"].(map[string]any)["freshnessMs"] = 10000
			case "removed":
				delete(obs["targets"].(map[string]any), "100")
			case "first-pose":
				delete(in, "memory")
			case "replacement":
				obs["sessionId"] = "replacement"
			case "expired-trajectory":
				npc["trajectory"].(map[string]any)["durationMs"] = 11000
			case "turned-trajectory":
				npc["trajectory"].(map[string]any)["destinationX"] = 30
			case "transport-trajectory":
				npc["trajectory"].(map[string]any)["transportRelative"] = true
			}
			out := motionStep(t, in)
			e := out["monitor"].(map[string]any)["entities"].(map[string]any)["100"].(map[string]any)
			if e["predictedCurrentPosition"] != nil || e["direction"] != "unknown" || e["timeToDangerMs"] != nil {
				t.Fatal("unknown evidence became an age-advanced current position", e)
			}
		})
	}
}

func TestPatrolProjectionStopsAtKnownLegEnd(t *testing.T) {
	in, npc := agedTreePatrol(t)
	in["nowMs"] = 1930129 + 19000
	npc["positionAgeMs"] = "19000"
	npc["trajectory"].(map[string]any)["ageMs"] = "19000"
	out := motionStep(t, in)
	e := out["monitor"].(map[string]any)["entities"].(map[string]any)["100"].(map[string]any)
	if e["predictionAgeMs"] != float64(19000) || e["predictionHorizonMs"] != float64(595) {
		t.Fatal("projection continued past the remaining observed leg", e)
	}
}

func TestPatrolRelativeMotionAlignsDifferentActorSampleAges(t *testing.T) {
	in := patrolFacts()
	in["specification"].(map[string]any)["freshnessMs"] = 30000
	npc := patrolNPC(in)
	npc["trajectory"], npc["x"] = nil, 25
	players := in["observation"].(map[string]any)["players"].(map[string]any)
	for _, p := range players {
		p.(map[string]any)["moving"] = true
	}
	motionStep(t, in)
	in["nowMs"], in["sequence"] = 2000, "2"
	npc["x"], npc["positionRevision"] = 20, "2"
	for _, p := range players {
		v := p.(map[string]any)
		v["x"], v["positionRevision"] = 2, "2"
	}
	motionStep(t, in)
	in["nowMs"], in["sequence"] = 3000, "3"
	npc["positionAgeMs"] = "1000"
	for _, p := range players {
		v := p.(map[string]any)
		v["x"], v["positionRevision"], v["positionAgeMs"] = 3, "3", "500"
	}
	out := motionStep(t, in)
	entities := out["monitor"].(map[string]any)["entities"].(map[string]any)
	e := entities["100"].(map[string]any)
	p := entities["4"].(map[string]any)
	if e["distanceYards"] != float64(11) || e["relativeToGuid"] == nil ||
		e["predictedCurrentPosition"].(map[string]any)["x"] != float64(15) ||
		p["predictedCurrentPosition"].(map[string]any)["x"] != float64(4) {
		t.Fatal("relative motion mixed different source-time positions", e, p)
	}
	row := out["memory"].(map[string]any)["entities"].(map[string]any)["4"].(map[string]any)
	if row["x"] != float64(3) || row["atMs"] != float64(2500) {
		t.Fatal("party prediction refreshed its received position", row)
	}
}

func TestPatrolSpatialCannotClearAnAgedUnknownMover(t *testing.T) {
	in := patrolFacts()
	obs := in["observation"].(map[string]any)
	obs["selfGuid"] = "3"
	players := obs["players"].(map[string]any)
	delete(players, "4")
	obs["party"].(map[string]any)["group"].(map[string]any)["members"] = []any{map[string]any{"guid": "3", "online": true}}
	spec := in["specification"].(map[string]any)
	spec["freshnessMs"], spec["lookaheadMs"] = 30000, 5000
	spec["tankAnchors"] = []any{map[string]any{"x": -5, "y": 0, "z": 0}}
	spec["clearedAreas"] = []any{map[string]any{"center": map[string]any{"x": 0, "y": 0, "z": 0}, "radiusYards": 10}}
	npc := patrolNPC(in)
	npc["trajectory"], npc["x"] = nil, 20
	in["clearances"].(map[string]any)["100"] = 10
	in["nowMs"] = 12000
	motionStep(t, in)
	in["nowMs"], in["sequence"] = 13000, "2"
	npc["x"], npc["positionRevision"] = 18, "2"
	// Three synthetic actors: the tank, one measured threat and one mover
	// whose only received pose is 10s old. Its current position stays unknown.
	unknown := map[string]any{}
	for k, v := range npc {
		unknown[k] = v
	}
	unknown["x"], unknown["positionRevision"], unknown["positionAgeMs"], unknown["movementFlags"] = -300, "1", "10000", 1
	obs["targets"].(map[string]any)["200"] = unknown
	in["clearances"].(map[string]any)["200"] = 22
	out := motionStep(t, in)
	monitor := out["monitor"].(map[string]any)
	e := monitor["entities"].(map[string]any)["200"].(map[string]any)
	if e["predictionUnknown"] != true || e["predictedCurrentPosition"] != nil || len(monitor["threats"].([]any)) == 0 {
		t.Fatal("fixture did not retain unknown coverage beside a measured threat", monitor)
	}
	if out["spatial"].(map[string]any)["phase"] == "reposition" {
		t.Fatal("spatial certified clearance inside the aged mover's unknown reach", out["spatial"])
	}
	row := out["memory"].(map[string]any)["entities"].(map[string]any)["200"].(map[string]any)
	if row["x"] != float64(-300) || row["atMs"] != float64(3000) || row["revision"] != "1" {
		t.Fatal("unknown uncertainty refreshed the original pose", row)
	}
}
