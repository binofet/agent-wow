package modrt

import (
	"bytes"
	"context"
	"encoding/binary"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// A Lua pet-bar press. The reserved operation binds the exact packet; Lua
// decides which button and when, and the realm decides what the pet does.
type policyPetAction struct {
	code    uint32
	payload []byte
	self    uint64
	unknown bool
}

func (p *SessionPolicy) resolvePetAction(action map[string]any) (PolicyDispatch, error) {
	sid, _ := action["sessionId"].(string)
	self, _ := action["selfGuid"].(string)
	guid, bodyOK := instanceEntryUint64(self, false)
	visit, visitOK := instanceEntryUint64(action["visitId"], false)
	pet, petOK := instanceEntryUint64(action["petGuid"], false)
	target, targetOK := uint64(0), true
	if raw, present := action["targetGuid"]; present {
		target, targetOK = instanceEntryUint64(raw, true)
	}
	if sid == "" || !bodyOK || !visitOK || !petOK || !targetOK || !p.instanceEntryIdentity(sid, self, guid) {
		return PolicyDispatch{}, status.Error(codes.InvalidArgument, "current body, observed visit and exact decimal pet/target GUIDs required")
	}
	kind, _ := action["kind"].(string)
	value, ok := action["value"].(float64)
	enabled, enabledOK := action["enabled"].(bool)
	if _, present := action["enabled"]; !present {
		enabledOK = true
	}
	if !ok || value < 0 || value > 0xffffff || value != float64(uint32(value)) || !enabledOK {
		return PolicyDispatch{}, status.Error(codes.InvalidArgument, "an integer pet-bar value and optional boolean enabled required")
	}
	req := &actionsv1.PetActionRequest{SessionId: sid, SelfGuid: guid, VisitId: visit, PetGuid: pet, Kind: kind, Value: uint32(value), TargetGuid: target, Enabled: enabled}
	code, payload, err := petActionPacket(req)
	if err != nil {
		return PolicyDispatch{}, status.Error(codes.InvalidArgument, err.Error())
	}
	op := &policySpell{vm: p.vm, capability: "pet_action", encounterVisit: visit, petAction: &policyPetAction{code: code, payload: payload, self: guid}}
	return p.prepareObservedAction("pet_action", sid, self, guid, visit, "pet_action", actionsv1.BuddyActions_PetAction_FullMethodName, req, &actionsv1.PetActionResponse{}, op)
}

// petActionPacket mirrors buddy-actions' wire encoding so the callback can be
// bound to exactly the reserved packet.
func petActionPacket(r *actionsv1.PetActionRequest) (uint32, []byte, error) {
	if r.PetGuid == 0 {
		return 0, nil, status.Error(codes.InvalidArgument, "pet GUID required")
	}
	payload := binary.LittleEndian.AppendUint64(nil, r.PetGuid)
	switch r.Kind {
	case "command":
		if r.Value > 2 || (r.Value == 2) != (r.TargetGuid != 0) || r.Enabled {
			return 0, nil, status.Error(codes.InvalidArgument, "command is stay 0 or follow 1 without a target, or attack 2 with one")
		}
		payload = binary.LittleEndian.AppendUint32(payload, r.Value|0x07<<24)
	case "reaction":
		if r.Value > 2 || r.TargetGuid != 0 || r.Enabled {
			return 0, nil, status.Error(codes.InvalidArgument, "reaction is passive 0, defensive 1 or aggressive 2 without a target")
		}
		payload = binary.LittleEndian.AppendUint32(payload, r.Value|0x06<<24)
	case "spell":
		if r.Value == 0 || r.Enabled {
			return 0, nil, status.Error(codes.InvalidArgument, "pet spell ID required")
		}
		payload = binary.LittleEndian.AppendUint32(payload, r.Value|0xC1<<24)
	case "autocast":
		if r.Value == 0 || r.TargetGuid != 0 {
			return 0, nil, status.Error(codes.InvalidArgument, "autocast needs a pet spell ID and no target")
		}
		payload = binary.LittleEndian.AppendUint32(payload, r.Value)
		if r.Enabled {
			return opcode.CMSGPetSpellAutocast, append(payload, 1), nil
		}
		return opcode.CMSGPetSpellAutocast, append(payload, 0), nil
	default:
		return 0, nil, status.Error(codes.InvalidArgument, "kind is command, reaction, spell or autocast")
	}
	return opcode.CMSGPetAction, binary.LittleEndian.AppendUint64(payload, r.TargetGuid), nil
}

func (m *Manager) writePolicyPetAction(ctx context.Context, token, sessionID, module string, code uint32, payload []byte, scope *modv1.TransportScope) (bool, error) {
	registry := &m.policySpells
	registry.mu.Lock()
	op := registry.active[token]
	if op == nil || op.petAction == nil {
		registry.mu.Unlock()
		return false, nil
	}
	binding := op.petAction
	if !op.admitted || op.attempted || module != actionsModule || op.origin.Writer != "lua" || op.origin.Module != module ||
		op.origin.SessionID != sessionID || op.origin.ActionID == "" || !scope.GetVisitBound() || scope.GetConnectionId() == "" ||
		scope.GetVisitRevision() == 0 || scope.GetSelfGuid() != binding.self || code != binding.code || !bytes.Equal(payload, binding.payload) ||
		ctx.Err() != nil || m.session.SendScopedPacket == nil {
		registry.mu.Unlock()
		return true, modcb.PacketNotDispatchedError("pet action callback is outside the reserved body or packet")
	}
	op.attempted = true
	origin := op.origin
	registry.mu.Unlock()
	err := m.session.SendScopedPacket(modsession.WithWriteOrigin(ctx, origin), code, append([]byte(nil), payload...), proto.Clone(scope).(*modv1.TransportScope))
	registry.mu.Lock()
	op.written, binding.unknown = err == nil, err != nil && !modcb.PacketWasNotDispatched(err)
	if modcb.PacketWasNotDispatched(err) {
		op.attempted = false
	}
	registry.mu.Unlock()
	return true, err
}
