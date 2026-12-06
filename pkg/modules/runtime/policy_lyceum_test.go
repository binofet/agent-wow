package modrt

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strconv"
	"testing"

	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

func TestLyceumPackagedPolicyCastsAtObservedPack(t *testing.T) {
	source := followFallbackBundle(t)
	for _, tc := range []struct {
		name                string
		class, spell, lower uint32
		selfX               float32
		unknown             bool
		advancing           bool
	}{{"fire on tank", 8, 10215, 2120, 0, false, false}, {"rain on tank", 9, 11677, 5740, 0, true, false},
		{"implicit explosion", 8, 10201, 1449, 18, false, false}, {"moving tank and distant patrol", 8, 10215, 2120, 0, false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			m, native, cb := friendlyEncounterManager(t)
			entry := make([]byte, 20)
			binary.LittleEndian.PutUint32(entry, 230)
			native.OnPacket(ctx, &modv1.WorldPacket{Opcode: opcode.SMSGNewWorld, Payload: entry})
			w := cb.world
			w.VisitRevision, w.ObservedPackets, w.NearbyCreaturesComplete = 2, 5, true
			w.Self.MapId, w.Self.ClassId, w.Self.Level, w.Self.X = 230, tc.class, 50, tc.selfX
			w.Owner = proto.Clone(w.Self).(*worldv1.PlayerState)
			w.Owner.Guid, w.Owner.X, w.Owner.ClassId = 3, 20, 1
			cb.party = &partyv1.StateResponse{SessionId: friendlyEncounterSession, Group: &partyv1.Group{Known: true, InGroup: true, GroupGuid: 100, LeaderGuid: 3, Members: []*partyv1.Member{{Guid: 3, Online: true}, {Guid: 22, Online: true, Self: true}}}}
			for i := 0; i < 3; i++ {
				w.NearbyCreatures = append(w.NearbyCreatures, &worldv1.CreatureState{Guid: 0xf1300022be000001 + uint64(i), Entry: 8894, Present: true, AliveKnown: true, Alive: true, HealthKnown: true, Health: 800, MaxHealth: 1000, MapId: 230, MapKnown: true, UnitFlagsKnown: true, DynamicFlagsKnown: true, UnitFlags: 0x80000,
					PositionKnown: true, PositionRevision: 1, X: float32(19 + i), CombatReachKnown: true, CombatReach: 1.5, AttackVictimKnown: true, AttackVictimGuid: 3, TargetKnown: true, TargetGuid: 3})
			}
			if tc.advancing {
				w.Owner.X, w.Owner.MovementFlags = 29, 1
				w.NearbyCreaturesComplete = false
				patrol := proto.Clone(w.NearbyCreatures[0]).(*worldv1.CreatureState)
				patrol.Guid, patrol.X = patrol.Guid+8, 90
				patrol.AttackVictimKnown, patrol.AttackVictimGuid = false, 0
				patrol.CombatReachKnown, patrol.CombatReach = false, 0
				patrol.Trajectory = &worldv1.CreatureTrajectory{Known: true, Cyclic: true, DurationMs: 3000}
				w.NearbyCreatures = append(w.NearbyCreatures, patrol)
			}
			runtimeControlBook(t, native, 133, tc.lower, tc.spell)
			p, err := m.StartPolicy(ctx, source)
			if err != nil {
				t.Fatal(err)
			}
			defer p.close()
			step := func() (map[string]any, *behavior.ActionReceipt) {
				t.Helper()
				input, err := m.readPolicyObservation(ctx, friendlyEncounterSession, encounterObservationMethod)
				if err != nil {
					t.Fatal(err)
				}
				seq, err := p.Enqueue(behavior.Event{Kind: "encounter_observation", Value: input})
				if err != nil {
					t.Fatal(err)
				}
				s := strconv.FormatUint(seq, 10)
				at := context.WithValue(ctx, policyEncounterVisitKey{}, policyEncounterObservation{visit: 2, sequence: s})
				out, receipt, err := p.Step(at, map[string]any{"kind": "encounter", "observationSequence": s}, nil)
				if err != nil {
					t.Fatal(err)
				}
				return out, receipt
			}
			if _, receipt := step(); receipt != nil || len(cb.writes) != 0 {
				t.Fatal("startup wrote before gaining its own lease", receipt, cb.writes)
			}
			if _, err = p.Enqueue(behavior.Event{Kind: "command", Value: map[string]any{"task": "lyceum_push", "enabled": true, "selfGuid": "22", "visitId": "2"}}); err != nil {
				t.Fatal(err)
			}
			if tc.unknown {
				send := m.session.SendPacket
				m.session.SendPacket = func(ctx context.Context, code uint32, body []byte) error {
					if err := send(ctx, code, body); err != nil {
						return err
					}
					return errors.New("uncertain pack cast")
				}
			}
			out, receipt := step()
			if receipt == nil || len(cb.writes) != 1 || cb.writes[0].Opcode != opcode.CMSGCastSpell {
				t.Fatalf("wanted one ordinary cast, got receipt=%+v writes=%v out=%+v", receipt, cb.writes, out)
			}
			body := cb.writes[0].Payload
			if binary.LittleEndian.Uint32(body[1:]) != tc.spell {
				t.Fatalf("wrong learned rank: %x", body)
			}
			mask := binary.LittleEndian.Uint32(body[6:])
			if tc.spell == 10201 {
				if mask != 0 || len(body) != 10 {
					t.Fatalf("caster-centered packet %x", body)
				}
			} else {
				if mask != 64 || len(body) != 23 {
					t.Fatalf("invalid destination cast: %x", body)
				}
				x := math.Float32frombits(binary.LittleEndian.Uint32(body[11:]))
				if tc.advancing && (x < 19 || x > 21) || !tc.advancing && x != 20 {
					t.Fatalf("ground packet missed the observed pack: %x", body)
				}
			}
			if tc.unknown {
				if receipt.Outcome != behavior.ActionUnknown {
					t.Fatal(receipt)
				}
				if _, err = p.Reload(ctx, source+"\n-- same actor", p.vm.Status().Revision); err != nil {
					t.Fatal(err)
				}
				if _, r := step(); r != nil && r.ActionID == receipt.ActionID {
					t.Fatal("new role decision reused the uncertain operation", r, cb.writes)
				}
				_, pending := p.vm.Inspect()
				found := false
				for _, row := range pending {
					if row.ActionID == receipt.ActionID && row.Outcome == behavior.ActionUnknown {
						found = true
					}
				}
				if !found {
					t.Fatal("new role decision erased the uncertain cast", pending)
				}
			} else if receipt.Outcome != behavior.ActionTransportAccepted {
				t.Fatal(receipt)
			}
		})
	}
}

func TestLyceumPushKeepsFormationAndProtectsBystanders(t *testing.T) {
	ctx := context.Background()
	source := followFallbackBundle(t)
	vm, err := behavior.NewSession(ctx, "point-actor-4", source)
	if err != nil {
		t.Fatal(err)
	}
	defer vm.Close()
	o := pointActorObservation("4")
	o["mapId"], o["nearbyCreaturesComplete"] = 230, true
	players := o["players"].(map[string]any)
	self := players["4"].(map[string]any)
	self["classKnown"], self["classId"], self["mapId"], self["powerKnown"], self["power"] = true, 8, 230, true, 1000
	owner := map[string]any{"guid": "3", "present": true, "aliveKnown": true, "alive": true, "mapKnown": true, "mapId": 230, "positionKnown": true, "positionRevision": "1", "x": 20, "movementKnown": true}
	players["3"] = owner
	nav := o["navigation"].(map[string]any)
	nav["followOwner"], nav["ownerGuid"], nav["followRevision"], nav["followFormationSupported"], nav["groundNavigationConfigured"] = owner, "3", "1", true, true
	targets := map[string]any{}
	o["targets"] = targets
	for i := 0; i < 4; i++ {
		id := fmt.Sprint(100 + i)
		row := map[string]any{"guid": id, "present": true, "mapKnown": true, "mapId": 230, "positionKnown": true, "positionRevision": "1", "x": 20 + i, "aliveKnown": true, "alive": true, "attackable": true, "healthKnown": true, "health": 800, "maxHealth": 1000, "combatReach": 1.5}
		if i < 3 {
			row["attackObservation"] = map[string]any{"victimKnown": true, "victimGuid": "3"}
		} else {
			row["x"] = 25.5
		}
		targets[id] = row
	}
	spells := o["spells"].(map[string]any)
	spells["10215"] = map[string]any{"known": true, "metadataKnown": true, "ready": true, "available": true, "familyId": 2120, "maxRange": 30, "rank": 5, "cost": "100", "castTimeMs": 2000}
	decide := func() map[string]any { return pointObserve(t, vm, o, "encounter").Output }
	command := func(on bool) {
		t.Helper()
		if _, err := vm.Enqueue(behavior.Event{Kind: "command", Value: map[string]any{"task": "lyceum_push", "enabled": on, "selfGuid": "4", "visitId": "1"}}); err != nil {
			t.Fatal(err)
		}
	}
	if out := decide(); out["lyceumPush"] != nil {
		t.Fatal("implicit push", out)
	}
	command(true)
	if out := decide(); out["lyceumPush"] == nil || isPackCast(out) {
		t.Fatal("untouched bystander within radius plus reach", out)
	}
	row := targets["103"].(map[string]any)
	o["nearbyCreaturesComplete"], owner["moving"] = false, true
	row["x"], row["combatReach"] = 22, nil
	row["trajectory"] = map[string]any{"known": true, "cyclic": true, "durationMs": 3000}
	row["attackObservation"] = map[string]any{"targetKnown": true, "targetGuid": "3"}
	if out := decide(); isPackCast(out) {
		t.Fatal("moving bystander inside the footprint was counted as engaged", out)
	}
	row["x"] = 10
	row["trajectory"] = map[string]any{"known": true, "durationMs": 3000, "ageMs": "200",
		"destinationKnown": true, "destinationX": 40, "destinationY": 0, "destinationZ": 0}
	if out := decide(); isPackCast(out) {
		t.Fatal("a bystander's observed travel segment crossed the spell footprint", out)
	}
	o["nearbyCreaturesComplete"], owner["moving"] = true, false
	row["x"], row["combatReach"], row["trajectory"] = 25.5, 1.5, nil
	row["attackObservation"], row["protected"] = map[string]any{"victimKnown": true, "victimGuid": "3"}, true
	if out := decide(); isPackCast(out) {
		t.Fatal("protected pack member was hit", out)
	}
	row["positionKnown"] = false
	if out := decide(); isPackCast(out) {
		t.Fatal("loss of a protected member's position cleared its footprint", out)
	}
	row["x"], row["positionKnown"], row["combatReach"] = 80, true, nil
	if out := decide(); isPackCast(out) {
		t.Fatal("a protected member's unknown reach cleared its footprint", out)
	}
	row["combatReach"] = 1.5
	requireAction := func(out map[string]any, capability, target string) {
		t.Helper()
		action, _ := out["action"].(map[string]any)
		if action["capability"] != capability || action["targetGuid"] != target {
			t.Fatalf("wanted %s on %s, got %+v", capability, target, out)
		}
	}
	o["support"] = map[string]any{"interrupts": []any{map[string]any{"targetGuid": "100", "castRevision": "7", "spellId": 2139, "ready": true, "healing": true, "remainingMs": 500}}}
	requireAction(decide(), "interrupt", "100")
	delete(o, "support")
	o["activeMeleeTargetGuid"] = "100"
	requireAction(decide(), "melee_stop", "100")
	delete(o, "activeMeleeTargetGuid")
	self["moving"] = true
	o["targetMovement"] = map[string]any{"visitId": "1", "targetGuid": "100", "phase": "approaching"}
	requireAction(decide(), "stop_movement", "4")
	self["moving"] = false
	delete(o, "targetMovement")
	if out := decide(); !isPackCast(out) {
		t.Fatal("settled caster never selected the pack", out)
	}
	owner["moving"] = true
	if out := decide(); out["followFormation"] == nil || out["action"] != nil || out["focusGuid"] == nil {
		t.Fatal("lost combat formation", out)
	}
	nav["groundNavigationConfigured"] = false
	self["x"], owner["moving"] = 20, false
	if out := decide(); out["followFormation"] != nil || out["lyceumPush"].(map[string]any)["phase"] == "following_party_advance" {
		t.Fatal("settled near-owner fallback kept holding offense", out)
	}
	command(false)
	if out := decide(); out["lyceumPush"] != nil || out["followFormation"] != nil {
		t.Fatal("cancelled push overrode normal combat", out)
	}
	command(true)
	o["visitId"] = "2"
	if out := decide(); out["lyceumPush"] != nil {
		t.Fatal("old order crossed visits", out)
	}
}

func isPackCast(out map[string]any) bool {
	a, _ := out["action"].(map[string]any)
	return a["capability"] == "cast_spell"
}

func TestLyceumPushDefersNewLootAndReleasesAnOpenWindow(t *testing.T) {
	ctx := context.Background()
	vm, err := behavior.NewSession(ctx, "point-actor-4", followFallbackBundle(t))
	if err != nil {
		t.Fatal(err)
	}
	defer vm.Close()
	obs := pointActorObservation("4")
	obs["mapId"], obs["targets"], obs["engagement"] = 230, map[string]any{}, map[string]any{}
	self := obs["players"].(map[string]any)["4"].(map[string]any)
	self["mapId"], self["unitFlagsKnown"] = 230, true
	loot := map[string]any{"sessionId": obs["sessionId"], "selfGuid": "4", "self": self, "inventoryKnown": true, "generalFreeSlots": 4,
		"actions": map[string]any{"position": map[string]any{"known": true, "mapKnown": true, "mapId": 230}},
		"corpses": []any{map[string]any{"guid": "888", "present": true, "mapKnown": true, "mapId": 230, "positionKnown": true, "x": 1,
			"aliveKnown": true, "healthKnown": true, "dynamicFlags": 1}}}
	enqueue := func(kind string, value map[string]any) string {
		t.Helper()
		seq, err := vm.Enqueue(behavior.Event{Kind: kind, Value: value})
		if err != nil {
			t.Fatal(err)
		}
		return strconv.FormatUint(seq, 10)
	}
	decide := func() map[string]any {
		t.Helper()
		ls := enqueue("corpse_loot_observation", loot)
		es := enqueue("encounter_observation", obs)
		d, err := vm.Decide(ctx, map[string]any{"kind": "encounter", "observationSequence": es, "observationSequences": map[string]any{"corpse_loot": ls}})
		if err != nil {
			t.Fatal(err)
		}
		return d.Output
	}
	if out := decide(); out["corpseLoot"].(map[string]any)["phase"] != "open_selected_corpse" {
		t.Fatal("ordinary quiet corpse was unavailable", out)
	}
	enqueue("command", map[string]any{"task": "lyceum_push", "enabled": true, "selfGuid": "4", "visitId": "1"})
	if out := decide(); out["corpseLoot"].(map[string]any)["phase"] != "higher_priority_or_unavailable" || out["action"] != nil {
		t.Fatal("push opened incidental loot", out)
	}
	loot["state"] = map[string]any{"pendingCorpseGuid": "888", "phase": "window_open"}
	loot["window"] = map[string]any{"observed": true, "openRequestId": "1"}
	if out := decide(); out["corpseLoot"].(map[string]any)["phase"] != "release_window" || out["action"].(map[string]any)["capability"] != "loot_close" {
		t.Fatal("push lost already-owned loot cleanup", out)
	}
}
