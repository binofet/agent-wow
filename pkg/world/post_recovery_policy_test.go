package world

import (
	"context"
	"errors"
	classassets "github.com/agent-wow/agent-wow/behaviors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// Recuperation uses the existing complete policy, not a second resurrection
// resource selector or a native active-recovery gate after observed life.
func TestPostRecoverySharedLuaHealingDrinkAndDefenseKeepTheirCustody(t *testing.T) {
	module, err := os.ReadFile(filepath.Join("..", "..", "behaviors", "consumables.lua"))
	if err != nil {
		t.Fatal(err)
	}
	source := classassets.ClassPolicySource + "local encounter_consumables=(function()\n" + string(module) + "\nend)()\n" + readEncounterBundle(t)
	host, err := behavior.NewSessionWithOptions(context.Background(), fallbackSession, withClassModules(source), behavior.SessionOptions{ExecutionLimit: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, obs := &fallbackPolicyTest{t: t, host: host}, positionedHealObservation()
	key := fallbackGUID(fallbackSelf)
	self := obs.Players[key]
	self.HealthKnown, self.Health, self.MaxHealth = true, 0, 100
	self.PowerKnown, self.PowerType, self.Power, self.MaxPower = true, 0, 60, 100
	self.ClassKnown, self.ClassId, self.LevelKnown, self.Level = true, 5, true, 30
	self.Alive = proto.Bool(false)
	obs.Healing.Caster.Ready = false
	patient := obs.Healing.Patients[0]
	patient.Guid, patient.Health, patient.Distance = fallbackSelf, 0, proto.Float64(0)
	obs.Navigation = &actionsv1.NavigationObservation{MovementOwner: &actionsv1.MovementOwnerState{}}
	view, _ := consumablePolicyFixture()
	view["sessionId"], view["selfGuid"] = fallbackSession, key
	observeInventory := func() string {
		t.Helper()
		seq, err := p.host.Enqueue(behavior.Event{Kind: "inventory_observation", Value: view})
		if err != nil {
			t.Fatal(err)
		}
		return fallbackGUID(seq)
	}
	step := func() behavior.Decision {
		t.Helper()
		inventorySequence := observeInventory()
		out, err := p.host.Decide(context.Background(), map[string]any{"kind": "encounter", "observationSequence": p.observe(obs),
			"observationSequences": map[string]any{"inventory": inventorySequence}})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	receive := func(id uint64, outcome behavior.ActionOutcome, payload map[string]any) {
		t.Helper()
		if _, err := p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
			SessionID: fallbackSession, ActionID: id, Outcome: outcome, Payload: payload}}); err != nil {
			t.Fatal(err)
		}
	}
	if dead := step(); dead.Output["action"] != nil {
		t.Fatal("dead body authored a living resource action", dead.Output)
	}
	self.Alive, self.Health = proto.Bool(true), 20
	obs.Healing.Caster.Ready, patient.Health = true, 20
	heal := step()
	action, _ := heal.Output["action"].(map[string]any)
	if action["capability"] != "heal" || action["targetGuid"] != key {
		t.Fatal("actual life did not enter existing Lua self triage", heal.Output)
	}
	id, err := p.host.ReserveAction(heal)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.host.ReserveAction(heal); !errors.Is(err, behavior.ErrFenced) {
		t.Fatal("original heal decision could be replayed", err)
	}
	healPayload := map[string]any{"capability": "heal", "target_guid": key, "spell_id": action["spellId"]}
	receive(id, behavior.ActionUnknown, healPayload)
	if _, err = p.host.Reload(context.Background(), withClassModules(source+"\n-- same-body resource recovery"), p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	// Fresh full health does not establish this heal's effect or settle its
	// UNKNOWN. The same Lua item policy may still begin a distinct finite rest.
	self.Health, patient.Health = 100, 100
	lease := step()
	wantHeal := behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionUnknown,
		Action: map[string]any{"capability": "heal", "sessionId": fallbackSession, "selfGuid": key,
			"visitId": fallbackGUID(obs.VisitId), "targetGuid": key, "spellId": action["spellId"]}}
	assertHealUnknown := func(total int) {
		t.Helper()
		pending := p.host.Outstanding()
		if len(pending) != total || len(pending) == 0 || !reflect.DeepEqual(pending[0], wantHeal) {
			t.Fatal("independent recovery changed the original UNKNOWN heal identity or outcome", pending, wantHeal)
		}
	}
	assertHealUnknown(1)
	request, _ := lease.Output["action"].(map[string]any)
	if request["capability"] != "movement_owner" || request["mode"] != "acquire" {
		t.Fatal("shared Lua mana policy did not begin its finite rest", lease.Output)
	}
	owner, _ := request["owner"].(string)
	leaseID, err := p.host.ReserveAction(lease)
	if err != nil {
		t.Fatal(err)
	}
	if leaseID == id {
		t.Fatal("rest reused the UNKNOWN heal reservation")
	}
	assertHealUnknown(2)
	receive(leaseID, behavior.ActionConfirmed, map[string]any{"capability": "movement_owner", "mode": "acquire", "owner": owner,
		"result": map[string]any{"token": "rest-after-life"}})
	obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: owner, RemainingMs: 2000}
	use := step()
	item, _ := use.Output["action"].(map[string]any)
	if item["capability"] != "consume" || item["spellId"] != float64(431) {
		t.Fatal("post-life resource recovery used a separate native chooser", use.Output)
	}
	assertHealUnknown(1)
	useID, err := p.host.ReserveAction(use)
	if err != nil {
		t.Fatal(err)
	}
	receive(useID, behavior.ActionSettledUnverified, map[string]any{"capability": "consume", "requestId": item["requestId"], "reconciliationRequired": true})
	if _, err = p.host.Reload(context.Background(), withClassModules(source+"\n-- preserve uncertain item"), p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	obs.Spells["585"] = &actionsv1.EncounterSpell{Known: true, Ready: true, Available: true, MetadataKnown: true,
		Capability: "offense", FamilyId: 585, Rank: 1, MaxRange: 30, DirectDamage: 30, PowerType: 0, Cost: 10}
	addFallbackTarget(obs, fallbackNPC, fallbackSelf, 100)
	self.CombatKnown, self.InCombat = true, true
	defense := step()
	attack, _ := defense.Output["action"].(map[string]any)
	// A new attacker legitimately needs the normal measured range/LoS approach
	// before its exact cast. Either action must serve that same shared target,
	// never another drink or a native recovery wait.
	defending := attack["capability"] == "offense" || attack["capability"] == "approach_target"
	if !defending || attack["targetGuid"] != fallbackGUID(fallbackNPC) {
		t.Fatal("resource recovery suppressed defense or replayed unknown drink", defense.Output, p.host.Status())
	}
	assertHealUnknown(1)
	defenseID, err := p.host.ReserveAction(defense)
	if err != nil || defenseID == id || defenseID == useID {
		t.Fatal("fresh defense could not reserve independently of the UNKNOWN heal and prior drink", defenseID, err)
	}
	assertHealUnknown(2)
}
