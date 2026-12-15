package modrt

import (
	"context"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// The stock encounter bundle asks the host to decide less often only while
// nothing is going on: once a second with nothing to follow, every 500 ms
// while following (which keeps the 1 s encounter lease alive), and every tick
// as soon as anything is active.
func TestEncounterBundleDecidesLessOftenOnlyWhenIdle(t *testing.T) {
	idle := func() map[string]any {
		obs := pointActorObservation("4")
		obs["targets"], obs["engagement"], obs["groundEffects"] = map[string]any{}, map[string]any{}, []any{}
		// As on the wire: protojson leaves false booleans out.
		delete(obs["players"].(map[string]any)["4"].(map[string]any), "inCombat")
		return obs
	}
	cases := []struct {
		name  string
		edit  func(map[string]any)
		every any // nil: every tick (empty declaration)
	}{
		{"stationary", func(map[string]any) {}, 1000.0},
		{"following", func(o map[string]any) { o["navigation"].(map[string]any)["following"] = true }, 500.0},
		{"movement_owner", func(o map[string]any) {
			o["navigation"].(map[string]any)["movementOwner"] = map[string]any{"active": true}
		}, nil},
		{"free_interaction_slot", func(o map[string]any) {
			// As the host's policy observation carries it: unset is "".
			o["interaction"] = map[string]any{"owner": "", "token": ""}
		}, 1000.0},
		{"questing_runner_work", func(o map[string]any) {
			o["interaction"] = map[string]any{"owner": "exploration"}
			o["navigation"].(map[string]any)["movementOwner"] = map[string]any{"active": true, "owner": "expedition_member_work"}
		}, 500.0},
		{"recovery_custody", func(o map[string]any) { o["interaction"] = map[string]any{"owner": "recovery"} }, nil},
		{"in_combat", func(o map[string]any) {
			o["players"].(map[string]any)["4"].(map[string]any)["inCombat"] = true
		}, nil},
		{"engaged_target", func(o map[string]any) {
			base := pointActorObservation("4")
			o["targets"], o["engagement"] = base["targets"], base["engagement"]
		}, nil},
		{"combat_unknown", func(o map[string]any) {
			o["players"].(map[string]any)["4"].(map[string]any)["combatKnown"] = false
		}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			vm, err := behavior.NewSession(context.Background(), "point-actor-4", acceptedMovementPointsSource(t))
			if err != nil {
				t.Fatal(err)
			}
			defer vm.Close()
			obs := idle()
			c.edit(obs)
			d := pointObserve(t, vm, obs, "encounter")
			observe, present := d.Output["observe"]
			if !present {
				t.Fatal("encounter decision did not declare its cadence", d.Output)
			}
			var got any
			if table, ok := observe.(map[string]any); ok {
				if enc, ok := table["encounter"].(map[string]any); ok {
					got = enc["everyMs"]
				}
			}
			if got != c.every {
				t.Fatalf("everyMs = %v, want %v (observe %v, action %v)", got, c.every, observe, d.Output["action"])
			}
		})
	}
}
