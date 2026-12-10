package buddyactions

import (
	"bytes"
	"context"
	"encoding/binary"
	"strings"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Party signals between companions. Lua decides what to mark or say and how to
// read what others said; this file only writes the ordinary client packets and
// keeps a bounded record of received messages with their server sender.
const (
	partyMessagePrefix  = "WBPARTY1\t"
	partyMessageMaxBody = 200
	partyMessageKeep    = 16
	partyMessageMaxAge  = 60 * time.Second
	chatMsgParty        = 2          // CHAT_MSG_PARTY
	langAddon           = 0xffffffff // LANG_ADDON
)

type partyMessage struct {
	sender, sequence uint64
	body             string
	at               time.Time
}

type partySignals struct {
	messages []partyMessage
	sequence uint64
}

func printableASCII(b []byte) bool {
	for _, c := range b {
		if c < 0x20 || c > 0x7e {
			return false
		}
	}
	return true
}

// EncodePartyMessage builds CMSG_MESSAGECHAT for a PARTY addon message.
// AzerothCore ChatHandler.cpp permits PARTY addon messages and caps
// prefix+TAB+payload at 255 bytes.
func encodePartyMessage(body string) ([]byte, bool) {
	if len(body) == 0 || len(body) > partyMessageMaxBody || !printableASCII([]byte(body)) {
		return nil, false
	}
	text := partyMessagePrefix + body
	payload := make([]byte, 8+len(text)+1)
	binary.LittleEndian.PutUint32(payload, chatMsgParty)
	binary.LittleEndian.PutUint32(payload[4:], langAddon)
	copy(payload[8:], text)
	return payload, true
}

// DecodePartyMessage reads an SMSG_MESSAGECHAT PARTY/ADDON frame carrying the
// WBPARTY1 prefix. Chat.cpp BuildChatPacket uses the ordinary PARTY layout.
func decodePartyMessage(p []byte) (sender uint64, body string, ours bool, ok bool) {
	if len(p) < 29+len(partyMessagePrefix) || p[0] != chatMsgParty || binary.LittleEndian.Uint32(p[1:5]) != langAddon ||
		!bytes.HasPrefix(p[29:], []byte(partyMessagePrefix)) {
		return 0, "", false, false
	}
	n := int(binary.LittleEndian.Uint32(p[25:29]))
	sender = binary.LittleEndian.Uint64(p[5:13])
	if sender == 0 || sender>>48 != 0 || n < len(partyMessagePrefix)+2 || len(p) != 29+n+1 || p[29+n-1] != 0 {
		return 0, "", true, false
	}
	raw := p[29+len(partyMessagePrefix) : 29+n-1]
	if len(raw) == 0 || len(raw) > partyMessageMaxBody || !printableASCII(raw) {
		return 0, "", true, false
	}
	return sender, string(raw), true, true
}

func (s *Service) observePartyMessageLocked(p []byte, now time.Time) {
	sender, body, ours, ok := decodePartyMessage(p)
	if !ours {
		return
	}
	if !ok {
		s.state.MalformedPackets++
		return
	}
	q := &s.partySignals
	q.sequence++
	q.messages = append(q.messages, partyMessage{sender: sender, sequence: q.sequence, body: body, at: now})
	if len(q.messages) > partyMessageKeep {
		q.messages = append([]partyMessage(nil), q.messages[len(q.messages)-partyMessageKeep:]...)
	}
}

// Received messages from current group members only, oldest first. Age is
// local receive age; an expired message is dropped from the observation.
func (s *Service) partyMessagesLocked(members map[uint64]bool, now time.Time) []*actionsv1.PartyAddonMessage {
	var out []*actionsv1.PartyAddonMessage
	for _, m := range s.partySignals.messages {
		age := now.Sub(m.at)
		if age < 0 || age > partyMessageMaxAge {
			continue
		}
		if _, member := members[m.sender]; !member {
			continue
		}
		out = append(out, &actionsv1.PartyAddonMessage{SenderGuid: m.sender, Sequence: m.sequence, Body: m.body, AgeMs: uint32(age.Milliseconds()), Fields: strings.Split(m.body, "|")})
	}
	return out
}

// partySignalScopeLocked checks the exact body, current visit and group, and
// returns the visit's transport scope for the write.
func (s *Service) partySignalScopeLocked(ctx context.Context, sid string, self, visit, group uint64) (*modv1.TransportScope, error) {
	if s.closed || s.session == nil || sid != s.sessionID || self != s.selfGUID || visit == 0 || group == 0 {
		return nil, status.Error(codes.FailedPrecondition, "current connected body, visit and group required")
	}
	if s.summonPartyLocked(ctx, group) == nil {
		return nil, status.Error(codes.FailedPrecondition, "exact current group required")
	}
	w, err := s.readWorldSnapshot(ctx)
	if err != nil || w.GetSelf().GetGuid() != s.selfGUID || !w.GetSelf().GetPresent() || !s.summonVisitCurrent(w, visit) {
		return nil, status.Error(codes.FailedPrecondition, "current observed visit required")
	}
	return s.summoning.visitScope, nil
}

// SetRaidMark writes an ordinary MSG_RAID_TARGET_UPDATE. Group.cpp applies it
// for any party member; the realm's own update is the observed effect.
func (s *Service) SetRaidMark(ctx context.Context, r *actionsv1.SetRaidMarkRequest) (*actionsv1.PartySignalResponse, error) {
	if r.GetIcon() < 1 || r.GetIcon() > 8 || r.GetTargetGuid() == s.selfGUID && r.GetTargetGuid() != 0 {
		return nil, status.Error(codes.InvalidArgument, "icon 1..8 and a target other than self required")
	}
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	scope, err := s.partySignalScopeLocked(ctx, r.GetSessionId(), r.GetSelfGuid(), r.GetVisitId(), r.GetExpectedGroupGuid())
	if err != nil {
		return nil, err
	}
	if r.TargetGuid != 0 {
		w, err := s.readWorldSnapshot(ctx, r.TargetGuid)
		if err != nil || !w.GetSelf().GetMapKnown() || !observedSelectionTarget(w, r.TargetGuid, w.Self.MapId) {
			return nil, status.Error(codes.FailedPrecondition, "an observed same-map unit required")
		}
	}
	payload := binary.LittleEndian.AppendUint64([]byte{byte(r.Icon - 1)}, r.TargetGuid)
	return s.writePartySignalLocked(ctx, opcode.MSGRaidTargetUpdate, payload, scope, r.SessionId, r.SelfGuid, r.VisitId)
}

// SendPartyMessage writes one PARTY addon message. The body is not parsed here.
func (s *Service) SendPartyMessage(ctx context.Context, r *actionsv1.SendPartyMessageRequest) (*actionsv1.PartySignalResponse, error) {
	payload, ok := encodePartyMessage(r.GetBody())
	if !ok {
		return nil, status.Error(codes.InvalidArgument, "a printable ASCII body of 1..200 bytes required")
	}
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	scope, err := s.partySignalScopeLocked(ctx, r.GetSessionId(), r.GetSelfGuid(), r.GetVisitId(), r.GetExpectedGroupGuid())
	if err != nil {
		return nil, err
	}
	return s.writePartySignalLocked(ctx, opcode.CMSGMessagechat, payload, scope, r.SessionId, r.SelfGuid, r.VisitId)
}

func (s *Service) writePartySignalLocked(ctx context.Context, code uint32, payload []byte, scope *modv1.TransportScope, sid string, self, visit uint64) (*actionsv1.PartySignalResponse, error) {
	out := &actionsv1.PartySignalResponse{SessionId: sid, SelfGuid: self, VisitId: visit, Phase: "transport_unconfirmed"}
	_, err := s.session.SendPacket(modcb.ForwardPolicySpell(ctx), &modv1.SendPacketRequest{Opcode: code, Payload: payload, TransportScope: scope})
	if modcb.PacketWasNotDispatched(err) {
		return nil, err
	}
	if err != nil {
		return out, nil
	}
	s.state.TransportWrites++
	out.TransportWritten, out.Phase = true, "transport_written"
	return out, nil
}
