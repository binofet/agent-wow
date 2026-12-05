package world

import (
	"context"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"strings"
	"testing"
)

func TestOwnedKeyTaskUsesOneSelectedNativeItemAndObservedDoorEffect(t *testing.T) {
	for _, mode := range []string{"open", "unknown", "cancel", "cancel refused absent", "cancel refused replacement", "cancel unknown", "cancel failed"} {
		t.Run(mode, func(t *testing.T) {
			p := newFallbackPolicyTest(t, "")
			obs := waitTaskObservation()
			p.decide(observeSparseEncounter(t, p, obs))
			waitTaskCommand(t, p, map[string]any{"task": "use_owned_key", "id": "prison_key", "keyGuid": "4611686018427387921", "keyEntry": float64(18249), "spellId": float64(3366), "objectGuid": "17370386736042999809", "objectEntry": float64(177221)})
			next := func(want string) behavior.Decision {
				t.Helper()
				d := p.decide(observeSparseEncounter(t, p, obs))
				a, _ := d.Output["action"].(map[string]any)
				if a["capability"] != want {
					t.Fatal("unexpected key lifecycle action", want, d.Output)
				}
				return d
			}
			settle := func(d behavior.Decision, outcome behavior.ActionOutcome, result map[string]any) {
				t.Helper()
				id, e := p.host.ReserveAction(d)
				if e != nil {
					t.Fatal(e)
				}
				a := d.Output["action"].(map[string]any)
				payload := map[string]any{"capability": a["capability"], "policy_request_id": d.Output["actionRequestId"], "result": result}
				if a["capability"] == "release_interaction" && outcome != behavior.ActionNotDispatched {
					payload["phase"] = "interaction_released"
					payload["self_guid"] = "4"
					payload["visit_id"] = "1"
				}
				_, e = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: outcome, Payload: payload}})
				if e != nil {
					t.Fatal(e)
				}
			}
			object := map[string]any{"guid": "17370386736042999809", "entry": float64(177221), "present": true, "typeKnown": true, "gameObjectType": float64(0), "mapKnown": true, "mapId": float64(obs.GetMapId()), "stateKnown": true, "state": float64(1), "flagsKnown": true, "flags": float64(34), "positionRevision": "7"}
			result := map[string]any{"world": map[string]any{"visitRevision": "1", "requestedGameObjects": []any{object}}, "keyring": map[string]any{"selfGuid": "4", "visitRevision": "1", "known": true, "inventoryRevision": "9", "worldPacketCount": "12", "slots": []any{map[string]any{"bag": float64(255), "slot": float64(6), "itemGuid": "4611686018427387921", "entry": float64(18249), "stackCount": float64(1), "metadataKnown": true}}}}
			settle(next("owned_item_observation"), behavior.ActionConfirmed, result)
			settle(next("acquire_idle_interaction"), behavior.ActionConfirmed, map[string]any{"token": "exact_idle", "state": map[string]any{"interactionOwner": "exploration"}})
			if strings.HasPrefix(mode, "cancel") {
				waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": "prison_key"})
				outcome := behavior.ActionConfirmed
				if mode != "cancel" {
					outcome = behavior.ActionNotDispatched
					if mode == "cancel unknown" {
						outcome = behavior.ActionUnknown
					}
					if mode == "cancel failed" {
						outcome = behavior.ActionFailed
					}
					obs.Interaction = &actionsv1.InteractionObservation{Owner: "exploration", Token: "exact_idle"}
				}
				settle(next("release_interaction"), outcome, map[string]any{})
				if mode != "cancel" {
					if _, e := p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)), p.host.Status().Revision); e != nil {
						t.Fatal(e)
					}
					held := p.decide(observeSparseEncounter(t, p, obs))
					if mode == "cancel unknown" || mode == "cancel failed" {
						obs.Interaction = &actionsv1.InteractionObservation{}
						held = p.decide(observeSparseEncounter(t, p, obs))
						if held.Output["action"] != nil || held.Output["task"].(map[string]any)["phase"] == "complete" {
							t.Fatal("uncertain release retired on lease absence", held.Output)
						}
						return
					}
					if held.Output["action"] != nil || held.Output["task"].(map[string]any)["phase"] != "waiting_for_key_lease_release" {
						t.Fatal("failed release lost original held lease", held.Output)
					}
					obs.Interaction = &actionsv1.InteractionObservation{}
					if mode == "cancel refused replacement" {
						obs.Interaction = &actionsv1.InteractionObservation{Owner: "exploration", Token: "new_idle"}
					}
				}
				d := p.decide(observeSparseEncounter(t, p, obs))
				if d.Output["task"].(map[string]any)["reason"] != "canceled" {
					t.Fatal(d.Output)
				}
				return
			}
			use := next("use_item_on_object")
			a := use.Output["action"].(map[string]any)
			source := a["source"].(map[string]any)
			if a["spellId"] != float64(3366) || a["interactionToken"] != "exact_idle" || source["bag"] != float64(255) || source["slot"] != float64(6) || source["itemGuid"] != "4611686018427387921" {
				t.Fatal("selected key changed", a)
			}
			outcome := behavior.ActionSettledUnverified
			if mode == "unknown" {
				outcome = behavior.ActionUnknown
			}
			settle(use, outcome, map[string]any{"transportWritten": mode != "unknown", "writeUnconfirmed": mode == "unknown"})
			if _, e := p.host.Reload(context.Background(), withClassModules(readEncounterBundle(t)), p.host.Status().Revision); e != nil {
				t.Fatal(e)
			}
			if mode == "unknown" {
				object["state"] = float64(0)
				d := p.decide(observeSparseEncounter(t, p, obs))
				if d.Output["action"] != nil {
					t.Fatal("unknown key use replayed or effect invented", d.Output)
				}
				return
			}
			settle(next("item_on_object_receipt"), behavior.ActionConfirmed, map[string]any{"transportWritten": true, "ownCastGoObserved": true})
			settle(next("owned_item_observation"), behavior.ActionConfirmed, result)
			// A successful cast alone did not certify the requested door transition.
			settle(next("item_on_object_receipt"), behavior.ActionConfirmed, map[string]any{"transportWritten": true, "ownCastGoObserved": true})
			object["state"] = float64(0)
			result["keyring"].(map[string]any)["worldPacketCount"] = "13"
			settle(next("owned_item_observation"), behavior.ActionConfirmed, result)
			settle(next("release_interaction"), behavior.ActionConfirmed, map[string]any{})
			d := p.decide(observeSparseEncounter(t, p, obs))
			task := d.Output["task"].(map[string]any)
			if task["reason"] != "door_open_observed" || task["effect"].(map[string]any)["kind"] != "door_open_observed" {
				t.Fatal("door transition not retained", d.Output)
			}
		})
	}
}
