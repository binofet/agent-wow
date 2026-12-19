package world

import (
	"os"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"

	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// Joel: Illyanna is pulled at the east apex of her patrol, nearest the ramp,
// and never while the party is hurt. The script waits on observed position and
// readiness, then issues the ordinary engage.
func TestBossScriptPullsIllyannaOnlyAtTheApexWithAReadyParty(t *testing.T) {
	p, obs := newFallbackPolicyTest(t, ""), fallbackObservation()
	obs.MapId = proto.Uint32(429)
	addFallbackTarget(obs, fallbackNPC, 0, 1000)
	boss := obs.Targets[fallbackGUID(fallbackNPC)]
	boss.Entry, boss.MapId, boss.PositionAgeMs = 11488, proto.Uint32(429), proto.Uint64(400)
	boss.X, boss.Y, boss.Z = -40, 547, 28.6
	self := obs.Players[fallbackGUID(fallbackSelf)]
	self.HealthKnown, self.Health, self.MaxHealth = true, 1000, 1000
	p.decide(p.observe(obs))
	if _, err := p.host.Enqueue(behavior.Event{Kind: "command", Value: map[string]any{"task": "boss_script", "id": "illyanna-test", "script": "dmw_illyanna"}}); err != nil {
		t.Fatal(err)
	}
	phase := func(want string) map[string]any {
		t.Helper()
		out := p.decide(p.observe(obs)).Output
		script, _ := out["bossScript"].(map[string]any)
		if script["phase"] != want {
			t.Fatal("boss script phase", want, out)
		}
		return out
	}
	// Far from the wait anchor (the 1ff30193 wipe): never pull, whatever the boss does.
	self.X, self.Y, self.Z = 99, 372, 28.6
	boss.X, boss.Y = 78, 546
	if out := phase("waiting_at_anchor"); out["action"] != nil {
		t.Fatal("pulled away from the wait anchor", out["action"])
	}
	// The former wait point overlaps the pack south of the ramp. Even
	// with Illyanna at her apex, standing in that pack is no longer ready.
	self.X, self.Y, self.Z = 90, 500, 28.6
	if out := phase("waiting_at_anchor"); out["action"] != nil {
		t.Fatal("pulled from the occupied wait point", out["action"])
	}
	self.X, self.Y, self.Z = 96, 520, 28.6
	boss.PositionAgeMs = proto.Uint64(2501)
	if out := phase("waiting_for_fresh_position"); out["action"] != nil {
		t.Fatal("pulled from a stale apex sighting", out["action"])
	}
	boss.PositionAgeMs = proto.Uint64(400)
	boss.X, boss.Y = -40, 547
	if out := phase("waiting_for_patrol_apex"); out["action"] != nil {
		t.Fatal("pulled away from the apex", out["action"])
	}
	boss.X, boss.Y = 78, 546
	self.Health = 500
	if out := phase("party_not_ready"); out["action"] != nil {
		t.Fatal("pulled with a hurt party", out["action"])
	}
	self.Health = 1000
	// A member who is not observed (another map, out of sight) is unknown, not unready.
	obs.Party = &actionsv1.EncounterParty{Group: fallbackRoster(true)}
	phase("pulled")
	out := phase("pulled") // the ordinary engage acts on the next frame
	if engage, _ := out["engageIntent"].(map[string]any); engage["id"] != "illyanna-test" || engage["ownershipKnown"] != true {
		t.Fatal("script pull lost its own engage identity", out)
	}
	rows, _ := out["queue"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["pullRequested"] != true || rows[0].(map[string]any)["targetGuid"] != fallbackGUID(fallbackNPC) {
		t.Fatal("script did not request the ordinary pull in the shared queue", out)
	}
}

func TestRavenoakEscort(t *testing.T) {
	for _, mode := range []string{"initialStale", "initialGone", "initialSwap", "paired", "replace", "replaceSame", "otherBoss", "batchExit", "outside", "stale", "escort stale", "different", "protected", "far", "neighbor"} {
		t.Run(mode, func(t *testing.T) {
			module, err := os.ReadFile("../../behaviors/movement-points.lua")
			if err != nil {
				t.Fatal(err)
			}
			p, o := newRangedRoutePolicy(t, "local encounter_intent={role='tank'}\nlocal encounter_movement_points=(function()\n"+string(module)+"\nend)()\n"), leaderPlanObservation()
			o.HostOwned = proto.Bool(true)
			o.Players["4"].ClassKnown, o.Players["4"].ClassId = true, 1
			clear(o.Spells)
			o.MeleeKnown = true
			o.MapId = proto.Uint32(429)
			o.Navigation.MovementPointsSupported = true
			for _, u := range o.Players {
				u.MapId = o.MapId
				u.X, u.Y, u.Z = 96, 520, 28.6
				u.MovementKnown = true
				u.CombatKnown = true
			}
			boss := o.Targets[fallbackGUID(fallbackNPC)]
			boss.MapId = o.MapId
			boss.Entry, boss.X, boss.Y, boss.Z, boss.PositionAgeMs = 11488, 85, 546, 28.6, proto.Uint64(300)
			add := func(g uint64, entry uint32, x float32) *actionsv1.EncounterCreature {
				v := proto.Clone(boss).(*actionsv1.EncounterCreature)
				v.Guid = g
				v.Entry = entry
				v.X = x
				o.Targets[fallbackGUID(g)] = v
				return v
			}
			escort := add(fallbackNPC+1, 14308, 81)
			add(fallbackNPC+2, 11470, 77)
			tick := func() map[string]any { return p.decide(observeSparseEncounter(t, p, o)).Output }
			tick()
			if _, e := p.host.Enqueue(behavior.Event{Kind: "command", Value: map[string]any{"task": "boss_script", "id": "window", "script": "dmw_illyanna"}}); e != nil {
				t.Fatal(e)
			}
			if mode == "initialStale" || mode == "initialSwap" {
				escort.PositionAgeMs = proto.Uint64(2700)
			}
			if mode == "initialGone" {
				delete(o.Targets, fallbackGUID(fallbackNPC+1))
			}
			tick()
			switch mode {
			case "initialStale", "initialGone":
				escort.PositionAgeMs = proto.Uint64(300)
				o.Targets[fallbackGUID(fallbackNPC+1)] = escort
				mode = "paired"
			case "initialSwap":
				delete(o.Targets, fallbackGUID(fallbackNPC+1))
				add(fallbackNPC+3, 14308, 81)
				out := tick()
				a, _ := out["action"].(map[string]any)
				if a["targetGuid"] == fallbackGUID(fallbackNPC) {
					t.Fatal("replaced escort", a)
				}
				return
			case "replace", "replaceSame":
				id := "new"
				if mode == "replaceSame" {
					id = "window"
				}
				if _, err := p.host.Enqueue(behavior.Event{Kind: "command", Value: map[string]any{"task": "boss_script", "id": id, "script": "dmw_illyanna"}}); err != nil {
					t.Fatal(err)
				}
				boss.X = 65
			case "otherBoss":
				add(fallbackNPC+3, 11488, 79)
			case "batchExit":
				boss.X = 65
				observeSparseEncounter(t, p, o)
				boss.X = 85
			case "outside":
				boss.X = 65
			case "stale":
				boss.PositionAgeMs = proto.Uint64(2501)
			case "escort stale":
				escort.PositionAgeMs = proto.Uint64(2501)
			case "different":
				escort.Entry = 11473
			case "protected":
				escort.Protected = true
			case "far":
				escort.X = 70
			case "neighbor":
				add(fallbackNPC+3, 14308, 82)
			}
			out := tick()
			a, _ := out["action"].(map[string]any)
			if mode == "replace" || mode == "replaceSame" || mode == "batchExit" || mode == "otherBoss" || mode == "outside" || mode == "stale" {
				if a["targetGuid"] == fallbackGUID(fallbackNPC) {
					t.Fatal("chase", a)
				}
				return
			}
			if mode == "paired" && (a["capability"] != "approach_target" || a["targetGuid"] != fallbackGUID(fallbackNPC)) {
				t.Fatal("approach", a, out["bossScript"], out["queue"])
			}
			m, _ := out["movementPoints"].(map[string]any)
			c, _ := m["creatureClearances"].(map[string]any)
			if c[fallbackGUID(fallbackNPC+2)] == nil || (c[fallbackGUID(fallbackNPC+1)] == nil) != (mode == "paired") {
				t.Fatal(c, a, out["bossScript"])
			}
		})
	}
}
