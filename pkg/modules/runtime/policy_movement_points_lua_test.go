package modrt

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

const retainedPointProvider = `local kept={};local priorScope
local encounter_intent={cloud_points=function(now,scope,sightings)
 if priorScope~=scope then kept={};priorScope=scope end
 for _,v in ipairs(sightings)do
  if not kept[v.id]then kept[v.id]={x=v.x,y=v.y,z=v.z,radiusYards=99,expiresAtMs=now+20000}end
 end
 local result={};for _,v in pairs(kept)do result[#result+1]=v end;return result
end}
`

func acceptedMovementPointsSource(t testing.TB) string {
	t.Helper()
	allowRealBundleExecution(t)
	raw, err := exec.Command("python3", filepath.Join("..", "..", "..", "dev", "encounter-bundle")).Output()
	if err != nil {
		t.Fatal(err)
	}
	return retainedPointProvider + string(raw)
}
func pointActorObservation(body string) map[string]any {
	return map[string]any{"sessionId": "point-actor-" + body, "selfGuid": body, "mapId": 349, "visitId": "1", "hostOwned": true, "hostRequested": true, "worldObservationRevision": "1", "spellbookKnown": true, "meleeKnown": true,
		"players":    map[string]any{body: map[string]any{"guid": body, "combatReachKnown": true, "combatReach": 1.5, "present": true, "aliveKnown": true, "alive": true, "mapKnown": true, "mapId": 349, "positionKnown": true, "positionRevision": "1", "x": 0, "y": 0, "z": 0, "orientation": 0, "movementKnown": true, "moving": false, "healthKnown": true, "health": 100, "maxHealth": 100, "combatKnown": true, "inCombat": false}},
		"targets":    map[string]any{"100": map[string]any{"guid": "100", "entry": 1, "present": true, "aliveKnown": true, "alive": true, "mapKnown": true, "mapId": 349, "positionKnown": true, "positionRevision": "1", "x": 10, "y": 0, "z": 0, "attackable": true, "engaged": true, "healthKnown": true, "health": 100, "maxHealth": 100}},
		"engagement": map[string]any{"100": map[string]any{"victimGuid": body}}, "spells": map[string]any{"133": map[string]any{"known": true, "ready": true, "available": true, "capability": "offense"}},
		"party":      map[string]any{"group": map[string]any{"known": true, "inGroup": true, "groupGuid": "7", "leaderGuid": "3", "members": []any{map[string]any{"guid": body, "online": true}, map[string]any{"guid": "3", "online": true}}}},
		"navigation": map[string]any{"movementPointsSupported": true, "movementOwner": map[string]any{"active": false}, "movementPoints": map[string]any{"reason": "observed_input_only"}}, "groundEffectsSupported": true, "groundEffects": []any{}}
}
func pointObject(now int64) map[string]any {
	return map[string]any{"guid": "999", "casterGuid": "100", "spellId": 21070, "x": 0, "y": 0, "z": 0, "radiusYards": 5, "firstObservedAtUnixMs": strconv.FormatInt(now, 10), "serverCastTimeMs": uint32(4294967295), "positionRevision": "1"}
}
func pointObserve(t testing.TB, vm *behavior.Session, obs map[string]any, kind string) behavior.Decision {
	t.Helper()
	seq, err := vm.Enqueue(behavior.Event{Kind: "encounter_observation", Value: obs})
	if err != nil {
		t.Fatal(err)
	}
	d, err := vm.Decide(context.Background(), map[string]any{"kind": kind, "observationSequence": strconv.FormatUint(seq, 10)})
	if err != nil {
		t.Fatal(err)
	}
	return d
}
func TestMovementPointsFullAcceptedBundleCastThenEscapeThenResume(t *testing.T) {
	source := acceptedMovementPointsSource(t)
	vm, err := behavior.NewSession(context.Background(), "point-actor-4", source)
	if err != nil {
		t.Fatal(err)
	}
	defer vm.Close()
	obs := pointActorObservation("4")
	ordinary := pointObserve(t, vm, obs, "encounter")
	first, ok := ordinary.Output["action"].(map[string]any)
	if !ok || first["capability"] != "offense" {
		t.Fatal("fixture did not select its original ordinary attack", ordinary.Output)
	}
	id, err := vm.ReserveAction(ordinary)
	if err != nil {
		t.Fatal(err)
	}
	created := time.Now().UnixMilli() - 1000
	obs["groundEffects"] = []any{pointObject(created)}
	obs["navigation"].(map[string]any)["movementPoints"].(map[string]any)["reason"] = "protected_cast_pending"
	advisory := pointObserve(t, vm, obs, "movement_points")
	if advisory.Output["action"] != nil {
		t.Fatal("advisory generated a gameplay action")
	}
	input, ok := advisory.Output["movementPoints"].(map[string]any)
	if !ok {
		t.Fatal("actual ground-effect input unavailable", advisory.Output)
	}
	row := input["points"].([]any)[0].(map[string]any)
	if row["radiusYards"] != float64(5) || row["expiresAtUnixMs"] != float64(created+20000) {
		t.Fatal("actual radius or first-observed clock was replaced", row)
	}
	duplicate := pointObject(created)
	duplicate["positionRevision"] = "2"
	duplicate["serverCastTimeMs"] = uint32(0)
	obs["groundEffects"] = []any{duplicate}
	repeated := pointObserve(t, vm, obs, "movement_points")
	repeatedPoint := repeated.Output["movementPoints"].(map[string]any)["points"].([]any)[0].(map[string]any)
	if repeatedPoint["expiresAtUnixMs"] != row["expiresAtUnixMs"] {
		t.Fatal("query/duplicate CREATE refreshed an old ground object", repeatedPoint, row)
	}
	held := pointObserve(t, vm, obs, "encounter")
	if held.Output["action"] != nil {
		t.Fatal("pending cast was cancelled/replaced", held.Output)
	}
	if vm.Status().Pending != 1 {
		t.Fatal("original cast reservation was lost")
	}
	if _, err := vm.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: "point-actor-4", ActionID: id, Outcome: behavior.ActionUnknown}}); err != nil {
		t.Fatal(err)
	}
	unknown := pointObserve(t, vm, obs, "encounter")
	newDefense, _ := unknown.Output["action"].(map[string]any)
	if newDefense["capability"] != "offense" || newDefense["targetGuid"] != "100" || vm.Status().Pending != 1 {
		t.Fatal("old UNKNOWN blocked independent defense or allowed new movement", unknown.Output, vm.Status())
	}
	if pending := vm.Outstanding(); len(pending) != 1 || pending[0].ActionID != id || pending[0].Outcome != behavior.ActionUnknown {
		t.Fatal("new defense erased the original UNKNOWN", pending)
	}
	if _, err := vm.Reload(context.Background(), source+"\n-- source handoff\n", vm.Status().Revision); err != nil {
		t.Fatal(err)
	}
	reloaded := pointObserve(t, vm, obs, "movement_points")
	reloadPoint := reloaded.Output["movementPoints"].(map[string]any)["points"].([]any)[0].(map[string]any)
	if vm.Status().Pending != 1 || reloadPoint["expiresAtUnixMs"] != row["expiresAtUnixMs"] {
		t.Fatal("source handoff reset UNKNOWN or refreshed an old object", vm.Status(), reloadPoint)
	}
	if _, err := vm.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: "point-actor-4", ActionID: id, Outcome: behavior.ActionConfirmed}}); err != nil {
		t.Fatal(err)
	}
	obs["navigation"].(map[string]any)["movementPoints"].(map[string]any)["reason"] = "observed_input_only"
	escaped := pointObserve(t, vm, obs, "encounter")
	step, ok := escaped.Output["action"].(map[string]any)
	if !ok || step["capability"] != "movement_points_step" {
		t.Fatal("next ordinary cast won over an occupied-point safe yield", escaped.Output)
	}
	obs["groundEffects"] = []any{}
	resumed := pointObserve(t, vm, obs, "encounter")
	attack, ok := resumed.Output["action"].(map[string]any)
	if !ok || attack["capability"] != "offense" {
		t.Fatal("original role did not resume after the visible object disappeared", resumed.Output)
	}
	points := resumed.Output["movementPoints"].(map[string]any)["points"]
	if rows, ok := points.([]any); ok && len(rows) != 0 {
		t.Fatal("actor-retained trail resurrected an absent actual area", points)
	}
	obs["groundEffectsSupported"] = false
	unavailable := pointObserve(t, vm, obs, "encounter")
	if unavailable.Output["movementPoints"] != nil || unavailable.Output["movementPointStatus"].(map[string]any)["phase"] != "ground_effect_input_unavailable" {
		t.Fatal("missing facts were silently estimated", unavailable.Output)
	}
}
func TestMovementPointsPriorityKeepsExplicitAndFriendlySurvivalActions(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "behaviors", "movement-points.lua"))
	if err != nil {
		t.Fatal(err)
	}
	source := "local m=(function()\n" + string(raw) + `
end)();return {
 on_event=function()return true end,
 export_state=function()return {version=1,data={}}end,import_state=function()return true end,
 decide=function(f)local o=f.input.obs;local out={action=f.input.action,encounterOwnership={visitId="1"}}
 local points=m.project(f,o,f.input.points)
 m.prioritize(f,o,"1",out,points,f.input.explicit and out.action or nil);return out end}`
	for _, cap := range []string{"heal", "cleanse", "resurrect", "fear_break", "consume", "cancel_spell", "offense", "cast_spell"} {
		t.Run(cap, func(t *testing.T) {
			vm, err := behavior.NewSession(context.Background(), "point-actor-4", source)
			if err != nil {
				t.Fatal(err)
			}
			defer vm.Close()
			obs := pointActorObservation("4")
			decision, err := vm.Decide(context.Background(), map[string]any{"obs": obs, "action": map[string]any{"capability": cap}, "explicit": cap == "cast_spell", "points": []any{map[string]any{"x": 0, "y": 0, "z": 0, "radiusYards": 5, "expiresAtUnixMs": time.Now().UnixMilli() + 10000}}})
			if err != nil {
				t.Fatal(err)
			}
			got := decision.Output["action"].(map[string]any)["capability"]
			if cap == "offense" {
				if got != "movement_points_step" {
					t.Fatal("ordinary offense did not yield", decision.Output)
				}
			} else if got != cap {
				t.Fatal("explicit/survival choice was replaced", decision.Output)
			}
		})
	}
	for i, guid := range []any{nil, "0", 0} {
		t.Run("ordinary_zero_"+strconv.Itoa(i), func(t *testing.T) {
			vm, err := behavior.NewSession(context.Background(), "point-actor-4", source)
			if err != nil {
				t.Fatal(err)
			}
			defer vm.Close()
			obs := pointActorObservation("4")
			obs["players"].(map[string]any)["4"].(map[string]any)["z"] = 3
			d, err := vm.Decide(context.Background(), map[string]any{"obs": obs, "action": map[string]any{"capability": "offense"}, "points": []any{map[string]any{"x": 0, "y": 0, "z": 0, "radiusYards": 5, "groundEffectGuid": guid, "expiresAtUnixMs": time.Now().UnixMilli() + 10000}}})
			if err != nil || d.Output["action"].(map[string]any)["capability"] != "offense" || d.Output["movementPointStatus"].(map[string]any)["phase"] != "outside_authored_points" {
				t.Fatal("zero ordinary point became unit sphere", d.Output, err)
			}
		})
	}

}

func BenchmarkMovementPointsFourPersistentAcceptedActors(b *testing.B) {
	source := acceptedMovementPointsSource(b)
	bodies := []string{"1", "4", "5", "8"}
	sessions := make([]*behavior.Session, 4)
	for i, body := range bodies {
		vm, err := behavior.NewSession(context.Background(), "point-actor-"+body, source)
		if err != nil {
			b.Fatal(err)
		}
		sessions[i] = vm
		defer vm.Close()
	}
	created := time.Now().UnixMilli()
	b.ReportAllocs()
	b.ResetTimer()
	var group sync.WaitGroup
	for actor, vm := range sessions {
		group.Add(1)
		go func() {
			defer group.Done()
			obs := pointActorObservation(bodies[actor])
			obs["groundEffects"] = []any{pointObject(created)}
			for step := actor; step < b.N; step += 4 {
				decision := pointObserve(b, vm, obs, "movement_points")
				if decision.Output["movementPoints"] == nil {
					b.Error("full accepted advisory did not emit its observed point")
					return
				}
			}
		}()
	}
	group.Wait()
	b.ReportMetric(float64(len(source)), "source_bytes")
}

func TestMovementPointsExistingRangedOwnershipNeverBorrowsForeignOrUnknownToken(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "behaviors", "encounter-commands.lua"))
	if err != nil {
		t.Fatal(err)
	}
	source := "local commands=(function()\n" + string(raw) + `
end)();return {
 on_event=function()return true end,export_state=function()return {version=1,data={}}end,import_state=function()return true end,
 decide=function(f)assert(commands.import_state({version=1,data={requests={},rangedHold=f.input.hold,rangedGround=f.input.ground}}));local owned,blocked=commands.movement_point_owner(f.input.obs,f);return {owned=owned,blocked=blocked}end}`
	for _, kind := range []string{"own", "foreign", "unknown", "pending", "old_visit", "old_body", "expired", "ground_pending", "ground_unknown", "ground_awaiting", "ground_old_scope"} {
		t.Run(kind, func(t *testing.T) {
			vm, err := behavior.NewSession(context.Background(), "point-actor-4", withClassModules(source))
			if err != nil {
				t.Fatal(err)
			}
			defer vm.Close()
			obs := pointActorObservation("4")
			obs["navigation"].(map[string]any)["movementOwner"] = map[string]any{"active": true, "owner": "ranged:owned"}
			hold := map[string]any{"owner": "ranged:owned", "token": "owned-fixture-token", "sessionId": "point-actor-4", "selfGuid": "4", "visitId": "1", "mapId": 349, "untilUnixMs": time.Now().UnixMilli() + 10000}
			switch kind {
			case "foreign":
				hold["owner"] = "other-task"
			case "unknown":
				hold["uncertain"] = true
			case "pending":
				hold["operation"] = map[string]any{}
			case "old_visit":
				hold["visitId"] = "2"
			case "old_body":
				hold["sessionId"] = "other-body"
			case "expired":
				hold["untilUnixMs"] = 1
			}
			var ground any
			if strings.HasPrefix(kind, "ground_") {
				g := map[string]any{"sessionId": "point-actor-4", "selfGuid": "4", "visitId": "1", "id": "owned", "key": "pose", "blocked": map[string]any{}}
				op := map[string]any{"kind": "move_body", "sequence": "1", "heading": "cloud:1", "x": 0, "y": 0, "z": 0}
				switch kind {
				case "ground_pending":
					g["operation"] = op
				case "ground_unknown":
					g["uncertain"] = true
				case "ground_awaiting":
					g["awaiting"] = op
				case "ground_old_scope":
					g["visitId"] = "2"
				}
				ground = g
			}
			result, err := vm.Decide(context.Background(), map[string]any{"obs": obs, "hold": hold, "ground": ground})
			if err != nil {
				t.Fatal(err)
			}
			if kind == "own" {
				if result.Output["owned"].(map[string]any)["token"] != "owned-fixture-token" {
					t.Fatal("lost legitimate current ownership")
				}
			} else if result.Output["owned"] != nil {
				t.Fatal("borrowed foreign/unknown ownership", kind, result.Output)
			}
			if strings.HasPrefix(kind, "ground_") && result.Output["blocked"] != true {
				t.Fatal("retained local ground ledger was forgotten", kind, result.Output)
			}
		})
	}
}

func TestMovementPointsUnauthoredDefaultBundleHasNoAdvisorySideEffects(t *testing.T) {
	source := strings.TrimPrefix(acceptedMovementPointsSource(t), retainedPointProvider)
	vm, err := behavior.NewSession(context.Background(), "point-actor-4", source)
	if err != nil {
		t.Fatal(err)
	}
	defer vm.Close()
	if vm.HasExport(movementPointsHook) {
		t.Fatal("ordinary default registered an unauthored point hook")
	}
	result := pointObserve(t, vm, pointActorObservation("4"), "encounter")
	if result.Output["movementPoints"] != nil || result.Output["movementPointStatus"] != nil {
		t.Fatal("unrelated default policy got point status", result.Output)
	}
}

func TestMovementPointsFirstEstimatedPoseAndContinuedStepStayHonest(t *testing.T) {
	source := acceptedMovementPointsSource(t)
	vm, err := behavior.NewSession(context.Background(), "point-actor-4", source)
	if err != nil {
		t.Fatal(err)
	}
	defer vm.Close()
	obs := pointActorObservation("4")
	own := obs["players"].(map[string]any)["4"].(map[string]any)
	own["positionEstimated"] = true
	obs["groundEffects"] = []any{pointObject(time.Now().UnixMilli() - 1000)}
	first := pointObserve(t, vm, obs, "encounter")
	if first.Output["action"].(map[string]any)["capability"] != "movement_points_step" || first.Output["movementPointStatus"].(map[string]any)["poseEvidence"] != "native_self_estimate" {
		t.Fatal("legitimate first native self estimate was blocked", first.Output)
	}
	id, err := vm.ReserveAction(first)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = vm.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: "point-actor-4", ActionID: id, Outcome: behavior.ActionSettledUnverified, Payload: map[string]any{"capability": "movement_points_step", "transport_written": true, "effect_observed": false}}}); err != nil {
		t.Fatal(err)
	}
	own["x"] = 1.4
	nav := obs["navigation"].(map[string]any)
	nav["bodyMovement"] = map[string]any{"sequenceId": first.Output["action"].(map[string]any)["sequenceId"], "visitId": "1", "transportWritten": true, "positionEstimated": true, "phase": "body_input_written", "x": 1.4, "y": 0, "z": 0}
	continued := pointObserve(t, vm, obs, "encounter")
	if continued.Output["action"].(map[string]any)["capability"] != "movement_points_step" || continued.Output["movementPointStatus"].(map[string]any)["poseEvidence"] != "correlated_native_estimate" {
		t.Fatal("first1.4yd input stranded actor inside5yd", continued.Output)
	}
	nav["motionUnconfirmed"] = true
	unknown := pointObserve(t, vm, obs, "encounter")
	if action, ok := unknown.Output["action"].(map[string]any); ok && action["capability"] == "movement_points_step" {
		t.Fatal("uncertain motion was replayed", unknown.Output)
	}
}
func TestMovementPointsCoincidentVisibleObjectsKeepDistinctLifetimes(t *testing.T) {
	vm, err := behavior.NewSession(context.Background(), "point-actor-4", acceptedMovementPointsSource(t))
	if err != nil {
		t.Fatal(err)
	}
	defer vm.Close()
	now := time.Now().UnixMilli()
	obs := pointActorObservation("4")
	older := pointObject(now - 19000)
	newer := pointObject(now - 5000)
	newer["guid"] = "1000"
	obs["groundEffects"] = []any{older, newer}
	decision := pointObserve(t, vm, obs, "movement_points")
	points := decision.Output["movementPoints"].(map[string]any)["points"].([]any)
	want := map[string]float64{"999": float64(now + 1000), "1000": float64(now + 15000)}
	if len(points) != len(want) {
		t.Fatalf("expected both objects, got %v", points)
	}
	for _, raw := range points {
		p := raw.(map[string]any)
		guid := p["groundEffectGuid"].(string)
		if expires, ok := want[guid]; !ok || p["radiusYards"] != float64(5) || p["expiresAtUnixMs"] != expires {
			t.Fatalf("ground object lost its identity or individual lifetime: %v", p)
		}
		delete(want, guid)
	}
	obs["groundEffects"] = []any{newer}
	again := pointObserve(t, vm, obs, "movement_points")
	for _, raw := range again.Output["movementPoints"].(map[string]any)["points"].([]any) {
		if raw.(map[string]any)["expiresAtUnixMs"] != float64(now+15000) {
			t.Fatal("remaining object's lifetime changed", again.Output)
		}
	}
}
func TestStationaryPoisonShockTracksNewWitnessWithoutRefreshingOldSamples(t *testing.T) {
	source := strings.Replace(acceptedMovementPointsSource(t), "local function decide(frame)", "local function decide(frame)\nframe.clock.unixMs=frame.input.testUnixMs", 1)
	vm, err := behavior.NewSession(context.Background(), "point-actor-4", source)
	if err != nil {
		t.Fatal(err)
	}
	defer vm.Close()
	obs := pointActorObservation("4")
	n := obs["targets"].(map[string]any)["100"].(map[string]any)
	n["entry"], n["x"], n["attackObservation"] = 12222, 3, map[string]any{"victimKnown": true, "victimGuid": "4", "ageMs": "0"}
	points := func(now int, repeat bool) []any {
		t.Helper()
		var seq uint64
		if !repeat {
			seq, err = vm.Enqueue(behavior.Event{Kind: "encounter_observation", Value: obs})
			if err != nil {
				t.Fatal(err)
			}
		} else {
			seq = vm.Status().Cursor
		}
		d, err := vm.Decide(context.Background(), map[string]any{"kind": "movement_points", "observationSequence": strconv.FormatUint(seq, 10), "testUnixMs": now})
		if err != nil {
			t.Fatal(err)
		}
		points, _ := d.Output["movementPoints"].(map[string]any)["points"].([]any)
		return points
	}
	if p := points(10000, false); len(p) != 1 {
		t.Fatal(p)
	}
	obs["worldObservationRevision"] = "2"
	n["attackObservation"].(map[string]any)["ageMs"] = "1209"
	if p := points(12700, false); len(p) != 1 || p[0].(map[string]any)["expiresAtUnixMs"] != float64(13491) {
		t.Fatal("new attack at unchanged pose lost stationary carrier", p)
	}
	if p := points(13500, true); len(p) != 0 {
		t.Fatal("reread extended cached witness", p)
	}
	if p := points(14000, false); len(p) != 0 {
		t.Fatal("duplicate observation rearmed stale position", p)
	}
	obs["worldObservationRevision"] = "3"
	n["x"], n["positionRevision"] = 12, "2"
	n["attackObservation"].(map[string]any)["ageMs"] = "50"
	if p := points(14500, false); len(p) != 1 || p[0].(map[string]any)["x"] != float64(12) {
		t.Fatal("old position survived movement", p)
	}
	n["present"] = false
	if p := points(14520, false); len(p) != 0 {
		t.Fatal("unseen carrier left a trail", p)
	}
}
func TestSludgeObservationActivePulseAndGroundClouds(t *testing.T) {
	vm, err := behavior.NewSession(context.Background(), "point-actor-4", acceptedMovementPointsSource(t))
	if err != nil {
		t.Fatal(err)
	}
	defer vm.Close()
	obs := pointActorObservation("4")
	self := obs["players"].(map[string]any)["4"].(map[string]any)
	self["positionEstimated"] = true
	nav := obs["navigation"].(map[string]any)
	nav["following"], nav["ownerGuid"] = true, "3"
	carrier := obs["targets"].(map[string]any)["100"].(map[string]any)
	carrier["entry"], carrier["x"], carrier["attackObservation"] = 12222, 3, map[string]any{}
	// Empty attack evidence on a seen creature must not take movement.
	noAction := pointObserve(t, vm, obs, "encounter")
	if a, _ := noAction.Output["action"].(map[string]any); a["capability"] == "movement_owner" || a["capability"] == "movement_points_step" ||
		noAction.Output["rangedStance"].(map[string]any)["active"] != false {
		t.Fatal(noAction.Output)
	}
	if points, _ := noAction.Output["movementPoints"].(map[string]any)["points"].([]any); len(points) != 0 {
		t.Fatal(points)
	}

	carrier["attackObservation"] = map[string]any{"victimKnown": true, "victimGuid": "4", "ageMs": "2"}
	now := time.Now().UnixMilli()
	cloud := pointObject(now - 1000)
	cloud["x"] = float64(-1)
	obs["groundEffects"] = []any{cloud}
	occupied := pointObserve(t, vm, obs, "encounter")
	a, _ := occupied.Output["action"].(map[string]any)
	if a["capability"] != "movement_points_step" || a["movementOwner"] != nil {
		t.Fatal("active hazards did not use free bounded movement", occupied.Output)
	}
	points := occupied.Output["movementPoints"].(map[string]any)["points"].([]any)
	if len(points) != 2 {
		t.Fatal(points)
	}
	for _, val := range points {
		p := val.(map[string]any)
		if p["radiusYards"] != float64(5) {
			t.Fatal(p)
		}
		if p["x"] == float64(3) {
			if p["groundEffectGuid"] != nil || p["expiresAtUnixMs"].(float64) > float64(now+3000) {
				t.Fatal("carrier became a persistent cloud", p)
			}
		} else if p["groundEffectGuid"] != "999" || p["expiresAtUnixMs"] != float64(now+19000) {
			t.Fatal(p)
		}
	}
	obs["groundEffects"] = []any{}
	carrier["x"], carrier["positionRevision"] = float64(18), "2"
	clear := pointObserve(t, vm, obs, "encounter")
	points = clear.Output["movementPoints"].(map[string]any)["points"].([]any)
	a, _ = clear.Output["action"].(map[string]any)
	if len(points) != 1 || points[0].(map[string]any)["x"] != float64(18) || a["capability"] == "movement_points_step" || a["capability"] == "movement_owner" {
		t.Fatal("moving carrier left an old center", clear.Output)
	}
	carrier["attackObservation"] = map[string]any{"victimKnown": true, "victimGuid": "4", "ageMs": "6000"}
	stale := pointObserve(t, vm, obs, "movement_points")
	if points, _ := stale.Output["movementPoints"].(map[string]any)["points"].([]any); len(points) != 0 {
		t.Fatal("stale attack created a pulse", points)
	}
	carrier["alive"] = false
	carrier["attackObservation"] = map[string]any{"victimKnown": true, "victimGuid": "4"}
	dead := pointObserve(t, vm, obs, "movement_points")
	if points, _ := dead.Output["movementPoints"].(map[string]any)["points"].([]any); len(points) != 0 {
		t.Fatal("dead carrier left geometry", points)
	}
	carrier["alive"], carrier["entry"] = true, 12221
	slime := pointObserve(t, vm, obs, "movement_points")
	if points, _ := slime.Output["movementPoints"].(map[string]any)["points"].([]any); len(points) != 0 {
		t.Fatal("seen Noxious Slime invented a ground cloud", points)
	}
}

func TestMovementPointsUrgentHealApproachKeepsItsExistingSupportPriority(t *testing.T) {
	for _, kind := range []string{"urgent_heal", "ordinary_dps"} {
		t.Run(kind, func(t *testing.T) {
			vm, err := behavior.NewSession(context.Background(), "point-actor-4", acceptedMovementPointsSource(t))
			if err != nil {
				t.Fatal(err)
			}
			defer vm.Close()
			obs := pointActorObservation("4")
			obs["groundEffects"] = []any{pointObject(time.Now().UnixMilli() - 1000)}
			if kind == "urgent_heal" {
				obs["players"].(map[string]any)["3"] = map[string]any{"guid": "3", "present": true, "aliveKnown": true, "alive": true, "healthKnown": true, "health": 20, "maxHealth": 100, "mapKnown": true, "mapId": 349, "positionKnown": true, "x": 45, "y": 0, "z": 0}
				obs["spells"].(map[string]any)["2050"] = map[string]any{"known": true, "ready": true, "available": true, "capability": "heal", "metadataKnown": true, "maxRange": 40}
				obs["healing"] = map[string]any{"sessionId": "point-actor-4", "hostOwned": true, "caster": map[string]any{"guid": "4", "ready": true, "mana": 30}, "patients": []any{map[string]any{"guid": "3", "health": 20, "maxHealth": 100, "distance": 45}}, "spells": []any{map[string]any{"spellId": 2050, "rank": 1, "level": 1, "cost": 10, "amount": 40, "castMs": 1500, "minRange": 0, "maxRange": 40}}}
			} else {
				obs["targets"].(map[string]any)["100"].(map[string]any)["x"] = 45
				spell := obs["spells"].(map[string]any)["133"].(map[string]any)
				spell["ready"] = false
				spell["metadataKnown"] = true
				spell["maxRange"] = 30
			}
			result := pointObserve(t, vm, obs, "encounter")
			action, ok := result.Output["action"].(map[string]any)
			if !ok {
				t.Fatal("fixture did not produce its meaningful choice", result.Output)
			}
			if kind == "urgent_heal" {
				if action["capability"] != "approach_target" || action["targetGuid"] != "3" {
					t.Fatal("urgent support positioning was overwritten", result.Output)
				}
			} else if action["capability"] != "movement_points_step" {
				t.Fatal("ordinary DPS did not yield to the occupied point", result.Output)
			}
		})
	}
}

func TestMovementPointsObservedSphereUsesOwnReachAndPreservesUnknownAction(t *testing.T) {
	for _, tc := range []struct {
		name     string
		x, z     float64
		known    bool
		reach    float64
		wantStep bool
	}{
		{"center572_still_inside", 5.72, 0, true, 1.5, true}, {"radius650_clear", 6.5, 0, true, 1.5, false},
		{"vertical572_inside", 0, 5.72, true, 1.5, true}, {"diagonal3D_clear", 5.72, 5, true, 1.5, false},
		{"small_actual_reach", 5.72, 0, true, .5, false}, {"known_zero_omitted", 5.72, 0, true, 0, false}, {"unknown_not_offense_veto", 5.72, 0, false, 1.5, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vm, err := behavior.NewSession(context.Background(), "point-actor-4", acceptedMovementPointsSource(t))
			if err != nil {
				t.Fatal(err)
			}
			defer vm.Close()
			obs := pointActorObservation("4")
			own := obs["players"].(map[string]any)["4"].(map[string]any)
			own["x"], own["z"], own["combatReachKnown"], own["combatReach"] = tc.x, tc.z, tc.known, tc.reach
			if tc.name == "known_zero_omitted" {
				delete(own, "combatReach")
			}
			obs["groundEffects"] = []any{pointObject(time.Now().UnixMilli() - 1000)}
			d := pointObserve(t, vm, obs, "encounter")
			action, ok := d.Output["action"].(map[string]any)
			if !ok {
				t.Fatal("unrelated ordinary decision lost", d.Output)
			}
			if (action["capability"] == "movement_points_step") != tc.wantStep {
				t.Fatal(d.Output)
			}
			point := d.Output["movementPoints"].(map[string]any)["points"].([]any)[0].(map[string]any)
			if point["radiusYards"] != float64(5) || point["groundEffectGuid"] != "999" {
				t.Fatal("source radius/identity changed", point)
			}
			if !tc.known && d.Output["movementPointStatus"].(map[string]any)["phase"] != "observed_effect_clearance_unknown" {
				t.Fatal(d.Output)
			}
		})
	}
}

func TestMovementPointsVisibleHostileVolley(t *testing.T) {
	bundle := strings.TrimPrefix(acceptedMovementPointsSource(t), retainedPointProvider)
	const direct = `local last
local encounter_intent={movement_points=function(frame,obs)
 local points={{x=40,y=0,z=0,radiusYards=5,expiresAtUnixMs=frame.clock.unixMs+20000}}
 if obs.worldObservationRevision=="2" then
  local e=obs.groundEffects[2]
  if e then last={x=e.x,y=e.y,z=e.z,radiusYards=e.radiusYards,groundEffectGuid=e.guid,expiresAtUnixMs=frame.clock.unixMs+20000} end
 end
 if last then points[#points+1]=last end
 return points
end}
`
	for _, tc := range []struct{ name, provider string }{{"cloud", retainedPointProvider}, {"direct", direct}} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newMovementPointsActorRig(t, tc.provider+bundle, "4")
			vm := rig.host.vm
			obs := pointActorObservation("4")
			obs["sessionId"] = vm.Status().SessionID
			obs["mapId"] = 429
			own := obs["players"].(map[string]any)["4"].(map[string]any)
			own["mapId"] = obs["mapId"]
			own["x"] = 8.75 // Inside an eight-yard sphere only when this body's reach is included.
			obs["targets"].(map[string]any)["100"].(map[string]any)["mapId"] = obs["mapId"]
			caster := map[string]any{"guid": "101", "entry": 11488, "present": true, "mapKnown": true, "mapId": obs["mapId"]}
			obs["targets"].(map[string]any)["101"] = caster
			caster["activeCast"] = map[string]any{"spellId": 22908, "remainingMs": 500, "revision": "1"}
			caster["factionTemplateHostileToSelf"] = true
			created := time.Now().UnixMilli() - 1000
			other, volley := pointObject(created), pointObject(created)
			other["x"] = 40
			const volleyGUID = "17365880163140632901"
			volley["guid"], volley["spellId"], volley["radiusYards"] = volleyGUID, 22908, 8
			volley["casterGuid"] = caster["guid"]
			obs["groundEffects"] = []any{other}

			check := func(phase, wantAction string, present bool) {
				t.Helper()
				out := pointObserve(t, vm, obs, "encounter").Output
				action, _ := out["action"].(map[string]any)
				if action["capability"] != wantAction {
					t.Fatalf("%s selected %v, want %s", phase, action, wantAction)
				}
				rows := out["movementPoints"].(map[string]any)["points"].([]any)
				var seen, kept int
				for _, value := range rows {
					point := value.(map[string]any)
					if point["groundEffectGuid"] == volleyGUID {
						seen++
						if point["x"] != float64(0) || point["y"] != float64(0) || point["z"] != float64(0) ||
							point["radiusYards"] != float64(8) || point["expiresAtUnixMs"] != float64(created+6000) {
							t.Fatalf("%s lost received Volley geometry or first-seen clock: %v", phase, point)
						}
					} else if point["x"] == float64(40) && point["radiusYards"] == float64(5) {
						kept++
					}
				}
				if kept != 1 || seen > 1 || (seen == 1) != present || len(rows) != kept+seen {
					t.Fatalf("%s: unexpectedly changed active points %v", phase, rows)
				}
			}
			check("START without an area object", "offense", false)
			obs["groundEffects"] = []any{other, volley}
			check("CREATE", "movement_points_step", true)
			obs["worldObservationRevision"] = "2"
			check("repeated area with an actor-retained point", "movement_points_step", true)
			if tc.name == "direct" {
				obs["groundEffectsOverflow"] = true
				check("incomplete area feed retains only the independent authored point", "offense", false)
				delete(obs, "groundEffectsOverflow")
			}
			nav := obs["navigation"].(map[string]any)
			nav["movementOwner"] = map[string]any{"active": true, "owner": "other"}
			check("foreign movement owner", "offense", true)
			nav["movementOwner"] = map[string]any{"active": false}
			delete(caster, "factionTemplateHostileToSelf")
			check("unclassified caster", "offense", false)
			caster["factionTemplateHostileToSelf"] = false
			check("friendly caster", "offense", false)
			caster["factionTemplateHostileToSelf"] = true
			caster["mapId"] = 1
			check("foreign map", "offense", false)
			caster["mapId"] = obs["mapId"]
			volley["firstObservedAtUnixMs"] = strconv.FormatInt(created-6000, 10)
			check("expired while still visible", "offense", false)
			volley["firstObservedAtUnixMs"] = strconv.FormatInt(created, 10)
			obs["groundEffects"] = []any{other}
			check("DESTROY", "offense", false)

			obs["groundEffects"] = []any{other, volley}
			seq, err := vm.Enqueue(behavior.Event{Kind: "encounter_observation", Value: obs})
			if err != nil {
				t.Fatal(err)
			}
			s := strconv.FormatUint(seq, 10)
			rig.stepResponse = map[string]any{"sessionId": vm.Status().SessionID, "selfGuid": "4", "movementPoints": map[string]any{"reason": "already_clear"}}
			ctx := context.WithValue(context.Background(), policyEncounterVisitKey{}, policyEncounterObservation{visit: 1, sequence: s})
			_, receipt, err := rig.host.Step(ctx, map[string]any{"kind": "encounter", "observationSequence": s}, nil)
			if err != nil || receipt == nil || receipt.Outcome != behavior.ActionNotDispatched ||
				strings.Join(rig.callOrder, ",") != "lease,set,step" || len(rig.stepRequests) != 1 || rig.stepRequests[0]["sequenceId"] != s {
				t.Fatalf("typed geometry and bounded step: %v, receipt=%v, calls=%v, writes=%v", err, receipt, rig.callOrder, rig.stepRequests)
			}
			point := rig.updates[0]["points"].([]any)[0].(map[string]any)
			if point["groundEffectGuid"] != volleyGUID || point["radiusYards"] != float64(8) ||
				point["expiresAtUnixMs"] != strconv.FormatInt(created+6000, 10) {
				t.Fatal("reflected setter lost the original area geometry", point)
			}
		})
	}
}

func TestMovementPointsExplicitActorProviderRetainsObservedSphereTag(t *testing.T) {
	bundle := strings.TrimPrefix(acceptedMovementPointsSource(t), retainedPointProvider)
	for _, tagged := range []bool{false, true} {
		t.Run(strconv.FormatBool(tagged), func(t *testing.T) {
			tag := ""
			if tagged {
				tag = ",groundEffectGuid=e.guid"
			}
			source := `local encounter_intent={movement_points=function(frame,obs)
   local e=obs.groundEffects[1]
   return {{x=e.x,y=e.y,z=e.z,radiusYards=e.radiusYards,expiresAtUnixMs=tonumber(e.firstObservedAtUnixMs)+20000` + tag + `}}
  end}
` + bundle
			vm, err := behavior.NewSession(context.Background(), "point-actor-4", source)
			if err != nil {
				t.Fatal(err)
			}
			defer vm.Close()
			obs := pointActorObservation("4")
			obs["players"].(map[string]any)["4"].(map[string]any)["x"] = 5.72
			created := time.Now().UnixMilli() - 1000
			obs["groundEffects"] = []any{pointObject(created)}
			advisory := pointObserve(t, vm, obs, "movement_points")
			row := advisory.Output["movementPoints"].(map[string]any)["points"].([]any)[0].(map[string]any)
			if row["radiusYards"] != float64(5) || row["expiresAtUnixMs"] != float64(created+20000) || tagged && row["groundEffectGuid"] != "999" || !tagged && row["groundEffectGuid"] != nil {
				t.Fatal("actor provider data changed", row)
			}
			if advisory.Output["action"] != nil {
				t.Fatal("advisory dispatched gameplay", advisory.Output)
			}
			decision := pointObserve(t, vm, obs, "encounter")
			action := decision.Output["action"].(map[string]any)
			if (action["capability"] == "movement_points_step") != tagged {
				t.Fatal("explicit provider did not select its requested geometry", decision.Output)
			}
		})
	}
}

func TestAcceptedLuaBuildsCreatureClearancesFromObservedRelationships(t *testing.T) {
	source := strings.TrimPrefix(acceptedMovementPointsSource(t), retainedPointProvider)
	rig := newMovementPointsActorRig(t, source, "4")
	vm := rig.host.vm
	obs := pointActorObservation("4")
	obs["sessionId"] = vm.Status().SessionID
	obs["navigation"].(map[string]any)["creatureClearancesSupported"] = true
	own := obs["players"].(map[string]any)["4"].(map[string]any)
	own["level"], own["levelKnown"] = 45, true
	targets := obs["targets"].(map[string]any)
	enemy := targets["100"].(map[string]any)
	enemy["level"], enemy["levelKnown"], enemy["factionTemplateHostileToSelf"] = 48, true, true
	add := func(id string, level int) map[string]any {
		out := map[string]any{"guid": id, "entry": 83, "levelKnown": true, "level": level, "factionTemplateHostileToSelf": true, "present": true, "aliveKnown": true, "alive": true, "attackable": true, "mapKnown": true, "mapId": 349, "positionKnown": true, "x": 6, "y": 12, "z": 34}
		targets[id] = out
		return out
	}
	add("17379391050321231957", 48)
	add("102", 4)
	add("103", 95)
	add("104", 48)["factionTemplateHostileToSelf"] = false
	add("105", 48)["levelKnown"] = false
	add("106", 48)["templateEntry"] = 83
	obs["creatureTemplates"] = map[string]any{"83": map[string]any{"creatureType": 12}}
	pet := add("107", 48)
	pet["unitFlagsKnown"], pet["unitFlags"] = true, 8
	add("108", 48)["mapId"] = 1
	add("109", 48)["detectRangeAuraBaseYards"] = 10
	add("110", 48)["detectRangeAuraBaseYards"] = -10
	asleep := add("111", 48)
	asleep["attackObservation"] = map[string]any{"victimKnown": true, "victimGuid": "4"}
	obs["controlObserved"] = map[string]any{"111": map[string]any{"active": true}}
	out := pointObserve(t, vm, obs, "encounter").Output
	got := out["movementPoints"].(map[string]any)["creatureClearances"].(map[string]any)
	expected := map[string]float64{"17379391050321231957": 23, "102": 5, "103": 45, "109": 33, "110": 23, "111": 23}
	if len(got) != len(expected) {
		t.Fatal(got)
	}
	for k, v := range expected {
		if got[k] != v {
			t.Fatalf("GUID %s range %v, want %v", k, got[k], v)
		}
	}
	if a, _ := out["action"].(map[string]any); a["capability"] != "offense" || a["targetGuid"] != "100" {
		t.Fatal("the witnessed current target was not fought", a)
	}
	if allow, err := rig.host.deliverDecisionMovementPoints(context.Background(), out, nil, false); err != nil || !allow {
		t.Fatal("ordinary native setter", err)
	}
	if len(rig.updates) != 1 {
		t.Fatal("missing typed native geometry", rig.callOrder)
	}
	wire, ok := rig.updates[0]["creatureClearances"].(map[string]any)
	if !ok || wire["17379391050321231957"] != 23.0 || wire["100"] != nil {
		t.Fatal("typed update changed exact 64-bit identity or selection", wire)
	}
	rig.setterError = errors.New("data update not delivered")
	out["followFormation"] = map[string]any{"visitId": "1"}
	if allow, err := rig.host.deliverDecisionMovementPoints(context.Background(), out, map[string]any{"capability": "heal"}, false); err != nil || allow {
		t.Fatal("failed geometry blocked urgent care or refreshed formation", allow, err)
	}
	if _, err := rig.host.deliverDecisionMovementPoints(context.Background(), out, map[string]any{"capability": "approach_target"}, false); err == nil {
		t.Fatal("dependent approach allowed after failed input replacement")
	}
	own["detectedRangeAuraBaseYards"] = 10
	if points := pointObserve(t, vm, obs, "movement_points").Output["movementPoints"].(map[string]any); points["creatureClearances"].(map[string]any)["17379391050321231957"] != 33.0 {
		t.Fatal(points)
	}
}
