package world

import (
	"context"
	"fmt"
	classassets "github.com/agent-wow/agent-wow/behaviors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

func consumablePolicySource(t *testing.T, choose bool) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "behaviors", "consumables.lua"))
	if err != nil {
		t.Fatal(err)
	}
	decide := `decide=function(f)return m.decide(f,f.input.encounter,f.input.available~=false) end,`
	if choose {
		decide = `decide=function(f)return {choice=m.choose(f.input.inventory,f.input.encounter,f.input.requested)}end,`
	}
	return classassets.ClassPolicySource + "local m=(function()\n" + string(raw) + "\nend)()\nreturn {" + decide + `on_event=m.on_event,export_state=m.export_state,import_state=m.import_state}`
}

func consumablePolicyFixture() (map[string]any, map[string]any) {
	self := map[string]any{"present": true, "aliveKnown": true, "alive": true, "powerKnown": true, "powerType": float64(0), "power": float64(60), "maxPower": float64(100)}
	obs := map[string]any{"sessionId": "consumable-body", "selfGuid": "6", "visitId": "1", "players": map[string]any{"6": self}, "navigation": map[string]any{"movementOwner": map[string]any{}}}
	view := map[string]any{"sessionId": "consumable-body", "selfGuid": "6", "inventoryKnown": true, "inventoryRevision": "10", "manaDrinkCount": float64(6),
		"consumableContext": map[string]any{"bodyReady": true, "foodBuffKnown": true, "dungeon": true, "selfAuras": map[string]any{"complete": true, "revision": "1", "auras": []any{}}}}
	var items []any
	for index, power := range []float64{21, 40} {
		items = append(items, map[string]any{"metadataKnown": true, "item": map[string]any{"slot": float64(index), "bag": float64(0), "itemGuid": []string{"4611686018427387905", "4611686018427387906"}[index], "entry": float64(60001 + index), "stackCount": float64(3)}, "consumable": map[string]any{"usable": true, "spells": []any{map[string]any{"spellId": float64(430 + index), "drinkSupported": true, "manaPerTick": power}}}})
	}
	view["items"] = items
	return view, obs
}

func consumableBuffFoodFixture() (map[string]any, map[string]any) {
	view, obs := consumablePolicyFixture()
	obs["players"].(map[string]any)["6"].(map[string]any)["power"] = float64(100)
	view["items"].([]any)[0].(map[string]any)["consumable"] = map[string]any{"usable": true, "spells": []any{
		map[string]any{"spellId": float64(5004), "foodSupported": true, "foodAuraSpellId": float64(19705), "foodEffects": []any{map[string]any{"points": float64(4)}}}}}
	return view, obs
}

func TestConsumableLuaKeepsOutdoorFoodSpecificToKnownRogues(t *testing.T) {
	source := consumablePolicySource(t, true)
	for _, class := range []float64{1, 2, 3, 4, 5, 6, 7, 8, 9, 11, 999} {
		for _, known := range []bool{false, true} {
			for _, dungeon := range []any{nil, false, true} {
				t.Run(fmt.Sprintf("class%g/known%t/dungeon%v", class, known, dungeon), func(t *testing.T) {
					view, obs := consumableBuffFoodFixture()
					self := obs["players"].(map[string]any)["6"].(map[string]any)
					self["classKnown"], self["classId"] = known, class
					view["consumableContext"].(map[string]any)["dungeon"] = dungeon
					host, err := behavior.NewSession(context.Background(), "consumable-body", withClassModules(source))
					if err != nil {
						t.Fatal(err)
					}
					defer host.Close()
					out, err := host.Decide(context.Background(), map[string]any{"inventory": view, "encounter": obs})
					if err != nil {
						t.Fatal(err)
					}
					choice, _ := out.Output["choice"].(map[string]any)
					allowed := dungeon == true || known && class == 4
					if allowed && (choice["kind"] != "eat_buff_food" || choice["spellId"] != float64(5004)) || !allowed && choice != nil {
						t.Fatal("explicit false class override or dungeon-only fallback changed", choice)
					}
				})
			}
		}
	}
}

func TestRogueOutdoorFoodStillRequiresUsefulObservedFoodAndQuietBody(t *testing.T) {
	source := consumablePolicySource(t, true)
	for _, mode := range []string{"buff_present", "aura_present", "aura_unknown", "food_buff_unknown", "combat", "metadata_unknown", "class_unknown", "explicit_other_class"} {
		t.Run(mode, func(t *testing.T) {
			view, obs := consumableBuffFoodFixture()
			self := obs["players"].(map[string]any)["6"].(map[string]any)
			self["classKnown"], self["classId"] = true, float64(4)
			facts := view["consumableContext"].(map[string]any)
			facts["dungeon"] = false
			input := map[string]any{"inventory": view, "encounter": obs}
			switch mode {
			case "buff_present":
				facts["foodBuffPresent"] = true
			case "aura_present":
				facts["selfAuras"].(map[string]any)["auras"] = []any{map[string]any{"spellId": float64(19705), "positive": true}}
			case "aura_unknown":
				facts["selfAuras"].(map[string]any)["complete"] = false
			case "food_buff_unknown":
				facts["foodBuffKnown"] = false
			case "combat":
				self["inCombat"] = true
			case "metadata_unknown":
				view["items"].([]any)[0].(map[string]any)["metadataKnown"] = false
			case "class_unknown":
				delete(self, "classKnown")
			case "explicit_other_class":
				self["classId"], input["requested"] = float64(8), "eat_buff_food"
			}
			host, err := behavior.NewSession(context.Background(), "consumable-body", withClassModules(source))
			if err != nil {
				t.Fatal(err)
			}
			defer host.Close()
			out, err := host.Decide(context.Background(), input)
			if err != nil || mode == "explicit_other_class" && out.Output["choice"] == nil || mode != "explicit_other_class" && out.Output["choice"] != nil {
				t.Fatal("outdoor override bypassed facts/combat or changed existing explicit requests", out.Output, err)
			}
		})
	}
}

func TestConsumableLuaChoosesItemsAndThresholdsThroughSameSessionReload(t *testing.T) {
	source := consumablePolicySource(t, true)
	host, err := behavior.NewSessionWithOptions(context.Background(), "consumable-body", withClassModules(source), behavior.SessionOptions{ExecutionLimit: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	view, obs := consumablePolicyFixture()
	input := map[string]any{"inventory": view, "encounter": obs}
	out, err := host.Decide(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if choice := out.Output["choice"].(map[string]any); choice["spellId"] != float64(431) {
		t.Fatal("Lua did not rank actual item-use metadata", choice)
	}
	changed := strings.Replace(source, "drink_below_percent=95", "drink_below_percent=40", 1)
	if _, err = host.Reload(context.Background(), withClassModules(changed), host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	out, err = host.Decide(context.Background(), input)
	if err != nil || out.Output["choice"] != nil {
		t.Fatal("Go still owned consumption threshold", out.Output, err)
	}
	input["requested"] = "drink"
	out, err = host.Decide(context.Background(), input)
	if err != nil || out.Output["choice"].(map[string]any)["spellId"] != float64(431) || host.Status().SessionID != "consumable-body" {
		t.Fatal("explicit request did not share edited selector/body", out.Output, err)
	}
}

func TestConsumableLuaRetainsUnknownItemAcrossRestInterruptionAndReload(t *testing.T) {
	t.Run("drink", func(t *testing.T) { testConsumableUnknownAcrossReload(t, false) })
	t.Run("rogue_outdoor_food", func(t *testing.T) { testConsumableUnknownAcrossReload(t, true) })
}

func testConsumableUnknownAcrossReload(t *testing.T, food bool) {
	t.Helper()
	source := consumablePolicySource(t, false)
	host, err := behavior.NewSessionWithOptions(context.Background(), "consumable-body", withClassModules(source), behavior.SessionOptions{ExecutionLimit: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	view, obs := consumablePolicyFixture()
	wantSpell := float64(431)
	if food {
		view, obs = consumableBuffFoodFixture()
		self := obs["players"].(map[string]any)["6"].(map[string]any)
		self["classKnown"], self["classId"], self["powerType"] = true, float64(4), float64(3)
		view["consumableContext"].(map[string]any)["dungeon"] = false
		wantSpell = 5004
	}
	step := func(available bool) behavior.Decision {
		t.Helper()
		sequence, err := host.Enqueue(behavior.Event{Kind: "inventory_observation", Value: view})
		if err != nil {
			t.Fatal(err)
		}
		out, err := host.Decide(context.Background(), map[string]any{"encounter": obs, "available": available, "observationSequences": map[string]any{"inventory": fmt.Sprint(sequence)}})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	receive := func(d behavior.Decision, payload map[string]any, outcome behavior.ActionOutcome) {
		t.Helper()
		id, err := host.ReserveAction(d)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: "consumable-body", ActionID: id, Outcome: outcome, Payload: payload}}); err != nil {
			t.Fatal(err)
		}
	}
	first := step(true)
	lease := first.Output["action"].(map[string]any)
	if lease["capability"] != "movement_owner" || lease["mode"] != "acquire" {
		t.Fatal("rest did not take finite movement ownership", first.Output)
	}
	owner := lease["owner"].(string)
	receive(first, map[string]any{"capability": "movement_owner", "mode": "acquire", "owner": owner, "result": map[string]any{"token": "rest-token"}}, behavior.ActionConfirmed)
	obs["navigation"].(map[string]any)["movementOwner"] = map[string]any{"active": true, "owner": owner, "remainingMs": "2000"}
	use := step(true)
	action := use.Output["action"].(map[string]any)
	if action["capability"] != "consume" || action["spellId"] != wantSpell {
		t.Fatal("selected item was not used", use.Output)
	}
	receive(use, map[string]any{"capability": "consume", "requestId": action["requestId"], "reconciliationRequired": true}, behavior.ActionSettledUnverified)
	if busy := step(false); busy.Output["action"] != nil {
		t.Fatal("rest displaced primary healing/defense", busy.Output)
	}
	obs["players"].(map[string]any)["6"].(map[string]any)["inCombat"] = true
	stop := step(true)
	release := stop.Output["action"].(map[string]any)
	if release["mode"] != "release" || release["token"] != "rest-token" {
		t.Fatal("incoming combat failed to release only owned rest custody", stop.Output)
	}
	receive(stop, map[string]any{"capability": "movement_owner", "mode": "release", "owner": owner}, behavior.ActionConfirmed)
	if _, err = host.Reload(context.Background(), withClassModules(source+"\n-- same-session edit"), host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	obs["players"].(map[string]any)["6"].(map[string]any)["inCombat"] = false
	obs["navigation"].(map[string]any)["movementOwner"] = map[string]any{}
	out := step(true)
	if out.Output["action"] != nil || out.Output["hold"] == true || host.Status().Pending != 0 {
		t.Fatal("unknown use replayed or blocked ordinary policy after reload", out.Output, host.Status())
	}
	if food {
		return
	}
	t.Run("later_visit_receipt", func(t *testing.T) {
		original := action["requestId"]
		set := view["consumableContext"].(map[string]any)["selfAuras"].(map[string]any)
		set["targetGuid"] = obs["selfGuid"]
		receipt := map[string]any{"requestId": original, "kind": "drink", "spellId": wantSpell}
		view["lastConsumableUse"] = receipt
		set["auras"] = []any{map[string]any{"spellId": wantSpell, "casterGuid": obs["selfGuid"], "positive": true}}
		if d := step(true); d.Output["action"] != nil {
			t.Fatal("active drink replayed", d.Output)
		}
		obs["visitId"] = "2"
		self := obs["players"].(map[string]any)["6"].(map[string]any)
		self["inCombat"] = true
		set["auras"] = []any{}
		assertUnresolved := func() {
			t.Helper()
			d := step(true)
			mem, err := host.State(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			attempt, _ := mem.Checkpoint["data"].(map[string]any)["attempt"].(map[string]any)
			if d.Output["action"] != nil || d.Output["hold"] == true || attempt["id"] != original || attempt["sent"] != true {
				t.Fatal("unresolved drink lost or replayed", d.Output, attempt)
			}
		}
		assertUnresolved()
		receipt["inventoryConfirmed"], receipt["baselineAuraRevision"], set["revision"] = true, "1", "2"
		assertUnresolved()
		receipt["requestId"], receipt["inventoryConfirmed"], receipt["auraObserved"] = "different-use", true, true
		assertUnresolved()
		receipt["requestId"] = original
		set["auras"] = []any{map[string]any{"spellId": wantSpell, "casterGuid": obs["selfGuid"], "positive": true}}
		assertUnresolved()
		set["auras"], set["complete"] = []any{}, false
		assertUnresolved()
		set["complete"] = true
		if d := step(false); d.Output["phase"] != "drink_aura_ended" || d.Output["action"] != nil || d.Output["hold"] == true {
			t.Fatal("exact completed drink remained stuck after changing visit", d.Output)
		}
		if d := step(true); d.Output["action"] != nil {
			t.Fatal("started another rest during combat", d.Output)
		}
		self["inCombat"] = false
		fresh := step(true)
		lease, _ := fresh.Output["action"].(map[string]any)
		if lease["mode"] != "acquire" || fresh.Output["requestId"] == original {
			t.Fatal("quiet receiving visit did not start a distinct rest", fresh.Output)
		}
		receive(fresh, map[string]any{"capability": "movement_owner", "mode": "acquire", "owner": lease["owner"], "result": map[string]any{"token": "next-rest"}}, behavior.ActionConfirmed)
		obs["navigation"].(map[string]any)["movementOwner"] = map[string]any{"active": true, "owner": lease["owner"], "remainingMs": "2000"}
		next := step(true)
		use, _ := next.Output["action"].(map[string]any)
		if use["capability"] != "consume" || use["spellId"] != wantSpell || use["requestId"] != fresh.Output["requestId"] {
			t.Fatal("fresh owned rest did not produce its exact new item use", next.Output)
		}
		receive(next, map[string]any{"capability": "consume", "requestId": use["requestId"]}, behavior.ActionSettledUnverified)
		view["lastConsumableUse"] = map[string]any{"requestId": use["requestId"], "serverRejected": true}
		obs["visitId"] = "3"
		if d := step(true); d.Output["phase"] != "server_rejected" || d.Output["action"].(map[string]any)["token"] != "next-rest" {
			t.Fatal("late rejection did not release the outstanding rest lease", d.Output)
		}
	})
}

func TestConsumableLuaRequiresClockLeaseAndAvoidsActiveFoodBuff(t *testing.T) {
	view, obs := consumablePolicyFixture()
	self := obs["players"].(map[string]any)["6"].(map[string]any)
	self["power"] = float64(100)
	view["items"].([]any)[0].(map[string]any)["consumable"] = map[string]any{"usable": true, "spells": []any{map[string]any{"spellId": float64(5004), "foodSupported": true, "foodAuraSpellId": float64(19705), "foodEffects": []any{map[string]any{"points": float64(4)}}}}}
	view["consumableContext"].(map[string]any)["foodBuffPresent"] = true
	host, err := behavior.NewSession(context.Background(), "consumable-body", withClassModules(consumablePolicySource(t, true)))
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	out, err := host.Decide(context.Background(), map[string]any{"inventory": view, "encounter": obs, "requested": "eat_buff_food"})
	if err != nil || out.Output["choice"] != nil {
		t.Fatal("Lua selected redundant food", out.Output, err)
	}
	// The module reports a missing mechanical capability instead of toggling Follow.
	vm, err := behavior.NewSession(context.Background(), "consumable-body", withClassModules(consumablePolicySource(t, false)))
	if err != nil {
		t.Fatal(err)
	}
	defer vm.Close()
	delete(obs["navigation"].(map[string]any), "movementOwner")
	if _, err = vm.Enqueue(behavior.Event{Kind: "inventory_observation", Value: view}); err != nil {
		t.Fatal(err)
	}
	out, err = vm.Decide(context.Background(), map[string]any{"encounter": obs})
	if err != nil || out.Output["phase"] != "clock_or_movement_lease_unavailable" || out.Output["action"] != nil {
		t.Fatal("missing lease silently changed native follow", out.Output, err)
	}
}

func TestConsumableLuaStopsWalkingFollowerBeforeOneExactUse(t *testing.T) {
	host, err := behavior.NewSessionWithOptions(context.Background(), "consumable-body", withClassModules(consumablePolicySource(t, false)), behavior.SessionOptions{ExecutionLimit: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	view, obs := consumablePolicyFixture()
	contextView := view["consumableContext"].(map[string]any)
	contextView["bodyReady"] = false
	self := obs["players"].(map[string]any)["6"].(map[string]any)
	self["moving"] = true
	step := func() behavior.Decision {
		t.Helper()
		seq, err := host.Enqueue(behavior.Event{Kind: "inventory_observation", Value: view})
		if err != nil {
			t.Fatal(err)
		}
		out, err := host.Decide(context.Background(), map[string]any{"encounter": obs, "observationSequences": map[string]any{"inventory": fmt.Sprint(seq)}})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	first := step()
	request := first.Output["action"].(map[string]any)
	if request["mode"] != "acquire" {
		t.Fatal("walking follower could not request finite stop", first.Output)
	}
	id, err := host.ReserveAction(first)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: "consumable-body", ActionID: id, Outcome: behavior.ActionConfirmed, Payload: map[string]any{"capability": "movement_owner", "mode": "acquire", "owner": request["owner"], "result": map[string]any{"token": "rest-token"}}}}); err != nil {
		t.Fatal(err)
	}
	obs["navigation"].(map[string]any)["movementOwner"] = map[string]any{"active": true, "owner": request["owner"], "remainingMs": "2000"}
	if moving := step(); moving.Output["action"] != nil || moving.Output["phase"] != "awaiting_stationary_body" {
		t.Fatal("item used while still moving", moving.Output)
	}
	self["moving"], contextView["bodyReady"] = false, true
	view["inventoryRevision"] = "11" // Unrelated loot arrived during the stop.
	ready := step()
	if action := ready.Output["action"].(map[string]any); action["capability"] != "consume" || action["spellId"] != float64(431) || action["expectedInventoryRevision"] != "11" {
		t.Fatal("observed stop did not reach chosen exact use", ready.Output)
	}
}

func TestRefusedRestPlacementLeavesTheCurrentLootVoteAvailable(t *testing.T) {
	ctx := context.Background()
	bundle, err := exec.Command("../../dev/encounter-bundle").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, situation := range []string{"mana_recovered", "rest_still_needed"} {
		t.Run(situation, func(t *testing.T) {
			inventory, obs := consumablePolicyFixture()
			sid := obs["sessionId"].(string)
			host, err := behavior.NewSession(ctx, sid, withClassModules(string(bundle)))
			if err != nil {
				t.Fatal(err)
			}
			defer host.Close()
			self := obs["players"].(map[string]any)["6"].(map[string]any)
			nav := obs["navigation"].(map[string]any)
			obs["mapId"], obs["hostOwned"], obs["worldObservationRevision"], obs["spellbookKnown"] = float64(429), true, "7", true
			self["guid"], self["mapId"], self["mapKnown"], self["classKnown"], self["classId"] = "6", float64(429), true, true, float64(9)
			self["positionKnown"], self["movementKnown"] = true, true
			offer := map[string]any{"rollGuid": "50001", "revision": "2", "visitId": "1", "mapId": float64(429), "lootSlot": float64(1), "itemEntry": float64(1234),
				"itemCount": float64(1), "offeredMask": float64(15), "available": true, "phase": "pending"}
			roll := map[string]any{"sessionId": sid, "selfGuid": "6", "visitId": "1", "offers": []any{}}
			step := func(remaining string) behavior.Decision {
				t.Helper()
				if remaining != "" {
					offer["remainingMs"] = remaining
					roll["offers"] = []any{offer}
				}
				sequences := map[string]any{}
				for _, feed := range []struct {
					name string
					view map[string]any
				}{{"loot_roll", roll}, {"inventory", inventory}, {"encounter", obs}} {
					seq, err := host.Enqueue(behavior.Event{Kind: feed.name + "_observation", Value: feed.view})
					if err != nil {
						t.Fatal(err)
					}
					sequences[feed.name] = fmt.Sprint(seq)
				}
				d, err := host.Decide(ctx, map[string]any{"kind": "encounter", "observationSequence": sequences["encounter"], "observationSequences": sequences})
				if err != nil {
					t.Fatal(err)
				}
				return d
			}
			action := func(d behavior.Decision) map[string]any { a, _ := d.Output["action"].(map[string]any); return a }
			request := step("")
			prepare := action(request)
			if prepare["capability"] != "movement_owner" || prepare["mode"] != "acquire" {
				t.Fatal("expected initial drink placement", request.Output)
			}
			id, err := host.ReserveAction(request)
			if err != nil {
				t.Fatal(err)
			}
			if d := step("1400"); action(d) != nil || host.Status().Pending != 1 {
				t.Fatal("live roll displaced an entered lease", d.Output)
			}
			_, err = host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: sid, ActionID: id, Outcome: behavior.ActionNotDispatched,
				Payload: map[string]any{"capability": "movement_owner", "mode": "acquire", "owner": prepare["owner"], "error": "prior idle movement stop is not confirmed written"}}})
			if err != nil {
				t.Fatal(err)
			}
			if err = host.Drain(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err = host.Reload(ctx, withClassModules(string(bundle)), host.Status().Revision); err != nil {
				t.Fatal(err)
			}
			self["positionKnown"], self["movementKnown"] = false, false
			nav["motionUnconfirmed"] = true
			inventory["consumableContext"].(map[string]any)["bodyReady"] = false
			if situation == "mana_recovered" {
				self["power"] = self["maxPower"]
			}
			// A distinct new offer is observed just before its incomplete-facts fallback.
			offer["rollGuid"] = "50002"
			before := step("2020")
			if candidate := action(before); candidate != nil {
				if candidate["capability"] != "movement_owner" || candidate["mode"] != "acquire" {
					t.Fatal("unexpected earlier action", candidate)
				}
				if _, err = host.ReserveAction(before); err != nil {
					t.Fatal(err)
				}
			}
			due := step("1200")
			vote := action(due)
			if vote["capability"] != "loot_roll" || vote["choice"] != "pass" || vote["rollGuid"] != "50002" || vote["offerRevision"] != "2" {
				t.Fatalf("live roll was not selected at the fallback deadline; previous action=%v, current=%v, pending=%d", action(before), vote, host.Status().Pending)
			}
			voteID, err := host.ReserveAction(due)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: sid, ActionID: voteID, Outcome: behavior.ActionUnknown, Payload: vote}}); err != nil {
				t.Fatal(err)
			}
			if d := step("700"); action(d) != nil || host.Status().Pending != 1 {
				t.Fatal("replayed uncertain vote", d.Output)
			}
			if _, err = host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: sid, ActionID: voteID, Outcome: behavior.ActionConfirmed, Payload: vote}}); err != nil {
				t.Fatal(err)
			}
			if d := step("400"); action(d) != nil {
				t.Fatal("duplicated vote or resumed unsafe placement", d.Output)
			}
			self["positionKnown"], self["movementKnown"] = true, true
			nav["motionUnconfirmed"] = false
			inventory["consumableContext"].(map[string]any)["bodyReady"] = true
			recovered := step("0")
			a := action(recovered)
			if situation == "mana_recovered" {
				if a != nil {
					t.Fatal("obsolete drink reacquired movement", a)
				}
			} else if a["capability"] != "movement_owner" || a["mode"] != "acquire" || a["owner"] != prepare["owner"] {
				t.Fatal("needed original rest did not resume on current body facts", recovered.Output)
			}
		})
	}
}
