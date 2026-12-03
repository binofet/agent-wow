package modrt

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

type policyMeleeWorld struct {
	policySpellWorld
	combat       atomic.Bool
	exposeNearby bool
}

const policyMeleeVisit = 1

func (w *policyMeleeWorld) Snapshot(ctx context.Context, req *worldv1.SnapshotRequest) (*worldv1.SnapshotResponse, error) {
	targetRequested := req.GetCreatureGuid() == policyWolfGUID
	if w.exposeNearby && !targetRequested {
		req = &worldv1.SnapshotRequest{CreatureGuid: policyWolfGUID}
	}
	view, err := w.policySpellWorld.Snapshot(ctx, req)
	if err != nil {
		return nil, err
	}
	view.VisitRevision, view.ObservedPackets = policyMeleeVisit, 10
	self := view.Self
	view.SelfMotionAuthority = &worldv1.OwnMotionAuthority{SelfGuid: self.Guid, VisitRevision: view.VisitRevision, TransportScope: &modv1.TransportScope{ConnectionId: "packaged-melee", SelfGuid: self.Guid, MapId: self.MapId, VisitBound: true, VisitRevision: 9, MotionRevision: 4}}
	self.ClassId, self.PowerType = 4, 3 // Rogue with energy.
	self.LevelKnown, self.Level = true, 10
	inCombat := w.combat.Load()
	if inCombat {
		self.UnitFlags = 0x80000
	}
	self.ChannelSpellKnown, self.ChannelObjectKnown = true, true
	self.CombatReachKnown, self.CombatReach = true, 1.5
	self.BaseAttackTimeKnown, self.BaseAttackTimeMs = true, 2000
	self.Mainhand = &worldv1.EquippedWeapon{
		SlotKnown: true, ItemGuid: 0x4000000000000001, Entry: fixtureDagger, MetadataKnown: true,
		DurabilityKnown: true, Durability: 20, MaxDurability: 20,
	}
	if creature := view.RequestedCreature; creature != nil {
		creature.X = 3
		creature.MaxHealth = 100
		creature.LevelKnown, creature.Level = true, 10
		creature.CombatReachKnown, creature.CombatReach = true, 1.5
		creature.DynamicFlagsKnown = true
		if inCombat {
			creature.UnitFlags = 0x80000
			creature.AttackVictimKnown, creature.AttackVictimGuid, creature.AttackAgeMs = true, self.Guid, 10
			creature.TargetKnown, creature.TargetGuid = true, self.Guid
		}
		if w.exposeNearby {
			view.NearbyCreatures = []*worldv1.CreatureState{creature}
		}
		if !targetRequested {
			view.RequestedCreature = nil
		}
	}
	return view, nil
}

func policyMeleeFixture(t *testing.T, observed bool) (*Manager, context.Context, <-chan policySpellWrite, *policyMeleeWorld) {
	t.Helper()
	binDir := os.Getenv("BUDDY_ACTIONS_PACKAGED_BIN_DIR")
	if binDir == "" {
		t.Skip("set BUDDY_ACTIONS_PACKAGED_BIN_DIR to a native buddy-actions build with the hosted melee bridge")
	}
	binaryPath, err := filepath.Abs(filepath.Join(binDir, "buddy-actions"))
	if err != nil {
		t.Fatal(err)
	}
	world := &policyMeleeWorld{exposeNearby: observed}
	runner := &policySpellRunner{binary: binaryPath, peers: make(map[string]*grpc.Server), world: world, hostOwnsEncounter: observed}
	manager := New(packagedPolicySpellRegistry(t), runner, nil)
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	writes := make(chan policySpellWrite, 16)
	var original atomic.Uint64
	if err := manager.Start(ctx, modsession.Session{
		Identity: modsession.Identity{CharacterGUID: policyMageGUID, CharacterName: "Fixture"},
		Clock:    func() uint32 { return 12345 },
		SendPacket: func(ctx context.Context, code uint32, body []byte) error {
			if code == opcode.CMSGAttackswing {
				first := modsession.MeleeStartFromContext(ctx)
				if first.TargetGUID == policyWolfGUID {
					original.Store(first.Revision)
				}
			}
			select {
			case writes <- policySpellWrite{code, bytes.Clone(body), modsession.WriteOriginFromContext(ctx)}:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
		SendScopedPacket: func(ctx context.Context, code uint32, body []byte, scope *modv1.TransportScope) error {
			first := modsession.MeleeStartFromContext(ctx)
			if first.Revision == 0 || first.Revision != original.Load() || first.TargetGUID != policyWolfGUID || code != opcode.CMSGAttackstop || len(body) != 0 || scope.GetConnectionId() != "packaged-melee" || scope.SelfGuid != policyMageGUID || !scope.VisitBound || scope.VisitRevision != 9 {
				return fmt.Errorf("wrong scoped melee packet %v %v", code, scope)
			}
			writes <- policySpellWrite{code, bytes.Clone(body), modsession.WriteOriginFromContext(ctx)}
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	deliverPolicySpellPacket(t, ctx, manager, opcode.SMSGLoginVerifyWorld, make([]byte, 20))
	book := []byte{0, 3, 0}
	for _, spell := range []uint32{6603, fixtureSap, fixtureStealth} {
		book = binary.LittleEndian.AppendUint32(book, spell)
		book = append(book, 0, 0)
	}
	deliverPolicySpellPacket(t, ctx, manager, opcode.SMSGInitialSpells, append(book, 0, 0))
	catalog, _, err := manager.observedSession()
	if err != nil {
		t.Fatal(err)
	}
	if observed {
		// The hosted encounter reads equipped weapon metadata on its own tick.
		checkPackagedWrite(t, ctx, writes, opcode.CMSGItemQuerySingle, binary.LittleEndian.AppendUint32(nil, fixtureDagger),
			modsession.WriteOrigin{SessionID: catalog.SessionID, Module: actionsModule, Writer: "module"})
		deliverPolicySpellPacket(t, ctx, manager, opcode.SMSGItemQuerySingleResponse, packagedDaggerResponse())
	}
	noPackagedWrites(t, writes)
	world.combat.Store(!observed)
	return manager, ctx, writes, world
}

func TestPackagedActionsPolicyExactMelee(t *testing.T) {
	manager, ctx, writes, _ := policyMeleeFixture(t, false)
	policy, err := manager.StartPolicy(ctx, fmt.Sprintf(`
local receipts = ""
local settled = {}
return {
  on_event = function(event)
    if event.receipt then
      receipts = receipts .. "/" .. event.receipt.outcome .. ":" .. event.receipt.action_id
      if event.receipt.outcome == "confirmed" then settled = event.receipt.payload end
    end
    return true
  end,
  decide = function(frame)
    if frame.input.capability then
      return { action = {
        capability = frame.input.capability, sessionId = frame.session_id,
        selfGuid = "%d", targetGuid = "%d", visitId = frame.input.visitId or "%d",
      } }
    end
    return { receipts = receipts, settled = settled }
  end,
  export_state = function() return {version = 1, data = {receipts = receipts, settled = settled}} end,
  import_state = function(checkpoint)
    receipts, settled = checkpoint.data.receipts, checkpoint.data.settled
    return true
  end,
}`, policyMageGUID, policyWolfGUID, policyMeleeVisit))
	if err != nil {
		t.Fatal(err)
	}

	dispatch := func(capability string, id uint64, code uint32, body []byte) {
		t.Helper()
		before := policy.vm.Status()
		_, receipt, err := policy.Step(ctx, map[string]any{"capability": capability}, nil)
		if err != nil || receipt == nil || receipt.ActionID != id || receipt.Outcome != behavior.ActionTransportAccepted {
			t.Fatalf("%s transport receipt: %+v %v", capability, receipt, err)
		}
		checkPackagedWrite(t, ctx, writes, code, body, modsession.WriteOrigin{
			SessionID: before.SessionID, Module: "buddy-actions", Writer: "lua",
			PolicyRevision: before.Revision, Generation: before.Epoch, ActionID: strconv.FormatUint(id, 10),
		})
		noPackagedWrites(t, writes)
	}
	start := func(actor, target uint64) {
		t.Helper()
		body := binary.LittleEndian.AppendUint64(nil, actor)
		deliverPolicySpellPacket(t, ctx, manager, opcode.SMSGAttackstart, binary.LittleEndian.AppendUint64(body, target))
	}
	stop := func(actor, target uint64) {
		t.Helper()
		body := append(spellFixturePackedGUID(actor), spellFixturePackedGUID(target)...)
		deliverPolicySpellPacket(t, ctx, manager, opcode.SMSGAttackstop, binary.LittleEndian.AppendUint32(body, 0))
	}
	attackState := func(active bool, target uint64) {
		t.Helper()
		raw, err := manager.InvokeJSON(ctx, "buddy-actions.status", nil)
		if err != nil {
			t.Fatal(err)
		}
		state := &actionsv1.State{}
		if err := protojson.Unmarshal(raw, state); err != nil {
			t.Fatal(err)
		}
		if state.GetAutoAttacking() != active || state.GetAutoAttackTargetGuid() != target || state.GetMoving() || state.GetCastPending() {
			t.Fatalf("unexpected Actions melee state: %v", state)
		}
	}
	settledBinding := func(capability, phase string) {
		t.Helper()
		view, receipt, err := policy.Step(ctx, nil, nil)
		settled, _ := view["settled"].(map[string]any)
		if err != nil || receipt != nil || settled["capability"] != capability || settled["phase"] != phase ||
			settled["self_guid"] != fmt.Sprint(policyMageGUID) || settled["target_guid"] != fmt.Sprint(policyWolfGUID) ||
			settled["visit_id"] != fmt.Sprint(policyMeleeVisit) || settled["transport_written"] != true || settled["effect_observed"] != true {
			t.Fatalf("unexpected Lua melee confirmation: %+v %+v %v", view, receipt, err)
		}
	}
	_, rejected, err := policy.Step(ctx, map[string]any{"capability": "melee_start", "visitId": "2"}, nil)
	if err != nil || rejected == nil || rejected.ActionID != 1 || rejected.Outcome != behavior.ActionNotDispatched {
		t.Fatalf("different visit was not definitely rejected: %+v %v", rejected, err)
	}
	noPackagedWrites(t, writes)

	// Vary the entry portion while retaining the low creature ID. Matching the
	// low GUID alone must never confirm either operation.
	const otherTarget = policyWolfGUID ^ (1 << 24)
	dispatch("melee_start", 2, opcode.CMSGAttackswing, binary.LittleEndian.AppendUint64(nil, policyWolfGUID))
	const starting = "/not_dispatched:1/transport_accepted:2"
	checkHostileReceipt(t, ctx, policy, starting, 1)
	start(policyMageGUID+1, policyWolfGUID)
	checkHostileReceipt(t, ctx, policy, starting, 1)
	start(policyMageGUID, otherTarget)
	checkHostileReceipt(t, ctx, policy, starting, 1)
	start(policyMageGUID, policyWolfGUID)
	const started = starting + "/confirmed:2"
	checkHostileReceipt(t, ctx, policy, started, 0)
	settledBinding("melee_start", "confirmed_attack_start")
	attackState(true, policyWolfGUID)

	dispatch("melee_stop", 3, opcode.CMSGAttackstop, nil)
	const stopping = started + "/transport_accepted:3"
	checkHostileReceipt(t, ctx, policy, stopping, 1)
	stop(policyMageGUID+1, policyWolfGUID)
	checkHostileReceipt(t, ctx, policy, stopping, 1)
	stop(policyMageGUID, otherTarget)
	checkHostileReceipt(t, ctx, policy, stopping, 1)
	stop(policyMageGUID, policyWolfGUID)
	checkHostileReceipt(t, ctx, policy, stopping+"/confirmed:3", 0)
	settledBinding("melee_stop", "confirmed_attack_stop")
	attackState(false, 0)
	noPackagedWrites(t, writes)
}

func TestPackagedCurrentMeleeRequestWithdrawal(t *testing.T) {
	manager, ctx, writes, world := policyMeleeFixture(t, true)
	p, err := manager.StartPolicy(ctx, fmt.Sprintf(`
return {
 on_event=function() return true end,
 decide=function(f)
    local i=f.input
    local out={encounterOwnership={visitId="1",observationSequence=i.observationSequence}}
    if i.cap then out.action={capability=i.cap,sessionId=f.session_id,selfGuid="%d",targetGuid="%d",visitId="1",expectedStartRevision=i.revision} end
    return out
 end,
 export_state=function()return {version=1,data={}}end,
 import_state=function()return true end
}`, policyMageGUID, policyWolfGUID))
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	step := func(capability, revision string) *behavior.ActionReceipt {
		t.Helper()
		sid := p.vm.Status().SessionID
		view, err := manager.readPolicyObservation(ctx, sid, encounterObservationMethod)
		if err != nil {
			t.Fatal(err)
		}
		n, err := p.Enqueue(behavior.Event{Kind: "encounter_observation", Value: view})
		if err != nil {
			t.Fatal(err)
		}
		seq := strconv.FormatUint(n, 10)
		input := map[string]any{"observationSequence": seq}
		if capability != "" {
			input["cap"] = capability
		}
		if revision != "" {
			input["revision"] = revision
		}
		observed := context.WithValue(ctx, policyEncounterVisitKey{}, policyEncounterObservation{visit: policyMeleeVisit, sequence: seq})
		_, r, err := p.Step(observed, input, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	current := func() *actionsv1.State {
		t.Helper()
		raw, err := manager.InvokeJSON(ctx, "buddy-actions.status", nil)
		if err != nil {
			t.Fatal(err)
		}
		var s actionsv1.State
		if err = protojson.Unmarshal(raw, &s); err != nil {
			t.Fatal(err)
		}
		return &s
	}
	world.combat.Store(true)
	first := step("melee_start", "")
	if first == nil || first.Outcome != behavior.ActionTransportAccepted {
		t.Fatal(first)
	}
	checkPackagedWrite(t, ctx, writes, opcode.CMSGAttackswing, binary.LittleEndian.AppendUint64(nil, policyWolfGUID), modsession.WriteOrigin{SessionID: p.vm.Status().SessionID, Module: "buddy-actions", Writer: "lua", PolicyRevision: p.vm.Status().Revision, Generation: p.vm.Status().Epoch, ActionID: strconv.FormatUint(first.ActionID, 10)})
	world.combat.Store(false)
	var old *actionsv1.MeleeOperation
	limit := time.Now().Add(7 * time.Second)
	for time.Now().Before(limit) {
		step("", "")
		old = current().GetLastMeleeOperation()
		if old.GetPhase() == "outcome_unconfirmed_no_retry" {
			break
		}
		time.Sleep(60 * time.Millisecond)
	}
	if old.GetOperationRevision() == 0 || !old.GetTransportWritten() || old.GetPhase() != "outcome_unconfirmed_no_retry" {
		t.Fatal("missing original receipt", old)
	}
	// An unrelated incoming frame delivers the terminal old operation trailer.
	deliverPolicySpellPacket(t, ctx, manager, opcode.SMSGAttackstart, binary.LittleEndian.AppendUint64(binary.LittleEndian.AppendUint64(nil, policyWolfGUID), policyMageGUID))
	step("", "")
	if prior, err := p.vm.State(ctx); err != nil || len(prior.Pending) != 0 {
		t.Fatal("original terminal START receipt still pending", prior.Pending, err)
	}
	revision := strconv.FormatUint(old.OperationRevision, 10)
	rec := step("melee_stop", revision)
	if rec == nil || rec.Outcome != behavior.ActionSettledUnverified || rec.Payload["phase"] != "client_withdrawal_written" || rec.Payload["expected_start_revision"] != revision || rec.Payload["transport_written"] != true || rec.Payload["effect_observed"] != false {
		t.Fatal("withdrawal receipt", rec)
	}
	checkPackagedWrite(t, ctx, writes, opcode.CMSGAttackstop, nil, modsession.WriteOrigin{SessionID: p.vm.Status().SessionID, Module: "buddy-actions", Writer: "lua", PolicyRevision: p.vm.Status().Revision, Generation: p.vm.Status().Epoch, ActionID: strconv.FormatUint(rec.ActionID, 10)})
	noPackagedWrites(t, writes)
	step("", "") // Consume the queued withdrawal receipt in the next normal evaluation.
	end := current()
	if !proto.Equal(end.LastMeleeOperation, old) || !proto.Equal(end.GetLastMeleeWithdrawal().GetStart(), old) || end.LastMeleeWithdrawal.ServerStopObserved || end.AutoAttackRequested || p.vm.Status().Pending != 0 {
		t.Fatal("withdrawal altered original evidence or stayed pending", end, p.vm.Status())
	}
}
