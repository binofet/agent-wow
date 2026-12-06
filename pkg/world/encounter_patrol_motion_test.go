package world

import (
	"context"
	"testing"
)

func motionStep(t *testing.T, input map[string]any) map[string]any {
	t.Helper()
	host := urgencyModule(t, "encounter-patrol.lua", `local m=module.observe(frame.input);local v={};for k,x in pairs(frame.input)do v[k]=x end;v.memory=m;return {memory=m,monitor=module.monitor(v),spatial=module.spatial({observation=v.observation,specification=v.specification,memory=m,monitor=module.monitor(v),clearances=v.clearances})}`)
	out, err := host.Decide(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	input["memory"] = out.Output["memory"]
	return out.Output
}

func TestPatrolMeasuredRelativeMotionAndPrediction(t *testing.T) {
	for _, mode := range []string{"approaching", "receding", "crossing", "stationary", "party-moving"} {
		t.Run(mode, func(t *testing.T) {
			in := patrolFacts()
			in["nowMs"] = 1000
			npc := patrolNPC(in)
			npc["trajectory"] = nil
			npc["x"], npc["y"] = 20, 0
			if mode == "receding" {
				npc["x"] = 15
			}
			if mode == "crossing" {
				npc["x"], npc["y"] = -10, 10
			}
			motionStep(t, in)
			in["nowMs"], in["sequence"] = 2000, "2"
			npc["positionRevision"] = "2"
			switch mode {
			case "approaching":
				npc["x"] = 15
			case "receding":
				npc["x"] = 20
			case "crossing":
				npc["x"] = 0
			case "party-moving":
				players := in["observation"].(map[string]any)["players"].(map[string]any)
				for _, p := range players {
					v := p.(map[string]any)
					v["x"], v["positionRevision"], v["moving"] = 5, "2", true
				}
			}
			out := motionStep(t, in)
			mon := out["monitor"].(map[string]any)
			e := mon["entities"].(map[string]any)["100"].(map[string]any)
			want := mode
			if mode == "party-moving" {
				want = "approaching"
			}
			if e["direction"] != want {
				t.Fatal(mode, out)
			}
			if mode == "approaching" && e["timeToDangerMs"] != float64(2400) {
				t.Fatal("incorrect measured closing time", e)
			}
			if mode == "receding" && e["timeToDangerMs"] != nil {
				t.Fatal("receding became future impact", e)
			}
		})
	}
}

func TestPatrolContinuousMotionSurvivesCombatRestPendingAndOwnMovement(t *testing.T) {
	in := patrolFacts()
	obs := in["observation"].(map[string]any)
	targets := obs["targets"].(map[string]any)
	npc := patrolNPC(in)
	npc["x"] = 20
	npc["trajectory"] = nil
	// Already engaged enemy remains owned; a different roamer arrives after pull.
	in["engaged"] = map[string]any{"200": true}
	in["inCombat"], in["pending"], in["resting"] = true, true, true
	targets["200"] = map[string]any{"present": true, "alive": true, "engaged": true}
	obs["players"].(map[string]any)["4"].(map[string]any)["moving"] = true
	delete(targets, "100")
	motionStep(t, in) // the initial fight had no patrol witness
	targets["100"] = npc
	in["nowMs"], in["sequence"] = 1100, "2"
	motionStep(t, in)
	in["nowMs"], in["sequence"] = 2100, "3"
	npc["x"], npc["positionRevision"] = 15, "2"
	out := motionStep(t, in)
	m := out["monitor"].(map[string]any)
	if m["entities"].(map[string]any)["100"].(map[string]any)["direction"] != "approaching" || m["holdNewPull"] != true {
		t.Fatal("combat/busy early return hid motion", out)
	}
	if in["engaged"].(map[string]any)["200"] != true {
		t.Fatal("monitor changed actual engagement")
	}
}

func TestPatrolMotionRejectsGapsReplaysReplacementAndTeleport(t *testing.T) {
	for _, mode := range []string{"gap", "reused-pose", "regressed-time", "teleport", "entry", "session", "visit", "same-pose-stale"} {
		t.Run(mode, func(t *testing.T) {
			in := patrolFacts()
			npc := patrolNPC(in)
			npc["x"] = 20
			npc["trajectory"] = nil
			motionStep(t, in)
			in["nowMs"], in["sequence"] = 2000, "2"
			npc["x"], npc["positionRevision"] = 15, "2"
			motionStep(t, in)
			obs := in["observation"].(map[string]any)
			in["nowMs"], in["sequence"] = 3000, "3"
			npc["x"], npc["positionRevision"] = 10, "3"
			switch mode {
			case "gap":
				in["nowMs"] = 6000
			case "reused-pose":
				npc["positionRevision"] = "2"
			case "regressed-time":
				npc["positionAgeMs"] = "2000"
			case "teleport":
				npc["x"] = 1000
			case "entry":
				npc["entry"] = 2
			case "session":
				obs["sessionId"] = "replacement"
			case "visit":
				obs["visitId"] = "2"
			case "same-pose-stale":
				in["nowMs"] = 6000
				npc["x"], npc["positionRevision"] = 15, "2"
			}
			out := motionStep(t, in)
			e := out["monitor"].(map[string]any)["entities"].(map[string]any)["100"].(map[string]any)
			if e["direction"] != "unknown" || e["timeToDangerMs"] != nil {
				t.Fatal("invented continuity", mode, out)
			}
		})
	}
}

func TestPatrolChoosesOnlyBetterAuthoredClearedTankAnchor(t *testing.T) {
	in := patrolFacts()
	obs := in["observation"].(map[string]any)
	obs["selfGuid"] = "3"
	spec := in["specification"].(map[string]any)
	spec["lookaheadMs"] = 2500
	spec["tankAnchors"] = []any{map[string]any{"x": -8, "y": 0, "z": 0}, map[string]any{"x": -100, "y": 0, "z": 0}}
	spec["clearedAreas"] = []any{map[string]any{"center": map[string]any{"x": -4, "y": 0, "z": 0}, "radiusYards": float64(10)}}
	npc := patrolNPC(in)
	npc["x"] = 20
	npc["trajectory"] = nil
	motionStep(t, in)
	in["nowMs"], in["sequence"] = 2000, "2"
	npc["x"], npc["positionRevision"] = 15, "2"
	out := motionStep(t, in)
	sp := out["spatial"].(map[string]any)
	if sp["phase"] != "reposition" || sp["anchor"].(map[string]any)["x"] != float64(-8) {
		t.Fatal(out)
	}
	delete(spec, "clearedAreas")
	out = motionStep(t, in)
	if out["spatial"].(map[string]any)["phase"] != "hold" {
		t.Fatal("invented cleared space", out)
	}
}

func TestPatrolOldStoppedPartyAndDistantGeometryRemainUsable(t *testing.T) {
	in := patrolFacts()
	obs := in["observation"].(map[string]any)
	players := obs["players"].(map[string]any)
	for _, p := range players {
		v := p.(map[string]any)
		v["positionAgeMs"] = "45000"
	}
	npc := patrolNPC(in)
	npc["x"] = 25
	npc["trajectory"] = nil
	in["nowMs"] = 10000
	far := map[string]any{}
	for k, v := range npc {
		far[k] = v
	}
	far["x"], far["positionAgeMs"], far["trajectory"] = 200, "60000", map[string]any{"known": true, "stopped": true}
	obs["targets"].(map[string]any)["200"] = far
	in["clearances"].(map[string]any)["200"] = 20
	motionStep(t, in)
	in["nowMs"], in["sequence"] = 11000, "2"
	npc["x"], npc["positionRevision"] = 20, "2"
	out := motionStep(t, in)
	m := out["monitor"].(map[string]any)
	entities := m["entities"].(map[string]any)
	if entities["100"].(map[string]any)["direction"] != "approaching" {
		t.Fatal(out)
	}
	for _, id := range []string{"3", "4"} {
		e := entities[id].(map[string]any)
		if e["fresh"] != false || e["referenceUsable"] != true || e["sampleAtMonotonicMs"] != float64(-35000) {
			t.Fatal("invented new receive or expired stationary reference", e)
		}
	}
}

func TestPatrolRejectsBetterEndpointAcrossFuturePatrolPath(t *testing.T) {
	in := patrolFacts()
	obs := in["observation"].(map[string]any)
	obs["selfGuid"] = "3"
	for _, p := range obs["players"].(map[string]any) {
		p.(map[string]any)["x"] = -1
	}
	spec := in["specification"].(map[string]any)
	spec["tankAnchors"] = []any{map[string]any{"x": 2, "y": 0, "z": 0}}
	spec["clearedAreas"] = []any{map[string]any{"center": map[string]any{"x": 0, "y": 0, "z": 0}, "radiusYards": 10}}
	npc := patrolNPC(in)
	npc["x"], npc["y"], npc["trajectory"] = 0, 120, nil
	motionStep(t, in)
	in["nowMs"], in["sequence"] = 2000, "2"
	npc["y"], npc["positionRevision"] = 100, "2"
	out := motionStep(t, in)
	if out["monitor"].(map[string]any)["holdNewPull"] != true || out["spatial"].(map[string]any)["phase"] != "hold" {
		t.Fatal("better endpoint crossed the projected patrol path", out)
	}
}

func TestPatrolRetreatCanApproachHarmlessDistantStationaryGeometry(t *testing.T) {
	in := patrolFacts()
	obs := in["observation"].(map[string]any)
	obs["selfGuid"] = "3"
	spec := in["specification"].(map[string]any)
	spec["lookaheadMs"] = 2500
	spec["tankAnchors"] = []any{map[string]any{"x": -8, "y": 0, "z": 0}}
	spec["clearedAreas"] = []any{map[string]any{"center": map[string]any{"x": -4, "y": 0, "z": 0}, "radiusYards": 12}}
	npc := patrolNPC(in)
	npc["x"], npc["trajectory"] = 20, nil
	far := map[string]any{}
	for k, v := range npc {
		far[k] = v
	}
	far["x"], far["positionAgeMs"], far["trajectory"] = -200, "60000", map[string]any{"known": true, "stopped": true}
	obs["targets"].(map[string]any)["200"] = far
	in["clearances"].(map[string]any)["200"] = 12
	motionStep(t, in)
	in["nowMs"], in["sequence"] = 2000, "2"
	npc["x"], npc["positionRevision"] = 15, "2"
	out := motionStep(t, in)
	if out["spatial"].(map[string]any)["phase"] != "reposition" {
		t.Fatal("harmless far geometry became a global veto", out)
	}
}

func TestPatrolRegressedIngressKeepsAcceptedRevisionFloor(t *testing.T) {
	in := patrolFacts()
	npc := patrolNPC(in)
	npc["x"], npc["trajectory"] = 20, nil
	motionStep(t, in)
	in["nowMs"], npc["x"], npc["positionRevision"] = 2000, 15, "2"
	motionStep(t, in)
	in["nowMs"], npc["x"], npc["positionRevision"] = 1500, 18, "1"
	out := motionStep(t, in)
	row := out["memory"].(map[string]any)["entities"].(map[string]any)["100"].(map[string]any)
	if row["revision"] != "2" || row["reason"] != "ingress_clock_regressed" {
		t.Fatal("late ingress overwrote the revision floor", out)
	}
}
func TestPatrolUnknownMovingBaselineHoldsNearbyNewPull(t *testing.T) {
	in := patrolFacts()
	out := motionStep(t, in)
	e := out["monitor"].(map[string]any)["entities"].(map[string]any)["100"].(map[string]any)
	if e["direction"] != "unknown" || e["predictionUnknown"] != true || out["monitor"].(map[string]any)["holdNewPull"] != true {
		t.Fatal("one pose invented a safe moving patrol", out)
	}
}
