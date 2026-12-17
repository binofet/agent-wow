package world

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// DMW 15 Dec 23:28:10: Joel, Mira and Rook had waited five minutes for Arlen
// (priest, alive). Tyrande restarted Arlen's wedged client; for one
// observation Arlen was offline and unobserved, so the bodies saw no rescuer
// and released. Joel's rule: a rescuer seen alive during this death stays the
// rescuer through a missing observation. Only an instruction from the healer
// or leader, or the rescuer observed dead, out of the instance or out of the
// party, permits the release.
func TestDeathRecoveryKeepsAnUnobservedRescuer(t *testing.T) {
	module, err := os.ReadFile(filepath.Join("..", "..", "behaviors", "death-recovery.lua"))
	if err != nil {
		t.Fatal(err)
	}
	source := "local r=(function()\n" + string(module) + `
end)()
return {on_event=r.on_event,export_state=r.export_state,import_state=r.import_state,decide=function(f)
    f.clock={monotonicMs=f.input.now}
    return r.decide(f,f.input.obs,"1")
end}`
	ctx := context.Background()
	type fixture struct {
		host    *behavior.Session
		players map[string]any
		member  map[string]any
		group   map[string]any
		obs     map[string]any
		rec     map[string]any
	}
	open := func(t *testing.T) *fixture {
		t.Helper()
		host, err := behavior.NewSessionWithOptions(ctx, "dmw", withClassModules(source), behavior.SessionOptions{ExecutionLimit: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { host.Close() })
		self := map[string]any{"guid": "91", "present": true, "mapKnown": true, "mapId": 429, "aliveKnown": true, "alive": false, "healthKnown": true, "health": 0, "classKnown": true, "classId": 1}
		players := map[string]any{"91": self, "92": arlen()}
		member := map[string]any{"guid": "92", "online": true}
		group := map[string]any{"known": true, "inGroup": true, "leaderGuid": "91", "members": []any{
			map[string]any{"guid": "91", "online": true}, member, map[string]any{"guid": "93", "online": true}}}
		rec := map[string]any{"deathEpoch": "1"}
		obs := map[string]any{"sessionId": "dmw", "selfGuid": "91", "players": players, "recovery": rec, "party": map[string]any{"group": group}}
		return &fixture{host: host, players: players, member: member, group: group, obs: obs, rec: rec}
	}
	step := func(t *testing.T, f *fixture, now int, phase string) map[string]any {
		t.Helper()
		d, err := f.host.Decide(ctx, map[string]any{"now": now, "obs": f.obs, "observationSequence": "1"})
		if err != nil {
			t.Fatal(err)
		}
		action, _ := d.Output["action"].(map[string]any)
		release := phase == "release_spirit"
		if d.Output["phase"] != phase || (release != (action != nil && action["capability"] == "release_spirit")) {
			t.Fatalf("at %d expected %s, got %v", now, phase, d.Output)
		}
		return d.Output
	}
	const wait = "waiting_for_resurrection_offer"

	t.Run("client restart and missing records keep waiting", func(t *testing.T) {
		f := open(t)
		step(t, f, 100, wait)
		// Arlen's client goes away: offline in the group, record gone.
		f.member["online"] = false
		delete(f.players, "92")
		if d := step(t, f, 330_000, wait); d["rescuerGuid"] != "92" || d["rescuerUnobserved"] != true {
			t.Fatal("the remembered rescuer was not kept", d)
		}
		// A stale or partial record is still not a fact about Arlen.
		for _, stale := range []map[string]any{
			{"guid": "92", "present": false},
			{"guid": "92", "present": true, "aliveKnown": false},
			{"guid": "92", "present": true, "aliveKnown": true, "alive": true, "mapKnown": false},
			{"guid": "92", "present": true, "aliveKnown": true, "alive": true, "mapKnown": true, "mapId": 429, "classKnown": false},
		} {
			f.players["92"] = stale
			step(t, f, 331_000, wait)
		}
		delete(f.players, "92")
		// A policy reload keeps the memory for this death.
		if _, err := f.host.Reload(ctx, withClassModules(source), f.host.Status().Revision); err != nil {
			t.Fatal(err)
		}
		step(t, f, 340_000, wait)
		f.member["online"] = true
		f.players["92"] = arlen()
		if d := step(t, f, 350_000, wait); d["rescuerUnobserved"] != nil {
			t.Fatal(d)
		}
		// A new death starts without the old memory.
		f.member["online"] = false
		delete(f.players, "92")
		f.rec["deathEpoch"] = "2"
		step(t, f, 360_000, "release_spirit")
	})

	t.Run("observed facts end the rescuer", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			change func(f *fixture)
			gone   string
		}{
			{"dead", func(f *fixture) { f.players["92"].(map[string]any)["alive"] = false }, "rescuer_observed_dead"},
			{"left the instance", func(f *fixture) { f.players["92"].(map[string]any)["mapId"] = 0 }, "rescuer_observed_out_of_instance"},
			{"left the party", func(f *fixture) {
				f.group["members"] = []any{map[string]any{"guid": "91", "online": true}}
				delete(f.players, "92")
			}, "rescuer_observed_out_of_party"},
			{"this body left the party", func(f *fixture) { f.group["inGroup"] = false; delete(f.players, "92") }, "rescuer_observed_out_of_party"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := open(t)
				step(t, f, 100, wait)
				// Offline first, so only the later observed fact can release.
				f.member["online"] = false
				step(t, f, 200, wait)
				tc.change(f)
				if d := step(t, f, 300, "release_spirit"); d["rescuerGone"] != tc.gone {
					t.Fatal(d)
				}
			})
		}
	})

	t.Run("the leader's instruction releases while the rescuer is unobserved", func(t *testing.T) {
		f := open(t)
		step(t, f, 100, wait)
		f.member["online"] = false
		delete(f.players, "92")
		step(t, f, 200, wait)
		if _, err := f.host.Enqueue(behavior.Event{Kind: "release_spirit_request", Value: map[string]any{"requestedBy": "93"}}); err != nil {
			t.Fatal(err)
		}
		step(t, f, 300, wait) // a non-leader, non-healer cannot order it
		if _, err := f.host.Enqueue(behavior.Event{Kind: "release_spirit_request", Value: map[string]any{"requestedBy": "91"}}); err != nil {
			t.Fatal(err)
		}
		step(t, f, 400, "release_spirit")
	})
}

func arlen() map[string]any {
	return map[string]any{"guid": "92", "present": true, "mapKnown": true, "mapId": 429, "aliveKnown": true, "alive": true, "classKnown": true, "classId": 5}
}
