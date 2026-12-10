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

// A Lua party signal: one raid mark or one WBPARTY1 PARTY addon message. The
// reserved operation binds the exact packet; nothing else may be written.
type policyPartySignal struct {
	code    uint32
	payload []byte
	self    uint64
	unknown bool
}

const partySignalPrefix = "WBPARTY1\t"

func partySignalBody(body string) bool {
	if len(body) == 0 || len(body) > 200 {
		return false
	}
	for i := 0; i < len(body); i++ {
		if body[i] < 0x20 || body[i] > 0x7e {
			return false
		}
	}
	return true
}

func (p *SessionPolicy) resolvePartySignal(action map[string]any, capability string) (PolicyDispatch, error) {
	sid, _ := action["sessionId"].(string)
	self, _ := action["selfGuid"].(string)
	guid, bodyOK := instanceEntryUint64(self, false)
	visit, visitOK := instanceEntryUint64(action["visitId"], false)
	group, groupOK := instanceEntryUint64(action["expectedGroupGuid"], false)
	if sid == "" || !bodyOK || !visitOK || !groupOK || !p.instanceEntryIdentity(sid, self, guid) {
		return PolicyDispatch{}, status.Error(codes.InvalidArgument, "current body, observed visit and group required")
	}
	binding := &policyPartySignal{self: guid}
	var req proto.Message
	method, path := capability, ""
	switch capability {
	case "set_raid_mark":
		icon, ok := action["icon"].(float64)
		target, targetOK := instanceEntryUint64(action["targetGuid"], true)
		if !ok || icon < 1 || icon > 8 || icon != float64(int(icon)) || !targetOK || target == guid && target != 0 {
			return PolicyDispatch{}, status.Error(codes.InvalidArgument, "icon 1..8 and an exact decimal target or zero required")
		}
		path = actionsv1.BuddyActions_SetRaidMark_FullMethodName
		req = &actionsv1.SetRaidMarkRequest{SessionId: sid, SelfGuid: guid, VisitId: visit, ExpectedGroupGuid: group, Icon: uint32(icon), TargetGuid: target}
		binding.code, binding.payload = opcode.MSGRaidTargetUpdate, binary.LittleEndian.AppendUint64([]byte{byte(icon) - 1}, target)
	case "send_party_message":
		body, _ := action["body"].(string)
		if !partySignalBody(body) {
			return PolicyDispatch{}, status.Error(codes.InvalidArgument, "a printable ASCII body of 1..200 bytes required")
		}
		path = actionsv1.BuddyActions_SendPartyMessage_FullMethodName
		req = &actionsv1.SendPartyMessageRequest{SessionId: sid, SelfGuid: guid, VisitId: visit, ExpectedGroupGuid: group, Body: body}
		text := partySignalPrefix + body
		payload := make([]byte, 8+len(text)+1)
		binary.LittleEndian.PutUint32(payload, 2)              // CHAT_MSG_PARTY
		binary.LittleEndian.PutUint32(payload[4:], 0xffffffff) // LANG_ADDON
		copy(payload[8:], text)
		binding.code, binding.payload = opcode.CMSGMessagechat, payload
	default:
		return PolicyDispatch{}, status.Error(codes.InvalidArgument, "unknown party signal")
	}
	op := &policySpell{vm: p.vm, capability: capability, encounterVisit: visit, partySignal: binding}
	return p.prepareObservedAction(capability, sid, self, guid, visit, method, path, req, &actionsv1.PartySignalResponse{}, op)
}

func (m *Manager) writePolicyPartySignal(ctx context.Context, token, sessionID, module string, code uint32, payload []byte, scope *modv1.TransportScope) (bool, error) {
	registry := &m.policySpells
	registry.mu.Lock()
	op := registry.active[token]
	if op == nil || op.partySignal == nil {
		registry.mu.Unlock()
		return false, nil
	}
	binding := op.partySignal
	if !op.admitted || op.attempted || module != actionsModule || op.origin.Writer != "lua" || op.origin.Module != module ||
		op.origin.SessionID != sessionID || op.origin.ActionID == "" || !scope.GetVisitBound() || scope.GetConnectionId() == "" ||
		scope.GetVisitRevision() == 0 || scope.GetSelfGuid() != binding.self || code != binding.code || !bytes.Equal(payload, binding.payload) ||
		ctx.Err() != nil || m.session.SendScopedPacket == nil {
		registry.mu.Unlock()
		return true, modcb.PacketNotDispatchedError("party signal callback is outside the reserved body or packet")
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
