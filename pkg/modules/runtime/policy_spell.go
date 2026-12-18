package modrt

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"maps"
	"math"
	"strconv"
	"sync"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	inventoryv1 "github.com/agent-wow/agent-wow/modules/buddy-inventory/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"github.com/agent-wow/agent-wow/pkg/modules/discovery"
	"github.com/agent-wow/agent-wow/pkg/modules/session"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"
)

const actionsModule = "buddy-actions"

type policySpellRegistry struct {
	mu      sync.Mutex
	active  map[string]*policySpell
	pending []*behavior.ActionReceipt
	// Movement dispatches that returned UNKNOWN, awaiting observed evidence
	// that the body's motion settled (movement_settlement.go).
	unsettled map[string]*unsettledMovement
}

type policySpell struct {
	vm              *behavior.Session
	capability      string
	spell           uint32
	target          uint64
	castTarget      uint64 // Resurrection may target the observed corpse owned by target.
	encounterVisit  uint64
	auraSlot        uint32
	auraSpell       uint32
	auraRevision    uint64
	controlItem     uint64
	controlSlot     uint32
	melee           *policyMelee
	movement        *policyMovement
	recovery        *policyRecovery
	consumable      *policyConsumable
	corpse          *policyCorpse
	gather          *policyGather
	instanceEntry   *policyInstanceEntry
	summoning       *policySummoning
	partySignal     *policyPartySignal
	petAction       *policyPetAction
	flightpath      *actionsv1.FlightpathQueryRequest
	genericRequest  *actionsv1.CastSpellRequest
	cancelRequest   *actionsv1.CancelSpellRequest
	dismount        *actionsv1.DismountGroundRequest
	roll            *policyRoll
	token           string
	origin          modsession.WriteOrigin
	admitted        bool
	attempted       bool
	written         bool
	transport       *behavior.ActionReceipt
	effect          *behavior.ActionReceipt
	unknownReported bool // a nonterminal uncertainty receipt was already queued
}

func (p *SessionPolicy) resolveKnownSpell(action map[string]any) (PolicyDispatch, error) {
	capability, _ := action["capability"].(string)
	switch capability {
	case "owned_item_observation", "use_item_on_object", "item_on_object_receipt":
		return p.resolveOwnedItemObject(action, capability)
	case "query_creature_template":
		return p.resolveCreatureTemplateQuery(action)
	case SelfRelogCapability:
		return p.resolveSelfRelog(action)
	case "water_gift", "water_gift_status":
		return p.resolveWaterGift(action, capability)
	case "set_raid_mark", "send_party_message":
		return p.resolvePartySignal(action, capability)
	case "pet_action":
		return p.resolvePetAction(action)
	case "select_target", "use_summoning_object", "respond_to_summon":
		return p.resolveSummoning(action, capability)
	case "area_trigger_reference", "area_trigger_observation", "notify_area_trigger", "instance_entry_status", "plan_route_leg", "ground_layers", "walkable_points", "nearest_walkable", "line_of_sight", "travel_to", "query_flightpath":
		return p.resolveInstanceEntry(action, capability)
	}
	if capability == "cast_spell" || capability == "cancel_spell" || capability == "dismount_ground" {
		return p.resolveGenericSpell(action, capability == "cancel_spell")
	}
	if capability == "release_interaction" {
		return p.resolveInteractionRelease(action)
	}
	if capability == "acquire_idle_interaction" {
		return p.resolveIdleInteraction(action)
	}
	if capability == "loot_resume_source" {
		return p.resolveLootCapacityResume(action)
	}
	if capability == "loot_gather" {
		return p.resolveGatherLoot(action)
	}
	if capability == "release_spirit" || capability == "query_corpse" || capability == "approach_corpse" || capability == "enter_corpse_instance" || capability == "stop_corpse" || capability == "reclaim_corpse" || capability == "accept_resurrection" {
		return p.resolveDeathAction(action, capability)
	}
	if capability == "loot_open" || capability == "loot_close" || capability == "loot_money" || capability == "loot_slot" {
		return p.resolveCorpseLoot(action, capability)
	}
	if capability == "select_ammo" {
		return p.resolveAmmoSelection(action)
	}
	if capability == "equip_gear" {
		return p.resolveGearEquip(action)
	}
	if capability == "equip_bag" {
		return p.resolveOwnedEquipment(action, capability)
	}
	if capability == "loot_roll" {
		return p.resolveRoll(action)
	}
	if capability == "consume" {
		return p.resolveConsumable(action)
	}
	if capability == "apply_item_enhancement" {
		return p.resolveItemEnhancement(action)
	}
	if capability == "movement_owner" {
		return p.resolveMovementOwner(action)
	}
	if capability == "movement_points_step" {
		return p.resolveMovementPointsStep(action)
	}
	if capability == "move_body" {
		return p.resolveBodyMovement(action)
	}
	if capability == "approach_target" || capability == "stop_movement" {
		return p.resolveMovement(action, capability)
	}
	if capability == "melee_start" || capability == "melee_stop" {
		return p.resolveMelee(action, capability)
	}
	sessionID, _ := action["sessionId"].(string)
	self, _ := action["selfGuid"].(string)
	target, _ := action["targetGuid"].(string)
	if target == "" && (capability == "cast_self" || capability == "fear_break" || capability == "create_item") {
		target = self // The typed RPC itself specifies a self button.
	}
	spell, _ := action["spellId"].(float64)
	targetGUID, err := strconv.ParseUint(target, 10, 64)
	if sessionID != p.vm.Status().SessionID || self != p.body || targetGUID == 0 || err != nil ||
		target != strconv.FormatUint(targetGUID, 10) || !(spell >= 1 && spell <= math.MaxUint32 && spell == math.Trunc(spell)) {
		return PolicyDispatch{}, status.Error(codes.InvalidArgument, "current session, current body, exact target GUID and exact spell ID required")
	}

	method := capability
	switch capability {
	case "polymorph", "sap":
	case "buff":
		method = "cast_buff"
	case "heal":
		method = "cast_heal"
	case "offense":
		method = "cast_offense"
	case "resurrect":
		method = "resurrect_once"
	case "interrupt":
		method = "interrupt_cast"
	case "cleanse":
		method = "cast_cleanse"
	case "fear_break":
		method = "break_control"
		if target != self {
			return PolicyDispatch{}, status.Error(codes.InvalidArgument, "control break target must be current body")
		}
	case "cast_self", "create_item":
		if target != self {
			return PolicyDispatch{}, status.Error(codes.InvalidArgument, "self cast target must be the current body")
		}
	default:
		return PolicyDispatch{}, status.Error(codes.InvalidArgument, "unsupported policy spell capability")
	}
	values := map[protoreflect.Name]protoreflect.Value{
		"session_id": protoreflect.ValueOfString(sessionID),
		"spell_id":   protoreflect.ValueOfUint32(uint32(spell)),
	}
	if capability != "cast_self" && capability != "fear_break" && capability != "create_item" {
		values["target_guid"] = protoreflect.ValueOfUint64(targetGUID)
	}
	if capability != "polymorph" && capability != "sap" {
		selfGUID, _ := strconv.ParseUint(self, 10, 64)
		values["self_guid"] = protoreflect.ValueOfUint64(selfGUID)
	}
	op := &policySpell{vm: p.vm, capability: capability, spell: uint32(spell), target: targetGUID}
	if text, ok := action["visitId"].(string); ok {
		op.encounterVisit, _ = strconv.ParseUint(text, 10, 64)
	}
	if capability == "resurrect" {
		op.castTarget = targetGUID
		if raw, supplied := action["castTargetGuid"]; supplied {
			text, ok := raw.(string)
			value, err := strconv.ParseUint(text, 10, 64)
			if !ok || err != nil || value == 0 || text != strconv.FormatUint(value, 10) || value != targetGUID && value>>48 != 0xf101 {
				return PolicyDispatch{}, status.Error(codes.InvalidArgument, "observed patient or owned corpse cast target required")
			}
			op.castTarget = value
			values["cast_target_guid"] = protoreflect.ValueOfUint64(value)
		}
	}
	if capability == "interrupt" {
		text, _ := action["castRevision"].(string)
		value, err := strconv.ParseUint(text, 10, 64)
		if err == nil && value != 0 && text == strconv.FormatUint(value, 10) {
			values["cast_revision"] = protoreflect.ValueOfUint64(value)
		}
	}
	if capability == "cleanse" || capability == "fear_break" {
		slot, slotOK := action["auraSlot"].(float64)
		aura, auraOK := action["auraSpellId"].(float64)
		text, _ := action["auraRevision"].(string)
		revision, err := strconv.ParseUint(text, 10, 64)
		if !slotOK || math.IsNaN(slot) || slot < 0 || slot >= 255 || slot != math.Trunc(slot) ||
			!auraOK || math.IsNaN(aura) || aura < 1 || aura > math.MaxUint32 || aura != math.Trunc(aura) ||
			err != nil || revision == 0 || text != strconv.FormatUint(revision, 10) {
			// No complete aura observation: still press the button, without
			// claiming an exact aura baseline for its later effect receipt.
			slot, aura, revision = 0, 0, 0
		}
		op.auraSlot, op.auraSpell, op.auraRevision = uint32(slot), uint32(aura), revision
		values["aura_slot"] = protoreflect.ValueOfUint32(op.auraSlot)
		values["aura_spell_id"] = protoreflect.ValueOfUint32(op.auraSpell)
		values["aura_revision"] = protoreflect.ValueOfUint64(revision)
	}
	if capability == "fear_break" {
		if raw, ok := action["itemGuid"]; ok {
			text, isString := raw.(string)
			value, err := strconv.ParseUint(text, 10, 64)
			slot, slotOK := action["itemSlot"].(float64)
			if !isString || err != nil || value == 0 || text != strconv.FormatUint(value, 10) || !slotOK || !(slot >= 0 && slot <= math.MaxUint8 && slot == math.Trunc(slot)) {
				return PolicyDispatch{}, status.Error(codes.InvalidArgument, "exact item GUID and byte-sized slot required")
			}
			op.controlItem, op.controlSlot = value, uint32(slot)
			values["item_guid"] = protoreflect.ValueOfUint64(value)
			values["item_slot"] = protoreflect.ValueOfUint32(uint32(slot))
		}
	}
	return p.preparePolicyDispatch(method, values, op)
}

func (p *SessionPolicy) preparePolicyDispatch(method string, values map[protoreflect.Name]protoreflect.Value, op *policySpell) (PolicyDispatch, error) {
	module := op.moduleName()
	inst, md, err := p.manager.lookup(module, method, true)
	if err != nil {
		return PolicyDispatch{}, err
	}
	req := dynamicpb.NewMessage(md.Descriptor().Input())
	for name, value := range values {
		field := req.Descriptor().Fields().ByName(name)
		if method == "approach_target" && name == "clearance_target_guids" && field != nil && field.IsList() && !field.IsMap() && field.Kind() == protoreflect.Uint64Kind {
			list, ok := value.Interface().(protoreflect.List)
			if !ok {
				return PolicyDispatch{}, status.Error(codes.FailedPrecondition, "incompatible clearance list")
			}
			target := req.Mutable(field).List()
			for i := 0; i < list.Len(); i++ {
				target.Append(protoreflect.ValueOfUint64(list.Get(i).Uint()))
			}
			continue
		}
		if field == nil || field.IsList() || field.IsMap() || !fieldMatchesValue(field.Kind(), value) {
			return PolicyDispatch{}, status.Error(codes.FailedPrecondition, "incompatible policy action request descriptor")
		}
		req.Set(field, value)
	}
	if md.Descriptor().Output().FullName() != op.resultMessage().ProtoReflect().Descriptor().FullName() {
		return PolicyDispatch{}, status.Error(codes.FailedPrecondition, "incompatible policy action result descriptor")
	}
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return PolicyDispatch{}, err
	}
	op.token = hex.EncodeToString(nonce[:])
	return PolicyDispatch{
		Module: module,
		spell:  op,
		Send: func(ctx context.Context) (behavior.ActionOutcome, map[string]any) {
			if op.recovery != nil {
				return p.manager.invokePolicyRecovery(ctx, inst, md, req, op)
			}
			if op.movement != nil {
				return p.manager.invokePolicyMovement(ctx, inst, md, req, op)
			}
			return p.manager.invokePolicySpell(ctx, inst, md, req, op)
		},
	}, nil
}

func (op *policySpell) moduleName() string {
	if op.roll != nil {
		return inventoryModule
	}
	return actionsModule
}

func (op *policySpell) resultMessage() proto.Message {
	if op.roll != nil {
		return &inventoryv1.RollState{}
	}
	return &actionsv1.State{}
}

func fieldMatchesValue(kind protoreflect.Kind, value protoreflect.Value) bool {
	switch value.Interface().(type) {
	case string:
		return kind == protoreflect.StringKind
	case uint32:
		return kind == protoreflect.Uint32Kind
	case uint64:
		return kind == protoreflect.Uint64Kind
	case bool:
		return kind == protoreflect.BoolKind
	case float32:
		return kind == protoreflect.FloatKind
	case protoreflect.Message:
		return kind == protoreflect.MessageKind
	default:
		return false
	}
}

func (m *Manager) invokePolicySpell(ctx context.Context, inst *instance, md moddisc.Method, req proto.Message, op *policySpell) (behavior.ActionOutcome, map[string]any) {
	origin := modsession.WriteOriginFromContext(ctx)
	module := op.moduleName()
	if origin.Writer != "lua" || origin.Module != module || origin.ActionID == "" {
		return behavior.ActionNotDispatched, op.payload("missing_action_origin", false, false, false)
	}
	bridge := modcb.PolicySpellService
	if op.capability == "resurrect" || op.capability == "interrupt" || op.capability == "cleanse" || op.capability == "buff" || op.capability == "fear_break" {
		bridge = modcb.PolicySupportSpellService
	}
	switch {
	case op.roll != nil:
		bridge = modcb.PolicyRollService
	case op.melee != nil:
		bridge = modcb.PolicyMeleeService
	case op.capability == "offense" || op.capability == "sap":
		bridge = modcb.PolicyHostileSpellService
	}
	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	ready, err := grpc_health_v1.NewHealthClient(inst.conn).Check(probeCtx, &grpc_health_v1.HealthCheckRequest{Service: bridge})
	cancel()
	if err != nil || ready.GetStatus() != grpc_health_v1.HealthCheckResponse_SERVING {
		return behavior.ActionNotDispatched, policyDispatchError(op.payload("policy_spell_bridge_unavailable", false, false, false), err)
	}
	spells := &m.policySpells
	spells.mu.Lock()
	op.origin, op.admitted = origin, true
	if spells.active == nil {
		spells.active = make(map[string]*policySpell)
	}
	spells.active[op.token] = op
	spells.mu.Unlock()

	result := op.resultMessage()
	call := modcb.WithPolicySpell(ctx, op.token)
	if op.encounterVisit != 0 {
		call = modcb.WithPolicyEncounterAccess(call, inst.launch.Environment[modcb.PolicyEncounterKeyEnv], op.encounterVisit)
	}
	err = m.invoke(call, publicCall, "lua", module, inst, md, req, result)
	spells.mu.Lock()
	defer spells.mu.Unlock()
	op.admitted = false
	if op.roll != nil && !op.attempted && err == nil {
		if outcome, payload := op.undispatchedRollResult(result); outcome != "" {
			return outcome, payload
		}
	}
	if state, ok := result.(*actionsv1.State); ok {
		op.observeApproachResult(req, state)
		if op.withdrawingMelee() && op.written {
			w := state.GetLastMeleeWithdrawal()
			start := w.GetStart()
			if err == nil && w.GetStopWritten() && !w.GetStopTransportUnknown() && start.GetTransportWritten() && start.GetEnabled() &&
				start.GetOperationRevision() == op.melee.startRevision && start.GetSelfGuid() == op.melee.self &&
				start.GetTargetGuid() == op.target && start.GetVisitId() == op.melee.visit {
				return behavior.ActionSettledUnverified, op.meleePayload("client_withdrawal_written", true, false)
			}
			return behavior.ActionUnknown, op.meleePayload("withdrawal_receipt_unbound", true, false)
		}
		if op.recovery != nil && state.Recovery != nil {
			op.recovery.phase = state.Recovery.Phase
		}
		if op.movement != nil && op.movement.body && state.BodyMovement != nil &&
			state.BodyMovement.SequenceId == op.movement.sequence && state.BodyMovement.VisitId == op.encounterVisit {
			op.movement.phase = state.BodyMovement.Phase
			op.movement.detail = state.BodyMovement.Detail
		}
		if op.movement != nil && (op.movement.surface != nil || op.movement.idleBound || op.movement.landing || op.capability == "movement_points_step") {
			op.movement.unknown = op.movement.unknown || state.MotionUnconfirmed || (op.movement.surface != nil || op.movement.landing || op.capability == "movement_points_step") && err != nil && (op.attempted || op.written)
		}
		if err == nil && op.capability == "release_interaction" && state.InteractionOwner == "" {
			// The exact lease is released. A STOP write/returned metadata is not a
			// server movement effect, and has no future spell-effect receipt.
			return behavior.ActionSettledUnverified, op.payload("interaction_released", op.written, false, false)
		}
		if op.cancelRequest != nil && err == nil && state.GetLastSpellOperation().GetOperationRevision() == op.cancelRequest.ExpectedOperationRevision && state.GetLastSpellOperation().GetCancelAttempted() && !op.attempted {
			return behavior.ActionSettledUnverified, op.payload("cancel_already_attempted_no_replay", false, false, false)
		}
		if op.dismount != nil && op.written {
			// An ordinary cancel has no direct server reply. The native observer
			// retains the exact mount through the independent aura/flag readback.
			return behavior.ActionSettledUnverified, op.payload("dismount_written_waiting_for_state", true, false, false)
		}
		if op.cancelRequest != nil && op.attempted {
			// Cancellation transport never completes the original cast/channel.
			if !op.written {
				return behavior.ActionUnknown, policyDispatchError(op.payload("cancel_transport_unconfirmed_no_retry", false, false, false), err)
			}
			return behavior.ActionSettledUnverified, policyDispatchError(op.payload("cancel_transport_unverified", op.written, false, false), err)
		}
		if err == nil {
			if op.approachRefusedBeforeWrite() {
				return behavior.ActionNotDispatched, op.payload(op.movement.phase, false, false, false)
			}
			if op.approachReadyStationaryWithoutWrite() {
				return behavior.ActionSettledUnverified, op.payload("approach_ready_no_write", false, false, false)
			}
			if op.approachCheckpointWithoutWrite() {
				return behavior.ActionSettledUnverified, op.payload("movement_checkpoint_pending", false, false, false)
			}
			if reason, known := op.movementPointsNoDispatch(md, state); known {
				return behavior.ActionNotDispatched, op.payload(reason, false, false, false)
			}
		}
	}
	switch {
	case op.written:
		return behavior.ActionTransportAccepted, policyDispatchError(op.payload("transport_written", true, false, false), err)
	case op.attempted:
		return behavior.ActionUnknown, policyDispatchError(op.payload("transport_unconfirmed_no_retry", false, false, false), err)
	}
	if err == nil && op.movement != nil && op.movement.body && (op.movement.phase == "local_physics_refused" || op.movement.phase == "body_scope_not_dispatched" || op.movement.phase == "witness_pose_refused") {
		// The binding measured and refused the input before any packet write.
		// This is a known non-dispatch, not an ambiguous transport outcome.
		return behavior.ActionNotDispatched, op.payload(op.movement.phase, false, false, false)
	}
	switch status.Code(err) {
	case codes.InvalidArgument, codes.FailedPrecondition, codes.NotFound, codes.PermissionDenied:
		return behavior.ActionNotDispatched, policyDispatchError(op.payload("admission_rejected", false, false, false), err)
	}
	return behavior.ActionUnknown, policyDispatchError(op.payload("dispatch_unconfirmed_no_retry", false, false, false), err)
}

// Preserve the actual RPC status separately from the compatible policy phase.
// A transport return or an admission error is never a server game effect.
func policyDispatchError(payload map[string]any, err error) map[string]any {
	if err != nil {
		rpc := status.Convert(err)
		payload["grpc_status"], payload["grpc_message"] = rpc.Code().String(), rpc.Message()
	}
	return payload
}

func (m *Manager) writePolicySpell(ctx context.Context, token, sessionID, module string, code uint32, payload []byte) error {
	if handled, err := m.writePolicyReadQuery(ctx, token, sessionID, module, code, payload); handled {
		return err
	}
	spells := &m.policySpells
	spells.mu.Lock()
	op := spells.active[token]
	if op == nil || !op.admitted || op.withdrawingMelee() || op.instanceEntry != nil || op.movement != nil && (op.movement.idleBound || op.movement.landing || op.movement.unknown) || op.attempted && op.movement == nil || op.origin.SessionID != sessionID ||
		op.origin.Module != module || !op.matchesActionPacket(code, payload) {
		spells.mu.Unlock()
		return modcb.PacketNotDispatchedError("invalid policy spell callback")
	}
	op.attempted = true
	origin := op.origin
	if op.melee != nil && !op.melee.stop {
		revision := modcb.IncomingMeleeStartRevision(ctx)
		op.melee.operationRevision = revision
		ctx = modsession.WithMeleeStart(ctx, modsession.MeleeStart{Revision: revision, TargetGUID: op.target})
	}
	if op.movement != nil && module == actionsModule && op.matchesMovementPacket(code, payload) {
		origin.MovementAttempt = modcb.IncomingMovementAttempt(ctx)
	}
	spells.mu.Unlock()

	err := m.session.SendPacket(modsession.WithWriteOrigin(ctx, origin), code, payload)
	spells.mu.Lock()
	if op.capability == "approach_target" && op.movement != nil {
		if err != nil {
			op.movement.detail = err.Error()
			op.movement.unknown = op.movement.unknown || !modcb.PacketWasNotDispatched(err)
		}
		if modcb.PacketWasNotDispatched(err) && !op.written && !op.movement.unknown {
			op.attempted = false
		}
	}
	if (op.genericRequest != nil || op.cancelRequest != nil || op.gather != nil) && modcb.PacketWasNotDispatched(err) {
		op.attempted = false
	}
	op.written = op.written || err == nil
	spells.mu.Unlock()
	return err
}

func (op *policySpell) matchesActionPacket(code uint32, payload []byte) bool {
	if op.instanceEntry != nil {
		return op.matchesInstanceEntryPacket(code, payload)
	}
	if op.gather != nil {
		return op.matchesGatherPacket(code, payload)
	}
	if op.capability == "acquire_idle_interaction" {
		return false // Custody metadata cannot authorize any physical packet.
	}
	if op.dismount != nil {
		return code == opcode.CMSGCancelMountAura && len(payload) == 0
	}
	if op.genericRequest != nil || op.cancelRequest != nil {
		return op.matchesGenericPacket(code, payload)
	}
	if op.capability == "fear_break" && op.controlItem != 0 {
		if code != opcode.CMSGUseItem || len(payload) != 24 || payload[0] != 255 || uint32(payload[1]) != op.controlSlot ||
			binary.LittleEndian.Uint32(payload[3:]) != op.spell || binary.LittleEndian.Uint64(payload[7:]) != op.controlItem {
			return false
		}
		for _, b := range payload[15:] {
			if b != 0 {
				return false
			}
		}
		return true
	}

	if op.recovery != nil {
		return op.matchesRecoveryPacket(code, payload)
	}
	if op.corpse != nil {
		if op.corpse.money {
			return code == opcode.CMSGLootMoney && len(payload) == 0
		}
		if op.corpse.slot != nil {
			return code == opcode.CMSGAutostoreLootItem && len(payload) == 1 && payload[0] == *op.corpse.slot
		}
		want := uint32(opcode.CMSGLoot)
		if op.corpse.close {
			want = opcode.CMSGLootRelease
		}
		return code == want && len(payload) == 8 && binary.LittleEndian.Uint64(payload) == op.target
	}
	if op.roll != nil {
		return op.matchesRollPacket(code, payload)
	}
	if op.consumable != nil {
		return op.matchesConsumablePacket(code, payload)
	}
	if op.movement != nil {
		return op.matchesMovementPacket(code, payload)
	}
	if op.melee != nil {
		if op.melee.stop {
			return code == opcode.CMSGAttackstop && len(payload) == 0
		}
		return code == opcode.CMSGAttackswing && len(payload) == 8 && binary.LittleEndian.Uint64(payload) == op.target
	}
	return code == opcode.CMSGCastSpell && op.matchesPacket(payload)
}

func (op *policySpell) matchesPacket(body []byte) bool {
	if len(body) < 10 || binary.LittleEndian.Uint32(body[1:]) != op.spell || body[5] != 0 {
		return false
	}
	mask := binary.LittleEndian.Uint32(body[6:])
	if (op.capability == "cast_self" || op.capability == "fear_break") && mask == 0 && len(body) == 10 {
		return true
	}
	target := op.target
	if op.castTarget != 0 {
		target = op.castTarget
	}
	wantMask := uint32(2)
	if op.capability == "resurrect" && target>>48 == 0xf101 {
		wantMask = 0x8000
	}
	if mask != wantMask || len(body) < 11 {
		return false
	}
	body = body[10:]
	var guid uint64
	n := 1
	for i := range 8 {
		if body[0]&(1<<i) != 0 {
			if n == len(body) {
				return false
			}
			guid |= uint64(body[n]) << (8 * i)
			n++
		}
	}
	return guid == target && n == len(body)
}

func (op *policySpell) payload(phase string, written, castGo, observed bool) map[string]any {
	if op.roll != nil {
		return op.rollPayload(phase, written, observed)
	}
	if op.recovery != nil {
		return op.recoveryPayload(phase, written)
	}
	if op.movement != nil {
		return op.movementPayload(phase, written)
	}
	if op.melee != nil {
		return op.meleePayload(phase, written, observed)
	}
	out := map[string]any{
		"capability": op.capability, "spell_id": op.spell,
		"target_guid": strconv.FormatUint(op.target, 10), "phase": phase,
		"transport_written": written, "server_cast_go": castGo, "effect_observed": observed,
	}
	if op.capability == "cleanse" || op.capability == "fear_break" {
		out["aura_slot"], out["aura_spell_id"] = op.auraSlot, op.auraSpell
		out["aura_revision"] = strconv.FormatUint(op.auraRevision, 10)
	}
	if op.capability == "fear_break" && op.controlItem != 0 {
		out["item_guid"] = strconv.FormatUint(op.controlItem, 10)
		out["item_slot"] = op.controlSlot
	}
	return out
}

func (p *SessionPolicy) recordSpellTransport(op *policySpell, receipt *behavior.ActionReceipt) error {
	spells := &p.manager.policySpells
	spells.mu.Lock()
	defer spells.mu.Unlock()
	owned := *receipt
	owned.Payload = maps.Clone(receipt.Payload)
	op.transport = &owned
	if receipt.Outcome == behavior.ActionUnknown {
		op.unknownReported = true
	}
	spells.pending = append(spells.pending, &owned)
	if op.effect != nil && !(receipt.Outcome == behavior.ActionUnknown && op.effect.Outcome == behavior.ActionUnknown) {
		spells.pending = append(spells.pending, op.effect)
	}
	if op.effect != nil && op.effect.Outcome == behavior.ActionUnknown {
		op.unknownReported = true
		op.effect = nil // A later exact server fact still owns this same token.
	}
	if op.effect != nil || !op.attempted || op.cancelRequest != nil && receipt.Outcome != behavior.ActionUnknown || op.withdrawingMelee() || op.dismount != nil && op.written {
		delete(spells.active, op.token)
	}
	return spells.flush(p.vm)
}

func (m *Manager) recordSpellEffect(module string, trailer metadata.MD) {
	if module == inventoryModule {
		if token, body, ok := modcb.PolicyRollEffect(trailer); ok {
			m.recordPolicyEffect(module, token, body, false)
		}
		return
	}
	if module != actionsModule {
		return
	}
	for _, effect := range modcb.PolicySpellEffects(trailer) {
		m.recordPolicyEffect(module, effect.Token, effect.Operation, false)
	}
	if token, body, ok := modcb.PolicyMeleeEffect(trailer); ok {
		m.recordPolicyEffect(module, token, body, true)
	}
}

func (m *Manager) recordPolicyEffect(module, token string, body []byte, melee bool) {
	spells := &m.policySpells
	spells.mu.Lock()
	defer spells.mu.Unlock()
	op := spells.active[token]
	if op == nil || op.moduleName() != module || !op.attempted || op.effect != nil && op.effect.Outcome != behavior.ActionUnknown || (op.melee != nil) != melee {
		return
	}
	outcome, payload, err := op.decodeEffect(body)
	if err != nil {
		m.logger.Warn("invalid native policy action receipt", "error", err)
		return
	}
	if outcome == "" {
		return
	}
	if outcome == behavior.ActionUnknown && op.unknownReported {
		return
	}
	id, _ := strconv.ParseUint(op.origin.ActionID, 10, 64)
	op.effect = &behavior.ActionReceipt{
		SessionID: op.origin.SessionID, ActionID: id, Outcome: outcome,
		Payload: payload,
	}
	if op.transport != nil {
		if outcome != behavior.ActionUnknown {
			delete(spells.active, token)
		}
		spells.pending = append(spells.pending, op.effect)
		if outcome == behavior.ActionUnknown {
			op.unknownReported = true
			op.effect = nil
		}
		// Enqueue does not call Lua. Leave a blocked receipt for the next
		// policy boundary rather than replaying the packet or the cast.
		if err := spells.flush(op.vm); err != nil && !errors.Is(err, behavior.ErrEventBackpressure) {
			m.logger.Warn("could not enqueue native spell receipt", "error", err)
		}
	}
}

func (op *policySpell) decodeEffect(body []byte) (behavior.ActionOutcome, map[string]any, error) {
	if op.roll != nil {
		return op.decodeRollEffect(body)
	}
	if op.melee != nil {
		return op.decodeMeleeEffect(body)
	}
	var native actionsv1.SpellOperation
	if err := proto.Unmarshal(body, &native); err != nil {
		return "", nil, err
	}
	target := op.target
	if op.castTarget != 0 {
		target = op.castTarget
	}
	implicitSelf := (op.capability == "cast_self" || op.capability == "fear_break") && native.TargetGuid == 0
	if native.SpellId != op.spell || native.TargetGuid != target && !implicitSelf || native.Capability != op.capability {
		return "", nil, nil
	}
	if op.dismount != nil && (op.encounterVisit == 0 || native.VisitId == op.encounterVisit) && native.Phase == "observed_ground_mount_state" {
		outcome := behavior.ActionSettledUnverified
		if native.TransportOutcomeUnknown && !native.EffectObserved {
			outcome = behavior.ActionUnknown
		} else if native.TransportWritten && native.EffectObserved {
			outcome = behavior.ActionConfirmed
		}
		return outcome, op.payload(native.Phase, native.TransportWritten, false, native.EffectObserved), nil
	}
	if native.Capability == "resurrect" && native.Phase == "confirmed_alive" {
		// Older native clients used GO plus subsequent life as their only
		// evidence. Neither identifies which healer produced the offer.
		native.Phase, native.EffectObserved = "observed_alive_without_cast_confirmation", false
	}
	payload := op.payload(native.Phase, native.TransportWritten, native.ServerCastGo, native.EffectObserved)
	payload["operation_revision"] = strconv.FormatUint(native.OperationRevision, 10)
	payload["cast_count_known"], payload["cast_count"] = native.CastCountKnown, native.CastCount
	payload["correlation_ambiguous"] = native.CorrelationAmbiguous
	payload["transport_outcome_unknown"] = native.TransportOutcomeUnknown
	payload["server_failure_known"], payload["server_failure"] = native.ServerFailureKnown, native.ServerFailure
	payload["server_cast_start"] = native.ServerCastStart
	return spellEffectOutcome(&native), payload, nil
}

func spellEffectOutcome(effect *actionsv1.SpellOperation) behavior.ActionOutcome {
	switch effect.Phase {
	case "confirmed_item":
		// A creation press has a separate GO, created-item push and subsequent
		// inventory confirmation. A poll may deliver the same token repeatedly.
		if effect.Capability == "create_item" && effect.ServerCastGo && effect.EffectObserved && !effect.CorrelationAmbiguous &&
			effect.ItemPushObserved && effect.CreatedItemEntry != 0 && effect.CreatedItemCount != 0 &&
			effect.InventoryConfirmed && effect.BaselineInventoryRevision != 0 && effect.ObservedInventoryRevision > effect.BaselineInventoryRevision {
			return behavior.ActionConfirmed
		}
	case "confirmed_aura", "confirmed_effect", "confirmed_heal", "confirmed_resurrection_offer_effect":
		if effect.ServerCastGo && effect.EffectObserved {
			return behavior.ActionConfirmed
		}
	case "server_rejected_no_replay", "server_cast_go_no_target_hit":
		return behavior.ActionFailed
	case "channel_ended_effect_unverified":
		if effect.ChannelStarted && effect.ChannelEnded {
			return behavior.ActionSettledUnverified
		}
	case "outcome_unconfirmed_no_retry", "server_cast_go_effect_unverified", "server_cast_go_without_patient_hit",
		"target_lost_outcome_unconfirmed", "map_changed_outcome_unconfirmed", "world_transfer_outcome_unconfirmed", "observed_alive_without_cast_confirmation", "observed_control_clear_effect_unverified":
		// Expiry, transfer, natural aura removal and another actor's revival
		// can end a local observation without resolving this spell. Only
		// actual server execution/failure or an attributed effect settles it.
		if !effect.ServerCastGo && !effect.EffectObserved {
			if effect.ServerFailureKnown {
				return behavior.ActionFailed
			}
			return behavior.ActionUnknown
		}
		return behavior.ActionSettledUnverified
	case "transport_unconfirmed_no_retry":
		return behavior.ActionUnknown
	}
	return ""
}

// flush is called with mu held and retains buffered receipts on backpressure.
func (s *policySpellRegistry) flush(vm *behavior.Session) error {
	for len(s.pending) != 0 {
		receipt := s.pending[0]
		if _, err := vm.Enqueue(behavior.Event{Kind: "action_result", Receipt: receipt}); err != nil {
			return err
		}
		s.pending[0] = nil
		s.pending = s.pending[1:]
	}
	return nil
}

func (p *SessionPolicy) flushSpellReceipts(ctx context.Context) error {
	spells := &p.manager.policySpells
	spells.mu.Lock()
	err := spells.flush(p.vm)
	spells.mu.Unlock()
	if !errors.Is(err, behavior.ErrEventBackpressure) {
		return err
	}
	if err := p.vm.Drain(ctx); err != nil {
		return err
	}
	spells.mu.Lock()
	defer spells.mu.Unlock()
	return spells.flush(p.vm)
}
