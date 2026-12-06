package world

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

func receivedPatrolPath() (map[string]any, map[string]any) {
	in := patrolFacts()
	in["nowMs"] = 10000
	in["specification"].(map[string]any)["freshnessMs"] = 2500
	in["specification"].(map[string]any)["lookaheadMs"] = 5000
	npc := patrolNPC(in)
	npc["x"], npc["positionAgeMs"] = 20, "5000"
	npc["trajectory"] = map[string]any{"known": true, "durationMs": 10000, "ageMs": "5000", "destinationKnown": true,
		"destinationX": 0, "linearPathKnown": true, "nodeCount": 1,
		"linearPath": []any{map[string]any{"x": 20}, map[string]any{"x": 0}}}
	return in, npc
}

func TestPatrolReceivedPathRemainsVisibleBetweenSparsePositionUpdates(t *testing.T) {
	in, npc := receivedPatrolPath()
	in["inCombat"], in["engaged"] = true, map[string]any{"200": true}
	out := motionStep(t, in)
	mon := out["monitor"].(map[string]any)
	e := mon["entities"].(map[string]any)["100"].(map[string]any)
	if mon["holdNewPull"] != true || e["predictionBasis"] != "received_linear_path_estimate" || e["fresh"] != false || e["referenceUsable"] != true || e["direction"] != "approaching" {
		t.Fatal("sparse received path vanished after raw position expired", e, mon)
	}
	p := e["predictedCurrentPosition"].(map[string]any)
	if math.Abs(p["x"].(float64)-10) > .0001 || e["timeToDangerMs"] != float64(3500) || npc["x"] != 20 || npc["positionAgeMs"] != "5000" {
		t.Fatal("prediction changed measured facts or used wrong path epoch", e, npc)
	}
	// A repeated native path remains usable without a second received pose.
	in["nowMs"], npc["positionAgeMs"] = 11000, "6000"
	npc["trajectory"].(map[string]any)["ageMs"] = "6000"
	out = motionStep(t, in)
	e = out["monitor"].(map[string]any)["entities"].(map[string]any)["100"].(map[string]any)
	if e["predictionBasis"] != "received_linear_path_estimate" || e["predictedCurrentPosition"].(map[string]any)["x"] != float64(8) {
		t.Fatal("continuous path estimate stopped between decisions", e)
	}
}

func TestPatrolReceivedPathUsesTurnsInsteadOfEndpointChord(t *testing.T) {
	in, npc := receivedPatrolPath()
	npc["x"], npc["y"], npc["positionAgeMs"] = -10, 10, "1000"
	tr := npc["trajectory"].(map[string]any)
	tr["ageMs"], tr["durationMs"], tr["nodeCount"] = "1000", 8000, 3
	tr["destinationX"], tr["destinationY"] = 10, 10
	tr["linearPath"] = []any{map[string]any{"x": -10, "y": 10}, map[string]any{"x": -10, "y": 0}, map[string]any{"x": 10, "y": 0}, map[string]any{"x": 10, "y": 10}}
	out := motionStep(t, in)
	e := out["monitor"].(map[string]any)["entities"].(map[string]any)["100"].(map[string]any)
	if e["predictionBasis"] != "received_linear_path_estimate" || e["timeToDangerMs"] == nil || e["projectedLaneConflict"] != true {
		t.Fatal("path that turns through lane was replaced with harmless endpoint chord", e)
	}
}

func TestPatrolReceivedPathCanRepositionAfterPullWithoutPromotingPredictionsToSightings(t *testing.T) {
	in, _ := receivedPatrolPath()
	obs := in["observation"].(map[string]any)
	obs["selfGuid"] = "3"
	in["inCombat"], in["engaged"] = true, map[string]any{"200": true}
	spec := in["specification"].(map[string]any)
	spec["tankAnchors"] = []any{map[string]any{"x": -5, "y": 0, "z": 0}}
	spec["clearedAreas"] = []any{map[string]any{"center": map[string]any{"x": 0, "y": 0, "z": 0}, "radiusYards": 10}}
	out := motionStep(t, in)
	s := out["spatial"].(map[string]any)
	if s["phase"] != "reposition" || s["clearanceIsPrediction"] != true || s["anchorClearanceYards"].(float64) <= s["currentClearanceYards"].(float64) {
		t.Fatal("post-pull spatial response did not use complete future path", s)
	}
	row := out["memory"].(map[string]any)["entities"].(map[string]any)["100"].(map[string]any)
	if row["x"] != float64(20) || row["atMs"] != float64(5000) || row["revision"] != "1" || row["continuous"] != false {
		t.Fatal("advertised route became an extra sighting", row)
	}
}

func TestPatrolReceivedPathDoesNotInventTravelAlongEndpointChord(t *testing.T) {
	in, npc := receivedPatrolPath()
	npc["x"], npc["y"], npc["positionAgeMs"] = -10, 0, "1000"
	tr := npc["trajectory"].(map[string]any)
	tr["ageMs"], tr["durationMs"], tr["nodeCount"] = "1000", 8000, 3
	tr["destinationX"], tr["destinationY"] = 10, 0
	tr["linearPath"] = []any{map[string]any{"x": -10}, map[string]any{"x": -10, "y": 10}, map[string]any{"x": 10, "y": 10}, map[string]any{"x": 10}}
	in["specification"].(map[string]any)["laneEnd"] = map[string]any{"x": 0, "y": 0, "z": 0}
	in["specification"].(map[string]any)["lookaheadMs"] = 7000
	out := motionStep(t, in)
	e := out["monitor"].(map[string]any)["entities"].(map[string]any)["100"].(map[string]any)
	if e["timeToDangerMs"] != nil || e["projectedLaneConflict"] == true || e["closestDistanceYards"].(float64) < 9.99 {
		t.Fatal("harmless reported turns collapsed into a dangerous endpoint chord", e)
	}
}

func TestPatrolRetainedIronbarkPathAdvancesWithoutFreezingDistantParty(t *testing.T) {
	// Decoded public movement semantics from own91 seq1751 of guardian002.
	// Age below is the header-anchored estimate at the shot-time sample, not
	// exact source-event/render alignment. Party pose/radius are synthetic.
	in, npc := receivedPatrolPath()
	in["nowMs"], npc["positionAgeMs"] = 20000, "10542"
	npc["x"], npc["y"], npc["z"], npc["entry"] = 47.2588996887207, 212.4320068359375, -4.985803127288818, 11459
	xs := []float64{47.2588996887207, 43.008949756622314, 39.008949756622314, 35.008949756622314, 31.008949756622314, 27.258949756622314, 23.258949756622314, 19.508949756622314, 15.508949756622314, 12.258999824523926}
	path := []any{}
	for i, x := range xs {
		y, z := 212.39550018310547, -4.985802888870239
		if i == 0 {
			y, z = 212.4320068359375, -4.985803127288818
		}
		if i == len(xs)-1 {
			y, z = 212.35899353027344, -4.98580265045166
		}
		path = append(path, map[string]any{"x": x, "y": y, "z": z})
	}
	tr := npc["trajectory"].(map[string]any)
	tr["linearPath"], tr["nodeCount"], tr["durationMs"], tr["ageMs"] = path, 9, 12600, "10542"
	tr["destinationX"], tr["destinationY"], tr["destinationZ"] = 12.258999824523926, 212.35899353027344, -4.98580265045166
	obs := in["observation"].(map[string]any)
	for _, v := range obs["players"].(map[string]any) {
		p := v.(map[string]any)
		p["x"], p["y"], p["z"] = -65, 191, -3.473
	}
	spec := in["specification"].(map[string]any)
	spec["laneStart"], spec["laneEnd"] = map[string]any{"x": -65, "y": 177, "z": -3.473}, map[string]any{"x": -65, "y": 191, "z": -3.473}
	in["clearances"].(map[string]any)["100"] = 22
	out := motionStep(t, in)
	mon := out["monitor"].(map[string]any)
	e := mon["entities"].(map[string]any)["100"].(map[string]any)
	if mon["holdNewPull"] != false || e["direction"] != "approaching" || e["predictionBasis"] != "received_linear_path_estimate" || math.Abs(e["predictionHorizonMs"].(float64)-2058) > .001 {
		t.Fatal("received distant leg became either invisible or an unlimited blanket veto", e)
	}
	if math.Abs(e["predictedCurrentPosition"].(map[string]any)["x"].(float64)-17.9755) > .002 {
		t.Fatal("real packed path geometry did not advance by its own age", e)
	}
}

func TestPatrolOwnWrittenMovementUsesItsOwnRevisionWithoutInventingRealmUpdates(t *testing.T) {
	for _, mode := range []string{"advance", "reused", "regressed", "missing", "unconfirmed", "peer"} {
		t.Run(mode, func(t *testing.T) {
			in, _ := receivedPatrolPath()
			obs := in["observation"].(map[string]any)
			obs["navigation"] = map[string]any{}
			id := "4"
			if mode == "peer" {
				id = "3"
			}
			own := obs["players"].(map[string]any)[id].(map[string]any)
			own["positionEstimated"], own["moving"], own["positionRevision"], own["writtenPositionRevision"] = true, true, "4", "7"
			own["x"] = 0
			motionStep(t, in)
			in["nowMs"], own["x"], own["writtenPositionRevision"] = 11000, 2, "8"
			switch mode {
			case "reused":
				own["writtenPositionRevision"] = "7"
			case "regressed":
				own["writtenPositionRevision"] = "6"
			case "missing":
				delete(own, "writtenPositionRevision")
			case "unconfirmed":
				obs["navigation"].(map[string]any)["motionUnconfirmed"] = true
			}
			out := motionStep(t, in)
			e := out["monitor"].(map[string]any)["entities"].(map[string]any)[id].(map[string]any)
			if mode == "advance" {
				if e["referenceUsable"] != true || e["writtenPositionRevision"] != "8" || e["positionRevision"] != "4" || e["poseProvenance"] != "client_written" || e["velocity"] == nil {
					t.Fatal("actual local writes were rejected as a reused realm pose", e)
				}
			} else if e["referenceUsable"] == true || e["velocity"] != nil {
				t.Fatal("unproven local write established current motion", mode, e)
			}
		})
	}
}

func TestPatrolRepeatedPathCannotRewindItsOriginalEpochOrExpiry(t *testing.T) {
	for _, mode := range []string{"frozen-age", "regressed-age", "frozen-beyond-expiry", "changed-duration", "changed-path"} {
		t.Run(mode, func(t *testing.T) {
			in, npc := receivedPatrolPath()
			motionStep(t, in)
			in["nowMs"] = 11000
			if mode == "regressed-age" {
				npc["positionAgeMs"] = "4000"
				npc["trajectory"].(map[string]any)["ageMs"] = "4000"
			}
			if mode == "frozen-beyond-expiry" {
				in["nowMs"] = 20000
			}
			if mode == "changed-duration" {
				npc["trajectory"].(map[string]any)["durationMs"] = 20000
			}
			if mode == "changed-path" {
				tr := npc["trajectory"].(map[string]any)
				tr["nodeCount"] = 2
				tr["linearPath"] = []any{map[string]any{"x": 20}, map[string]any{"x": 10, "y": 10}, map[string]any{"x": 0}}
			}
			out := motionStep(t, in)
			e := out["monitor"].(map[string]any)["entities"].(map[string]any)["100"].(map[string]any)
			row := out["memory"].(map[string]any)["entities"].(map[string]any)["100"].(map[string]any)
			if row["atMs"] != float64(5000) {
				t.Fatal("reused revision changed the path clock or extended its expiry", mode, e, row)
			}
			if mode == "frozen-age" || mode == "regressed-age" {
				if e["predictionAgeMs"] != float64(6000) || e["predictedCurrentPosition"].(map[string]any)["x"] != float64(8) {
					t.Fatal("reported age rewound the preserved original epoch", mode, e)
				}
			} else if e["referenceUsable"] == true || e["predictedCurrentPosition"] != nil {
				t.Fatal("reused revision changed path identity or extended expiry", mode, e)
			}
		})
	}
}

func TestPatrolOwnWriteCounterAdoptionDoesNotFabricatePreviousVelocity(t *testing.T) {
	in, _ := receivedPatrolPath()
	obs := in["observation"].(map[string]any)
	obs["navigation"] = map[string]any{}
	own := obs["players"].(map[string]any)["4"].(map[string]any)
	own["positionEstimated"], own["moving"], own["positionRevision"] = true, true, "4"
	motionStep(t, in)
	in["nowMs"], own["x"], own["writtenPositionRevision"] = 11000, 2, "8"
	out := motionStep(t, in)
	e := out["monitor"].(map[string]any)["entities"].(map[string]any)["4"].(map[string]any)
	if e["positionRevision"] != "4" || e["writtenPositionRevision"] != "8" || e["velocity"] != nil {
		t.Fatal("new write counter invented an old velocity or realm update", e)
	}
	in["nowMs"], own["x"], own["writtenPositionRevision"] = 12000, 3, "9"
	out = motionStep(t, in)
	e = out["monitor"].(map[string]any)["entities"].(map[string]any)["4"].(map[string]any)
	if e["velocity"].(map[string]any)["x"] != float64(1) {
		t.Fatal("two actual writes did not restore local motion tracking", e)
	}
}

func TestPatrolLossOfOwnWriteEnrichmentCannotRestoreOldReceivedBaseline(t *testing.T) {
	for _, newerRaw := range []bool{false, true} {
		in, _ := receivedPatrolPath()
		obs := in["observation"].(map[string]any)
		obs["navigation"] = map[string]any{}
		own := obs["players"].(map[string]any)["4"].(map[string]any)
		own["positionEstimated"], own["moving"], own["positionRevision"], own["writtenPositionRevision"] = true, true, "4", "7"
		motionStep(t, in)
		in["nowMs"], own["x"], own["writtenPositionRevision"] = 11000, 2, "8"
		motionStep(t, in)
		in["nowMs"], own["x"], own["positionAgeMs"], own["positionEstimated"], own["moving"] = 12000, 0, "2000", false, false
		if newerRaw {
			own["positionRevision"], own["positionAgeMs"] = "5", "0"
		}
		out := motionStep(t, in)
		e := out["monitor"].(map[string]any)["entities"].(map[string]any)["4"].(map[string]any)
		if newerRaw {
			if e["referenceUsable"] != true || e["poseProvenance"] != "received" || e["positionRevision"] != "5" {
				t.Fatal("new actual baseline did not restore reference", e)
			}
		} else if e["referenceUsable"] == true || e["predictedCurrentPosition"] != nil || e["observedPosition"].(map[string]any)["x"] != float64(2) {
			t.Fatal("old raw baseline was refreshed when own enrichment disappeared", e)
		}
	}
}

func TestPatrolReceivedPathRejectsUnsupportedExpiredOrContradictoryFacts(t *testing.T) {
	for _, mode := range []string{"expired", "relative", "cyclic", "flags", "unknown", "epoch", "start", "destination", "oversized", "unknown-life", "other-map", "removed", "regressed-revision"} {
		t.Run(mode, func(t *testing.T) {
			in, npc := receivedPatrolPath()
			tr := npc["trajectory"].(map[string]any)
			if mode == "regressed-revision" {
				motionStep(t, in)
				npc["positionRevision"] = "0"
			}
			switch mode {
			case "expired":
				tr["ageMs"], npc["positionAgeMs"] = "10000", "10000"
			case "relative":
				tr["transportRelative"] = true
			case "cyclic":
				tr["cyclic"] = true
			case "flags":
				tr["flags"] = 0x40000
			case "unknown":
				tr["linearPathKnown"] = false
			case "epoch":
				tr["ageMs"] = "4000"
			case "start":
				npc["x"] = 19
			case "destination":
				tr["destinationX"] = 5
			case "oversized":
				tr["nodeCount"] = 4097
			case "unknown-life":
				delete(npc, "aliveKnown")
			case "other-map":
				motionStep(t, in)
				npc["mapId"] = 429
			case "removed":
				in["observation"].(map[string]any)["targets"] = map[string]any{}
			}
			out := motionStep(t, in)
			if raw := out["monitor"].(map[string]any)["entities"].(map[string]any)["100"]; raw != nil && raw.(map[string]any)["predictionBasis"] == "received_linear_path_estimate" {
				t.Fatal("unsupported path claimed current geometry", mode, raw)
			}
		})
	}
}

func TestPatrolReceivedPathAcceptsExistingDecoderBoundWithoutNewCountVeto(t *testing.T) {
	in, npc := receivedPatrolPath()
	tr := npc["trajectory"].(map[string]any)
	path := make([]any, 4097)
	for i := range path {
		path[i] = map[string]any{"x": 20 - float64(i)*20/4096}
	}
	tr["nodeCount"], tr["linearPath"] = 4096, path
	// Match production's separate ingress and decision callbacks; the compact
	// motionStep helper evaluates the monitor twice inside one callback.
	module, err := os.ReadFile(filepath.Join("..", "..", "behaviors", "encounter-patrol.lua"))
	if err != nil {
		t.Fatal(err)
	}
	source := "local module=(function()\n" + string(module) + "\nend)()\nlocal memory\nreturn {on_event=function(event) memory=module.observe(event.value);return true end,decide=function(frame) local v=frame.input;v.memory=memory;return {monitor=module.monitor(v)} end,export_state=function() return {version=1,data={}} end,import_state=function(v) return v.version==1 end}"
	// This is a decoder-bound functionality check, including under -race.
	// Instrumented VM execution needs a larger test budget; production defaults
	// remain unchanged and ordinary live-size paths use the default above.
	host, err := behavior.NewSessionWithOptions(context.Background(), "maximum-received-path", source, behavior.SessionOptions{ExecutionLimit: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	if _, err = host.Enqueue(behavior.Event{Kind: "encounter_observation", Value: in}); err != nil {
		t.Fatal(err)
	}
	decision, err := host.Decide(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	e := decision.Output["monitor"].(map[string]any)["entities"].(map[string]any)["100"].(map[string]any)
	if e["predictionBasis"] != "received_linear_path_estimate" || e["predictedCurrentPosition"].(map[string]any)["x"] != float64(10) || e["timeToDangerMs"] == nil {
		t.Fatal("complete accepted path was silently discarded by a new retention bound", e)
	}
}
