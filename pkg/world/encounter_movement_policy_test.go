package world

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

func TestEncounterMovementRecoversOnlyAfterActualStallAndRechecksRouteBetweenProbes(t *testing.T) {
	vm, ctx := movementPolicy(t), context.Background()
	obs := movementObservation()
	obs["navigation"] = map[string]any{"bodyMovementSupported": true}
	self := obs["players"].(map[string]any)["5"].(map[string]any)
	self["positionRevision"] = "1"
	obs["targetMovement"] = map[string]any{"targetGuid": "99", "visitId": "1", "phase": "follow_navigation_unavailable"}
	decide := func(sequence int) behavior.Decision {
		t.Helper()
		out, err := vm.Decide(ctx, map[string]any{"obs": obs, "target": "99", "sequence": strconv.Itoa(sequence), "options": map[string]any{"rangeYards": 4.5, "requireLos": true}})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	for sequence := 1; sequence < 3; sequence++ {
		if got := decide(sequence).Output["action"].(map[string]any)["capability"]; got != "approach_target" {
			t.Fatal("stale single rejection triggered probe", got)
		}
	}
	for _, sequence := range []int{3, 8, 13} {
		decision := decide(sequence)
		action := decision.Output["action"].(map[string]any)
		if action["capability"] != "move_body" || action["visitId"] != "1" || action["sequenceId"] != strconv.Itoa(sequence) || action["jump"] != (sequence == 13) {
			t.Fatal("missing relative/alternative/hop recovery", decision.Output)
		}
		id, err := vm.ReserveAction(decision)
		if err != nil {
			t.Fatal(err)
		}
		self["x"] = float64(sequence) / 5
		_, err = vm.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: "move", ActionID: id, Outcome: behavior.ActionSettledUnverified,
			Payload: map[string]any{"capability": "move_body", "sequence_id": strconv.Itoa(sequence), "phase": "body_input_written", "effect_observed": false}}})
		if err != nil {
			t.Fatal(err)
		}
		if got := decide(sequence + 1).Output["action"].(map[string]any)["capability"]; got != "approach_target" {
			t.Fatal("probe skipped normal route recheck", got)
		}
		if sequence < 13 {
			for next := sequence + 2; next < sequence+5; next++ {
				if got := decide(next).Output["action"].(map[string]any)["capability"]; got != "approach_target" {
					t.Fatal("probe ignored fresh local progress", got)
				}
			}
		}
	}
	// Actual progress and a new authoritative pose reset stale failure proof.
	self["positionRevision"] = "2"
	self["x"] = float64(4)
	if got := decide(19).Output["action"].(map[string]any)["capability"]; got != "approach_target" {
		t.Fatal("stale failure survived correction", got)
	}
}

func TestRearRouteRecoveryKeepsHazardAndTargetConstraints(t *testing.T) {
	for _, condition := range []string{"clear", "distant effect", "close flank", "other floor", "authored point", "observed ground effect", "unknown effects", "unknown motion", "held movement", "previous range band", "different visit"} {
		t.Run(condition, func(t *testing.T) {
			vm := movementPolicy(t)
			obs := movementObservation()
			obs["groundEffectsSupported"] = true
			self := obs["players"].(map[string]any)["5"].(map[string]any)
			target := obs["targets"].(map[string]any)["99"].(map[string]any)
			self["mapKnown"], self["mapId"], self["groundRunSpeed"] = true, float64(0), float64(7)
			target["aliveKnown"], target["alive"] = true, true
			self["combatReachKnown"], self["combatReach"] = true, 1.5
			nav := map[string]any{"bodyMovementSupported": true}
			view := map[string]any{"targetGuid": "99", "visitId": "1", "rangeYards": 4.5, "behind": true, "requireLos": true, "phase": "positioning_route_unavailable"}
			obs["navigation"], obs["targetMovement"] = nav, view
			switch condition {
			case "close flank":
				target["x"] = float64(11)
			case "other floor":
				target["z"] = float64(-15)
			case "authored point":
				nav["movementPoints"] = map[string]any{"active": true}
			case "distant effect":
				obs["groundEffects"] = []any{map[string]any{"radiusYards": float64(3), "x": float64(60), "y": float64(0)}}
			case "observed ground effect":
				obs["groundEffects"] = []any{map[string]any{"radiusYards": float64(3), "x": float64(2), "y": float64(0)}}
			case "unknown effects":
				obs["groundEffectsSupported"] = false
			case "unknown motion":
				nav["motionUnconfirmed"] = true
			case "held movement":
				nav["movementOwner"] = map[string]any{"active": true}
			case "previous range band":
				view["minRangeYards"] = float64(2)
			case "different visit":
				view["visitId"] = "2"
			}
			decide := func(seq int) (behavior.Decision, map[string]any) {
				t.Helper()
				out, err := vm.Decide(context.Background(), map[string]any{"obs": obs, "target": "99", "sequence": strconv.Itoa(seq),
					"options": map[string]any{"rangeYards": 4.5, "behind": true, "requireLos": true}})
				if err != nil {
					t.Fatal(err)
				}
				return out, out.Output["action"].(map[string]any)
			}
			for seq := 1; seq <= 3; seq++ {
				_, a := decide(seq)
				want := "approach_target"
				if (condition == "clear" || condition == "distant effect") && seq == 3 {
					want = "move_body"
				}
				if a["capability"] != want || want == "move_body" && (a["jump"] != true || a["bearingRadians"] != float64(0)) {
					t.Fatalf("observation %d: got %v, want %s", seq, a, want)
				}
			}
			if condition == "clear" {
				// The previous proposal lost priority. Only an actual matching
				// body result can consume this exact input at this pose.
				d, a := decide(4)
				if a["capability"] != "move_body" {
					t.Fatal("unissued proposal consumed recovery", a)
				}
				id, err := vm.ReserveAction(d)
				if err != nil {
					t.Fatal(err)
				}
				_, err = vm.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: "move", ActionID: id, Outcome: behavior.ActionNotDispatched,
					Payload: map[string]any{"capability": "move_body", "sequence_id": "4", "phase": "local_physics_refused"}}})
				if err != nil {
					t.Fatal(err)
				}
				for seq := 5; seq <= 7; seq++ {
					_, a := decide(seq)
					if a["capability"] != "approach_target" {
						t.Fatal("repeated unchanged physical refusal", a)
					}
				}
			}
		})
	}
}

func movementPolicy(t *testing.T) *behavior.Session {
	t.Helper()
	source, err := os.ReadFile(filepath.Join("..", "..", "behaviors", "encounter-movement.lua"))
	if err != nil {
		t.Fatal(err)
	}
	script := "local movement=(function()\n" + string(source) + "\nend)()\n" + `return {
 on_event=movement.on_event,
 export_state=function() return {version=1,data={}} end,
 import_state=function() return true end,
 decide=function(frame)
 local input=frame.input
 if input.cast then return {action={capability="offense"}} end
 if input.idle then return movement.idle_recovery(input.obs,input.sequence or "8") end
 if input.spell then return movement.for_spell(input.obs,input.sequence or "8",input.target,input.spell,input.options) end
 return movement.decide(input.obs,input.sequence or "8",input.target,input.options)
 end
 }`
	vm, err := behavior.NewSession(context.Background(), "move", withClassModules(script))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(vm.Close)
	return vm
}

func TestEncounterMovementRetriesRequestedProbeAfterGravityAndRouteRecheck(t *testing.T) {
	vm, ctx := movementPolicy(t), context.Background()
	obs := movementObservation()
	obs["navigation"] = map[string]any{"bodyMovementSupported": true}
	obs["targetMovement"] = map[string]any{"targetGuid": "99", "visitId": "1", "phase": "follow_navigation_unavailable"}
	decide := func(sequence int) behavior.Decision {
		t.Helper()
		out, err := vm.Decide(ctx, map[string]any{"obs": obs, "target": "99", "sequence": strconv.Itoa(sequence), "options": map[string]any{"rangeYards": 4.5}})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	decide(1)
	decide(2)
	first := decide(3)
	probe := first.Output["action"].(map[string]any)
	id, err := vm.ReserveAction(first)
	if err != nil || probe["capability"] != "move_body" {
		t.Fatal("missing initial probe", first, err)
	}
	_, err = vm.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: "move", ActionID: id, Outcome: behavior.ActionSettledUnverified,
		Payload: map[string]any{"capability": "move_body", "sequence_id": "3", "phase": "body_settled_written", "effect_observed": false}}})
	if err != nil {
		t.Fatal(err)
	}
	obs["players"].(map[string]any)["5"].(map[string]any)["z"] = float64(-1)
	for sequence := 4; sequence < 8; sequence++ {
		if got := decide(sequence).Output["action"].(map[string]any)["capability"]; got != "approach_target" {
			t.Fatal("settling skipped normal route recheck or fresh progress", sequence, got)
		}
	}
	retry := decide(8).Output["action"].(map[string]any)
	if retry["capability"] != "move_body" || retry["bearingRadians"] != probe["bearingRadians"] || retry["jump"] != probe["jump"] {
		t.Fatal("gravity consumed the requested probe", probe, retry)
	}
}

func movementObservation() map[string]any {
	return map[string]any{"sessionId": "move", "selfGuid": "5", "visitId": "1", "mapId": float64(0), "activeMeleeTargetGuid": "99",
		"players": map[string]any{"5": map[string]any{"present": true, "positionKnown": true, "x": float64(0), "y": float64(0), "z": float64(0)}},
		"targets": map[string]any{"99": map[string]any{"present": true, "positionKnown": true, "mapKnown": true, "mapId": float64(0), "x": float64(20), "y": float64(0), "z": float64(0), "orientation": float64(0)}}}
}

func TestEncounterMovementKeepsChasingDuringAutoswingAndNeedsNativeLos(t *testing.T) {
	vm := movementPolicy(t)
	obs := movementObservation()
	input := map[string]any{"obs": obs, "target": "99", "options": map[string]any{"rangeYards": float64(4.5), "requireLos": true, "behind": true}}
	decision, err := vm.Decide(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	action, _ := decision.Output["action"].(map[string]any)
	if action["capability"] != "approach_target" || action["targetGuid"] != "99" || action["behind"] != true || action["visitId"] != "1" {
		t.Fatalf("autoswing stopped movement: %+v", decision.Output)
	}
	// Being geometrically in range is insufficient until the native LoS/facing
	// step has succeeded. A caster must actually move around an obstruction.
	input["options"] = map[string]any{"rangeYards": float64(30), "requireLos": true}
	decision, err = vm.Decide(context.Background(), input)
	if err != nil || decision.Output["action"] == nil {
		t.Fatalf("LoS skipped: %+v %v", decision.Output, err)
	}
	obs["targetMovement"] = map[string]any{"targetGuid": "99", "visitId": "1", "rangeYards": float64(30), "requireLos": true, "ready": true}
	decision, err = vm.Decide(context.Background(), input)
	if err != nil || decision.Output["action"] != nil || decision.Output["ready"] != true {
		t.Fatalf("validated position refused: %+v %v", decision.Output, err)
	}
	target := obs["targets"].(map[string]any)["99"].(map[string]any)
	target["trajectory"] = map[string]any{"known": true, "durationMs": float64(1000), "ageMs": float64(500), "destinationKnown": true, "destinationX": float64(60), "destinationY": float64(0), "destinationZ": float64(0)}
	decision, err = vm.Decide(context.Background(), input)
	if err != nil || decision.Output["action"] == nil || decision.Output["ready"] != false {
		t.Fatalf("moving runner reused old readiness: %+v %v", decision.Output, err)
	}
}

func TestEncounterMovementDerivesCasterRangeFromReflectedSpell(t *testing.T) {
	vm := movementPolicy(t)
	obs := movementObservation()
	decision, err := vm.Decide(context.Background(), map[string]any{"obs": obs, "target": "99", "spell": map[string]any{"maxRange": float64(30)}})
	action, _ := decision.Output["action"].(map[string]any)
	if err != nil || action["rangeYards"] != float64(30) || action["requireLos"] != true {
		t.Fatalf("reflected range: %+v %v", decision.Output, err)
	}
}

func TestEncounterMovementFailedHostileCastRechecksMovingCoverBeforeRetry(t *testing.T) {
	for _, capability := range []string{"offense", "polymorph", "sap", "heal"} {
		t.Run(capability, func(t *testing.T) {
			vm := movementPolicy(t)
			ctx := context.Background()
			obs := movementObservation()
			view := map[string]any{"targetGuid": "99", "visitId": "1", "rangeYards": float64(30), "requireLos": true, "ready": true}
			obs["targetMovement"] = view
			input := map[string]any{"obs": obs, "target": "99", "options": map[string]any{"rangeYards": float64(30), "requireLos": true}}
			decision, err := vm.Decide(ctx, input)
			if err != nil || decision.Output["ready"] != true {
				t.Fatal("initial clear position", decision.Output, err)
			}
			// A moving target reaches cover without leaving the spell's radius. The
			// last native ready result still says true when its cast is rejected.
			cast, err := vm.Decide(ctx, map[string]any{"cast": true})
			if err != nil {
				t.Fatal(err)
			}
			id, err := vm.ReserveAction(cast)
			if err != nil {
				t.Fatal(err)
			}
			outcome := behavior.ActionFailed
			if capability == "sap" {
				outcome = behavior.ActionNotDispatched
			}
			if _, err = vm.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: "move", ActionID: id, Outcome: outcome,
				Payload: map[string]any{"capability": capability, "target_guid": "99", "effect_observed": false}}}); err != nil {
				t.Fatal(err)
			}
			decision, err = vm.Decide(ctx, input)
			action, _ := decision.Output["action"].(map[string]any)
			if err != nil || action["capability"] != "approach_target" || decision.Output["ready"] != false {
				t.Fatalf("repeated cast from stale clear position: %+v %v", decision.Output, err)
			}
			id, err = vm.ReserveAction(decision)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = vm.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: "move", ActionID: id, Outcome: behavior.ActionSettledUnverified,
				Payload: map[string]any{"capability": "approach_target", "target_guid": "99"}}}); err != nil {
				t.Fatal(err)
			}
			view["ready"] = false
			decision, err = vm.Decide(ctx, input)
			if err != nil || decision.Output["action"] == nil || decision.Output["ready"] != false {
				t.Fatal("blocked LoS stopped approach", decision.Output, err)
			}
			// The mechanic now has a fresh clear position after walking around the
			// cover. Only then may the caller resume its original cast.
			view["ready"] = true
			decision, err = vm.Decide(ctx, input)
			if err != nil || decision.Output["ready"] != true || decision.Output["action"] != nil {
				t.Fatal("fresh clear position did not resume cast", decision.Output, err)
			}
		})
	}
}

func TestEncounterMovementAcceptsProtobufJSONTrajectoryAge(t *testing.T) {
	for _, age := range []string{"20", "28369"} {
		t.Run(age, func(t *testing.T) {
			vm := movementPolicy(t)
			obs := movementObservation()
			target := obs["targets"].(map[string]any)["99"].(map[string]any)
			// Real protojson: CreatureTrajectory.age_ms is uint64, so the wire JSON
			// value is a string even though duration_ms is a numeric uint32.
			target["trajectory"] = map[string]any{"known": true, "durationMs": float64(77), "ageMs": age,
				"destinationKnown": true, "destinationX": float64(25), "destinationY": float64(0), "destinationZ": float64(0)}
			obs["targetMovement"] = map[string]any{"targetGuid": "99", "visitId": "1", "rangeYards": float64(30), "requireLos": true, "ready": true}
			decision, err := vm.Decide(context.Background(), map[string]any{"obs": obs, "target": "99", "options": map[string]any{"rangeYards": float64(30), "requireLos": true}})
			if err != nil || decision.Output["ready"] != true || decision.Output["action"] != nil {
				t.Fatalf("server trajectory age caused infinite positioning despite native ready: %+v %v", decision.Output, err)
			}
		})
	}
}

func TestEncounterMovementAlternatingApproachKeepsActualStallEvidence(t *testing.T) {
	for _, idle := range []bool{false, true} {
		name := "target_approach"
		if idle {
			name = "idle_formation"
		}
		t.Run(name, func(t *testing.T) {
			vm, ctx := movementPolicy(t), context.Background()
			obs := movementObservation()
			self := obs["players"].(map[string]any)["5"].(map[string]any)
			self["positionRevision"], self["moving"] = "1", false
			nav := map[string]any{"bodyMovementSupported": true, "following": true, "goalKnown": true, "goalX": float64(20)}
			if idle {
				nav["ownerGuid"], nav["followRevision"] = "3", "0"
				obs["party"] = map[string]any{"group": map[string]any{"known": true,
					"members": []any{map[string]any{"guid": "3", "online": true}}}}
			}
			view := map[string]any{"targetGuid": "99", "visitId": "1"}
			obs["navigation"], obs["targetMovement"] = nav, view
			probes, recheck := 0, false
			for sequence := 1; sequence <= 18 && (probes < 3 || recheck); sequence++ {
				phase := "follow_navigation_unavailable"
				if sequence%2 == 0 {
					phase = "approaching"
					if idle {
						phase = "following_formation"
					}
				}
				view["phase"], nav["phase"] = phase, phase
				decision, err := vm.Decide(ctx, map[string]any{"idle": idle, "obs": obs, "target": "99", "sequence": strconv.Itoa(sequence), "options": map[string]any{"rangeYards": 4.5}})
				if err != nil {
					t.Fatal(err)
				}
				action, _ := decision.Output["action"].(map[string]any)
				if recheck {
					if action["capability"] == "move_body" || !idle && action["capability"] != "approach_target" {
						t.Fatal("correlated probe receipt skipped the ordinary route recheck", sequence, decision.Output)
					}
					recheck = false
				}
				if action["capability"] != "move_body" {
					continue
				}
				if sequence < 5 || action["sequenceId"] != strconv.Itoa(sequence) || action["visitId"] != "1" {
					t.Fatal("probe was not bound to three fresh stationary rejections", sequence, action)
				}
				wantBearing := float64(0)
				if probes == 1 {
					wantBearing = 1.5707963268
				}
				if action["bearingRadians"] != wantBearing || action["jump"] != (probes == 2) {
					t.Fatal("stationary alternating statuses reset the forward/left/hop progression", probes, action)
				}
				id, err := vm.ReserveAction(decision)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := vm.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
					SessionID: "move", ActionID: id, Outcome: behavior.ActionSettledUnverified,
					Payload: map[string]any{"capability": "move_body", "sequence_id": strconv.Itoa(sequence), "phase": "body_input_written", "effect_observed": false},
				}}); err != nil {
					t.Fatal(err)
				}
				probes++
				recheck = true
			}
			if probes != 3 || recheck || self["positionRevision"] != "1" || self["x"] != float64(0) {
				t.Fatal("alternating non-progress statuses never reached step/side/hop recovery", probes, self)
			}
		})
	}
}

func TestEncounterIdleRecoveryRequiresObservedOnlineOwner(t *testing.T) {
	for _, recovery := range []string{"fresh_sighting", "online_roster", "unconfirmed_motion"} {
		t.Run(recovery, func(t *testing.T) {
			vm := movementPolicy(t)
			obs := movementObservation()
			delete(obs, "activeMeleeTargetGuid")
			self := obs["players"].(map[string]any)["5"].(map[string]any)
			self["positionRevision"], self["moving"] = "1", false
			nav := map[string]any{"ownerGuid": "3", "followRevision": "1", "following": true,
				"bodyMovementSupported": true, "goalKnown": true, "goalX": 20, "phase": "follow_navigation_unavailable"}
			obs["navigation"] = nav
			sequence := 0
			checkProbe := func(reason string, want bool) {
				t.Helper()
				for range 6 {
					sequence++
					id := strconv.Itoa(sequence)
					decision, err := vm.Decide(context.Background(), map[string]any{"idle": true, "obs": obs, "sequence": id})
					if err != nil {
						t.Fatal(err)
					}
					if decision.Output["action"] == nil {
						continue
					}
					action, ok := decision.Output["action"].(map[string]any)
					if !want || !ok || action["capability"] != "move_body" || action["sessionId"] != "move" ||
						action["selfGuid"] != "5" || action["visitId"] != "1" || action["observationSequence"] != id || action["sequenceId"] != id {
						t.Fatalf("%s: unexpected recovery action %v", reason, decision.Output["action"])
					}
					return
				}
				if want {
					t.Fatalf("%s: six stationary route refusals produced no body probe", reason)
				}
			}

			checkProbe("configured owner without an online observation", false)
			owner := map[string]any{"guid": "3", "present": true, "mapKnown": true, "mapId": 0, "positionKnown": true,
				"positionRevision": "8", "positionInferred": true, "x": 20, "y": 0, "z": 0}
			nav["followOwner"] = owner
			checkProbe("inferred position alone", false)
			member := map[string]any{"guid": "3", "online": false}
			party := map[string]any{"group": map[string]any{"known": true, "members": []any{member}}}
			obs["party"] = party
			owner["positionRevision"], owner["positionInferred"] = "9", false
			checkProbe("offline roster while the native lease is active", false)
			delete(obs, "party")
			checkProbe("same previously discounted owner sighting", false)

			nav["following"] = false
			if recovery == "fresh_sighting" {
				owner["positionRevision"] = "10"
			} else {
				delete(nav, "followOwner")
				member["online"], obs["party"] = true, party
			}
			nav["motionUnconfirmed"] = recovery == "unconfirmed_motion"
			checkProbe(recovery, recovery != "unconfirmed_motion")
		})
	}
}

func TestMeleeRearPreferenceYieldsOnlyToAnObservedRouteExposure(t *testing.T) {
	vm := movementPolicy(t)
	obs := movementObservation()
	obs["navigation"] = map[string]any{"movementPoints": map[string]any{"creatureCount": 2}}
	choose := func(options map[string]any) map[string]any {
		options["rangeYards"] = 3.5
		d, e := vm.Decide(context.Background(), map[string]any{"obs": obs, "target": "99", "sequence": "8", "options": options})
		if e != nil {
			t.Fatal(e)
		}
		a, ok := d.Output["action"].(map[string]any)
		if !ok || a["capability"] != "approach_target" || a["targetGuid"] != "99" {
			t.Fatal(d.Output)
		}
		return a
	}
	prefer := map[string]any{"preferBehind": true}
	if choose(prefer)["behind"] != true {
		t.Fatal("lost ordinary rogue preference")
	}
	obs["targetMovement"] = map[string]any{"visitId": "1", "targetGuid": "99", "behind": true, "phase": "rear_route_blocked_by_creature_clearance"}
	if choose(prefer)["behind"] != false || choose(map[string]any{"behind": true})["behind"] != true {
		t.Fatal("Lua changed a hard rear requirement or failed to permit safe melee")
	}
	obs["targetMovement"] = map[string]any{"visitId": "1", "targetGuid": "99", "phase": "approaching"}
	if choose(prefer)["behind"] != false {
		t.Fatal("front/side route interrupted while its pack was still present")
	}
	obs["navigation"] = map[string]any{"movementPoints": map[string]any{}}
	if choose(prefer)["behind"] != true {
		t.Fatal("old pack remained after its observation disappeared")
	}
}
