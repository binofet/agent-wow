package world

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// A corpse route the client navmesh repeatedly refuses is reported as a
// blocked recovery with the native reason, instead of a silent one-second
// retry loop. Lua still owns the retry and a new death epoch starts clean.
func TestDeathRecoveryEscalatesRepeatedCorpseRouteRefusal(t *testing.T) {
	module, err := os.ReadFile(filepath.Join("..", "..", "behaviors", "death-recovery.lua"))
	if err != nil {
		t.Fatal(err)
	}
	source := "local r=(function()\n" + string(module) + "\nend)();return {on_event=r.on_event,export_state=r.export_state,import_state=r.import_state,decide=function(f)f.clock={monotonicMs=f.input.now};return r.decide(f,f.input.obs,'1')end}"
	host, err := behavior.NewSessionWithOptions(context.Background(), "dead-route", withClassModules(source), behavior.SessionOptions{ExecutionLimit: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	self := map[string]any{"present": true, "aliveKnown": true, "alive": false, "healthKnown": true, "health": float64(1), "positionKnown": true, "mapKnown": true, "mapId": float64(1), "positionRevision": "1", "x": float64(0)}
	corpse := map[string]any{"guid": "17366161638117343233", "ownerGuid": "1", "present": true, "flagsKnown": true, "position": map[string]any{"known": true, "mapKnown": true, "mapId": float64(1), "x": float64(900), "revision": "1"}}
	recovery := map[string]any{"enabled": true, "deathEpoch": "1", "ghostObserved": true, "ghostMovementSupported": true, "corpseQueryKnown": true, "corpseFound": true, "corpseQueryRevision": "1", "corpseMapId": float64(1), "corpseLocation": map[string]any{"known": true, "mapKnown": true, "mapId": float64(1), "x": float64(900)}, "ownCorpse": corpse}
	obs := map[string]any{"sessionId": "dead-route", "selfGuid": "1", "players": map[string]any{"1": self}, "recovery": recovery}
	step := func(now float64) behavior.Decision {
		t.Helper()
		out, err := host.Decide(context.Background(), map[string]any{"observationSequence": "1", "now": now, "obs": obs})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	refuse := func(d behavior.Decision) {
		t.Helper()
		if a, _ := d.Output["action"].(map[string]any); a["capability"] != "approach_corpse" {
			t.Fatal("expected corpse approach", d.Output)
		}
		id, err := host.ReserveAction(d)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: "dead-route", ActionID: id, Outcome: behavior.ActionNotDispatched, NeverDispatched: true,
			Payload: map[string]any{"capability": "approach_corpse", "self_guid": "1", "death_epoch": "1", "phase": "admission_rejected", "grpc_status": "FailedPrecondition", "grpc_message": "verified corpse route unavailable"}}}); err != nil {
			t.Fatal(err)
		}
	}
	now := float64(1000)
	refuse(step(now))
	if d := step(now + 1); d.Output["phase"] != "route_retry_delay" {
		t.Fatal("first refusal should only back off briefly", d.Output)
	}
	now += 1001
	refuse(step(now))
	now += 1001
	refuse(step(now))
	blocked := step(now + 1)
	if blocked.Output["phase"] != "corpse_route_unavailable" || blocked.Output["action"] != nil || blocked.Output["deathEpoch"] != "1" ||
		blocked.Output["refusals"] != float64(3) || blocked.Output["reason"] != "verified corpse route unavailable" {
		t.Fatal("repeated refusal not escalated", blocked.Output)
	}
	// The escalated state survives a policy reload and still backs off slowly.
	if _, err = host.Reload(context.Background(), withClassModules(source), host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	if d := step(now + 20000); d.Output["phase"] != "corpse_route_unavailable" {
		t.Fatal("blocked route lost across reload or retried too fast", d.Output)
	}
	// Lua keeps owning the retry: geometry or the pose may have changed.
	if d := step(now + 30001); d.Output["phase"] != "approaching_own_corpse" {
		t.Fatal("slow retry never resumed", d.Output)
	}
	// A new death starts with no inherited refusal history.
	recovery["deathEpoch"] = "2"
	if d := step(now + 30002); d.Output["phase"] == "corpse_route_unavailable" {
		t.Fatal("new death inherited stale refusals", d.Output)
	}
}
