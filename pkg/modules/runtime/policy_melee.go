package modrt

import (
	"context"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"strconv"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type policyMelee struct {
	self          uint64
	visit         uint64
	stop          bool
	startRevision uint64
	// operationRevision is the client's revision for this START, recorded
	// when it is written so every receipt can name it in a later withdrawal.
	operationRevision uint64
}

func (p *SessionPolicy) resolveMelee(action map[string]any, capability string) (PolicyDispatch, error) {
	sessionID, _ := action["sessionId"].(string)
	self, _ := action["selfGuid"].(string)
	target, _ := action["targetGuid"].(string)
	visit, _ := action["visitId"].(string)
	selfGUID, _ := strconv.ParseUint(self, 10, 64)
	targetGUID, targetErr := strconv.ParseUint(target, 10, 64)
	visitID, visitErr := strconv.ParseUint(visit, 10, 64)
	if sessionID != p.vm.Status().SessionID || self != p.body || selfGUID == 0 ||
		targetErr != nil || targetGUID == 0 || target != strconv.FormatUint(targetGUID, 10) ||
		visitErr != nil || visitID == 0 || visit != strconv.FormatUint(visitID, 10) {
		return PolicyDispatch{}, status.Error(codes.InvalidArgument, "current session, current body, exact target GUID and exact visit required")
	}
	melee := &policyMelee{self: selfGUID, visit: visitID, stop: capability == "melee_stop"}
	values := map[protoreflect.Name]protoreflect.Value{
		"session_id":  protoreflect.ValueOfString(sessionID),
		"self_guid":   protoreflect.ValueOfUint64(selfGUID),
		"target_guid": protoreflect.ValueOfUint64(targetGUID),
		"visit_id":    protoreflect.ValueOfUint64(visitID),
		"stop":        protoreflect.ValueOfBool(melee.stop),
	}
	if raw, present := action["expectedStartRevision"]; present {
		text, _ := raw.(string)
		n, err := strconv.ParseUint(text, 10, 64)
		if !melee.stop || err != nil || n == 0 || strconv.FormatUint(n, 10) != text {
			return PolicyDispatch{}, status.Error(codes.InvalidArgument, "withdrawal requires an exact original START revision")
		}
		melee.startRevision = n
		values["expected_start_revision"] = protoreflect.ValueOfUint64(n)
	}
	op := &policySpell{vm: p.vm, capability: capability, target: targetGUID, melee: melee}
	return p.preparePolicyDispatch("melee", values, op)
}

func (op *policySpell) meleePayload(phase string, written, observed bool) map[string]any {
	result := map[string]any{
		"capability": op.capability, "phase": phase,
		"self_guid": strconv.FormatUint(op.melee.self, 10), "target_guid": strconv.FormatUint(op.target, 10),
		"visit_id": strconv.FormatUint(op.melee.visit, 10), "enabled": !op.melee.stop,
		"transport_written": written, "effect_observed": observed,
	}
	if op.melee.startRevision != 0 {
		result["expected_start_revision"] = strconv.FormatUint(op.melee.startRevision, 10)
	}
	// Lua names this START in a later withdrawal STOP
	// (buddy-actions.melee expected_start_revision), also when its own
	// write was uncertain.
	if !op.melee.stop && op.melee.operationRevision != 0 {
		result["operation_revision"] = strconv.FormatUint(op.melee.operationRevision, 10)
	}
	return result
}

func (op *policySpell) withdrawingMelee() bool { return op.melee != nil && op.melee.startRevision != 0 }

func (op *policySpell) decodeMeleeEffect(body []byte) (behavior.ActionOutcome, map[string]any, error) {
	var native actionsv1.MeleeOperation
	if err := proto.Unmarshal(body, &native); err != nil {
		return "", nil, err
	}
	melee := op.melee
	if native.GetSelfGuid() != melee.self || native.GetTargetGuid() != op.target ||
		native.GetVisitId() != melee.visit || native.GetEnabled() == melee.stop {
		return "", nil, nil
	}
	outcome := behavior.ActionOutcome("")
	switch {
	case !melee.stop && native.GetPhase() == "confirmed_attack_start",
		melee.stop && native.GetPhase() == "confirmed_attack_stop":
		outcome = behavior.ActionConfirmed
	case native.GetPhase() == "outcome_unconfirmed_no_retry":
		outcome = behavior.ActionSettledUnverified
	default:
		return "", nil, nil
	}
	payload := op.meleePayload(native.GetPhase(), native.GetTransportWritten(), outcome == behavior.ActionConfirmed)
	if !melee.stop && native.GetOperationRevision() != 0 {
		payload["operation_revision"] = strconv.FormatUint(native.GetOperationRevision(), 10)
	}
	return outcome, payload, nil
}

func (m *Manager) writePolicyMeleeWithdrawal(ctx context.Context, token, sessionID, module string, code uint32, body []byte, scope *modv1.TransportScope) (bool, error) {
	spells := &m.policySpells
	spells.mu.Lock()
	op := spells.active[token]
	if op == nil || !op.withdrawingMelee() {
		spells.mu.Unlock()
		return false, nil
	}
	if !op.admitted || op.attempted || module != actionsModule || op.origin.Module != module || op.origin.Writer != "lua" || op.origin.ActionID == "" || op.origin.SessionID != sessionID ||
		!op.matchesActionPacket(code, body) || scope.GetSelfGuid() != op.melee.self || scope.GetConnectionId() == "" || !scope.GetVisitBound() || scope.GetVisitRevision() == 0 || m.session.SendScopedPacket == nil {
		spells.mu.Unlock()
		return true, modcb.PacketNotDispatchedError("withdrawal requires its reserved Lua action and current own physical visit")
	}
	op.attempted = true
	origin := op.origin
	spells.mu.Unlock()
	ctx = modsession.WithMeleeStart(ctx, modsession.MeleeStart{Revision: op.melee.startRevision, TargetGUID: op.target})
	err := m.session.SendScopedPacket(modsession.WithWriteOrigin(ctx, origin), code, nil, scope)
	spells.mu.Lock()
	op.written = err == nil
	if modcb.PacketWasNotDispatched(err) {
		op.attempted = false
	}
	spells.mu.Unlock()
	return true, err
}
