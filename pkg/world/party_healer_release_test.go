package world

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// Joel's rule for the stock death policy: no spirit release while a living
// party healer can resurrect, and a dead party healer with no rescuer waits
// for recovery instead of running from the graveyard. Only an explicit
// release instruction from the party leader (or a living party healer)
// releases. There is no default timer.
func TestDeathRecoveryPartyHealerRule(t *testing.T) {
	module, err := os.ReadFile(filepath.Join("..", "..", "behaviors", "death-recovery.lua"))
	if err != nil {
		t.Fatal(err)
	}
	type fixture struct {
		host    *behavior.Session
		players map[string]any
		group   map[string]any
		obs     map[string]any
		rec     map[string]any
	}
	ctx := context.Background()
	open := func(t *testing.T, tuning string, selfClass int, members ...map[string]any) *fixture {
		t.Helper()
		source := "local r=(function()\n" + string(module) + "\nend)()\n" + tuning + `
return {on_event=r.on_event,export_state=r.export_state,import_state=r.import_state,decide=function(f)
    f.clock={monotonicMs=f.input.now}
    return r.decide(f,f.input.obs,"1")
end}`
		host, err := behavior.NewSessionWithOptions(ctx, "dmw", withClassModules(source), behavior.SessionOptions{ExecutionLimit: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { host.Close() })
		self := map[string]any{"guid": "92", "present": true, "mapKnown": true, "mapId": 429, "aliveKnown": true, "alive": false,
			"healthKnown": true, "health": 0, "classKnown": true, "classId": selfClass}
		players := map[string]any{"92": self}
		rows := []any{}
		for _, m := range members {
			players[m["guid"].(string)] = m
			rows = append(rows, map[string]any{"guid": m["guid"], "online": true})
		}
		group := map[string]any{"known": true, "inGroup": true, "leaderGuid": "3", "members": rows}
		rec := map[string]any{"deathEpoch": "1"}
		obs := map[string]any{"sessionId": "dmw", "selfGuid": "92", "players": players, "recovery": rec, "party": map[string]any{"group": group}}
		return &fixture{host: host, players: players, group: group, obs: obs, rec: rec}
	}
	ally := func(guid string, class int) map[string]any {
		return map[string]any{"guid": guid, "present": true, "mapKnown": true, "mapId": 429, "aliveKnown": true, "alive": true, "classKnown": true, "classId": class}
	}
	step := func(t *testing.T, f *fixture, now int, phase, capability string) {
		t.Helper()
		d, err := f.host.Decide(ctx, map[string]any{"now": now, "obs": f.obs, "observationSequence": "1"})
		if err != nil {
			t.Fatal(err)
		}
		action, _ := d.Output["action"].(map[string]any)
		if d.Output["phase"] != phase || (capability == "" && action != nil) || (capability != "" && (action == nil || action["capability"] != capability)) {
			t.Fatalf("at %d expected %s/%s, got %v", now, phase, capability, d.Output)
		}
	}
	instruct := func(t *testing.T, f *fixture, by string) {
		t.Helper()
		if _, err := f.host.Enqueue(behavior.Event{Kind: "release_spirit_request", Value: map[string]any{"requestedBy": by}}); err != nil {
			t.Fatal(err)
		}
	}
	const healerWait = "party_healer_waiting_for_recovery"

	t.Run("dead_lone_healer_waits_until_leader_instructs", func(t *testing.T) {
		// Evilarlen (priest) dead in Dire Maul; the warrior leader and a mage live.
		f := open(t, "", 5, ally("3", 1), ally("7", 8))
		step(t, f, 100, healerWait, "")
		step(t, f, 3_000, healerWait, "")
		step(t, f, 10_000_000, healerWait, "") // well past the server's own six minutes
		instruct(t, f, "7")                    // a DPS member is neither leader nor healer
		step(t, f, 10_000_100, healerWait, "")
		instruct(t, f, "3") // the party leader
		step(t, f, 10_000_200, "release_spirit", "release_spirit")
		// A new death forgets the earlier instruction.
		f.rec["deathEpoch"] = "2"
		step(t, f, 10_000_300, healerWait, "")
	})
	t.Run("dead_lone_healer_with_whole_party_dead_still_waits", func(t *testing.T) {
		f := open(t, "", 2, ally("3", 1), ally("7", 8)) // paladin
		f.players["3"].(map[string]any)["alive"] = false
		f.players["7"].(map[string]any)["alive"] = false
		step(t, f, 100, healerWait, "")
		step(t, f, 10_000_000, healerWait, "")
	})
	t.Run("dead_dps_with_living_healer_waits", func(t *testing.T) {
		f := open(t, "", 8, ally("3", 1), ally("9", 5)) // mage self, living priest
		step(t, f, 100, "waiting_for_resurrection_offer", "")
		step(t, f, 10_000_000, "waiting_for_resurrection_offer", "")
		instruct(t, f, "3")
		step(t, f, 10_000_100, "release_spirit", "release_spirit")
	})
	t.Run("dead_dps_released_by_living_healer_instruction", func(t *testing.T) {
		f := open(t, "", 4, ally("3", 1), ally("9", 7)) // rogue self, living shaman
		step(t, f, 100, "waiting_for_resurrection_offer", "")
		instruct(t, f, "9")
		step(t, f, 200, "release_spirit", "release_spirit")
	})
	t.Run("tunable_restores_release_without_rescuer", func(t *testing.T) {
		f := open(t, "r.tuning.healer_waits_for_recovery=false", 5, ally("3", 1))
		step(t, f, 100, "release_spirit", "release_spirit")
	})
	t.Run("solo_healer_is_not_a_party_healer", func(t *testing.T) {
		f := open(t, "", 5)
		f.group["inGroup"] = false
		step(t, f, 100, "release_spirit", "release_spirit")
	})
}
