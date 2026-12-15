package buddyquests

import (
	"context"
	"encoding/binary"
	"fmt"
	"time"

	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
	questsv1 "github.com/agent-wow/agent-wow/modules/buddy-quests/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

const (
	maxQuestShareReceipts = 8
	maxQuestPushResults   = 64
)

// AzerothCore src/server/game/Quests/QuestDef.h enum QuestShareMessages : uint8.
var questShareMessages = [...]string{
	"QUEST_PARTY_MSG_SHARING_QUEST",
	"QUEST_PARTY_MSG_CANT_TAKE_QUEST",
	"QUEST_PARTY_MSG_ACCEPT_QUEST",
	"QUEST_PARTY_MSG_DECLINE_QUEST",
	"QUEST_PARTY_MSG_BUSY",
	"QUEST_PARTY_MSG_LOG_FULL",
	"QUEST_PARTY_MSG_HAVE_QUEST",
	"QUEST_PARTY_MSG_FINISH_QUEST",
	"QUEST_PARTY_MSG_CANT_BE_SHARED_TODAY",
	"QUEST_PARTY_MSG_SHARING_TIMER_EXPIRED",
	"QUEST_PARTY_MSG_NOT_IN_PARTY",
}

func questShareMessageName(code uint8) string {
	if int(code) < len(questShareMessages) {
		return questShareMessages[code]
	}
	return fmt.Sprintf("QUEST_PARTY_MSG_UNKNOWN_%d", code)
}

type questShareRuntime struct {
	sequence uint64
	// The receipt whose write began most recently; results attach only here.
	latest   *questsv1.QuestShareReceipt
	requests map[*questsv1.QuestShareReceipt]*questsv1.ShareQuestRequest
}

// decodeQuestPushResult reads the server direction of MSG_QUEST_PUSH_RESULT:
// QuestPackets.cpp QuestPushResult::Write is [ObjectGuid PlayerGuid as raw
// uint64][uint8 QuestShareMessage] (QuestPackets.h: ServerPacket size 8+1).
// Player::SendPushToPartyResponse sends it to the sharer with the member's
// GUID; HandleQuestPushResult relays a member's own answer with that member's
// GUID; CanShareQuest's CANT_BE_SHARED_TODAY carries the sharer's own GUID.
// The client direction (QuestPushResultClient: guid, uint32 quest, uint8) is
// only ever written by AcceptShared cleanup and never decoded here.
func decodeQuestPushResult(payload []byte) (*questsv1.QuestPushResult, error) {
	if len(payload) != 9 {
		return nil, malformed
	}
	guid := binary.LittleEndian.Uint64(payload)
	if guid == 0 || guid>>48 != 0 {
		return nil, malformed
	}
	return &questsv1.QuestPushResult{MemberGuid: guid, ResultCode: uint32(payload[8]), ResultName: questShareMessageName(payload[8])}, nil
}

func (s *Service) handlePushResultPacket(packet *modv1.WorldPacket) bool {
	if packet.Opcode != opcode.MSGQuestPushResult {
		return false
	}
	result, err := decodeQuestPushResult(packet.Payload)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.state.MalformedPackets++
		return true
	}
	r := s.pushes.latest
	if r == nil {
		s.state.UnattributedPushResults++
		s.state.Revision++
		return true
	}
	if len(r.Results) >= maxQuestPushResults {
		r.ResultsDropped++
	} else {
		r.Results = append(r.Results, result)
	}
	s.state.Revision++
	return true
}

func (s *Service) shareReplayLocked(r *questsv1.ShareQuestRequest) (*questsv1.ShareQuestResult, error) {
	for _, receipt := range s.state.QuestShares {
		if receipt.RequestId != r.RequestId {
			continue
		}
		if !proto.Equal(s.pushes.requests[receipt], r) {
			return nil, status.Error(codes.AlreadyExists, "request_id already names a different share press; use a fresh request_id for a new press")
		}
		state := s.snapshotLocked()
		return &questsv1.ShareQuestResult{TransportWritten: receipt.TransportWritten, ServerResponseReceived: len(receipt.Results) != 0, Receipt: proto.Clone(receipt).(*questsv1.QuestShareReceipt), State: state}, nil
	}
	return nil, nil
}

// ShareQuest is one mechanical "Share Quest" press: CMSG_PUSHQUESTTOPARTY for
// a quest in this body's own log. AzerothCore QuestPackets.cpp
// PushQuestToParty::Read is [uint32 QuestId]; QuestHandler.cpp
// HandlePushQuestToParty decides per member and answers each with
// MSG_QUEST_PUSH_RESULT. Go does not veto the press on gameplay grounds
// (member range, sharable flag, cooldowns, group state); those outcomes are
// the server's and are reported as observed. The same request_id replays its
// own receipt without writing again.
func (s *Service) ShareQuest(ctx context.Context, input *questsv1.ShareQuestRequest) (*questsv1.ShareQuestResult, error) {
	if input == nil || !explorationID.MatchString(input.RequestId) || input.QuestId == 0 {
		return nil, status.Error(codes.InvalidArgument, "quest_id and a bounded request_id ([A-Za-z0-9_-]{1,64}) are required")
	}
	r := proto.Clone(input).(*questsv1.ShareQuestRequest)
	s.mu.Lock()
	if r.SessionId == "" || r.SessionId != s.state.SessionId {
		s.mu.Unlock()
		return nil, status.Error(codes.FailedPrecondition, "quest session changed; read state again")
	}
	if out, err := s.shareReplayLocked(r); out != nil || err != nil {
		s.mu.Unlock()
		return out, err
	}
	s.mu.Unlock()
	call, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	if _, err := s.world(call); err != nil {
		return nil, err
	}
	s.mu.Lock()
	if r.SessionId != s.state.SessionId {
		s.mu.Unlock()
		return nil, status.Error(codes.FailedPrecondition, "quest session changed; read state again")
	}
	if out, err := s.shareReplayLocked(r); out != nil || err != nil {
		s.mu.Unlock()
		return out, err
	}
	if !s.state.QuestLogKnown || len(s.state.QuestLog) != 25 {
		s.mu.Unlock()
		return nil, status.Error(codes.FailedPrecondition, "own complete quest log is unknown")
	}
	if r.QuestLogRevision != s.state.QuestLogRevision {
		current := s.state.QuestLogRevision
		s.mu.Unlock()
		return nil, status.Errorf(codes.FailedPrecondition, "own quest log revision is %d, request expected %d", current, r.QuestLogRevision)
	}
	if !s.inLogLocked(r.QuestId) {
		s.mu.Unlock()
		return nil, status.Errorf(codes.FailedPrecondition, "quest %d is not in this character's own quest log", r.QuestId)
	}
	s.pushes.sequence++
	receipt := &questsv1.QuestShareReceipt{RequestId: r.RequestId, ShareSequence: s.pushes.sequence, QuestId: r.QuestId, QuestLogRevision: r.QuestLogRevision}
	if s.pushes.requests == nil {
		s.pushes.requests = map[*questsv1.QuestShareReceipt]*questsv1.ShareQuestRequest{}
	}
	if previous := s.pushes.latest; previous != nil {
		previous.Superseded = true
	}
	s.pushes.latest = receipt
	s.pushes.requests[receipt] = r
	s.state.QuestShares = append(s.state.QuestShares, receipt)
	if extra := len(s.state.QuestShares) - maxQuestShareReceipts; extra > 0 {
		for _, old := range s.state.QuestShares[:extra] {
			delete(s.pushes.requests, old)
		}
		s.state.QuestShares = append([]*questsv1.QuestShareReceipt(nil), s.state.QuestShares[extra:]...)
	}
	s.state.Revision++
	s.mu.Unlock()
	// Results may arrive while the write is in flight; they attach to receipt.
	err := s.send(call, opcode.CMSGPushquesttoparty, binary.LittleEndian.AppendUint32(nil, r.QuestId))
	s.mu.Lock()
	if err != nil {
		receipt.WriteUnconfirmed = true
		receipt.Failure = "share_write_outcome_unconfirmed"
	} else {
		receipt.TransportWritten = true
	}
	s.state.Revision++
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	// Bounded wait for the immediate per-member answers. The expected count
	// only shortens the wait; it never changes what was sent or recorded.
	expected := 0
	party := &partyv1.StateResponse{}
	if s.invoke(call, "buddy-party", "state", &emptypb.Empty{}, party) == nil && party.SessionId == r.SessionId && party.GetGroup().GetInGroup() {
		for _, m := range party.Group.Members {
			if m != nil && !m.Self && m.Online && m.Guid != s.selfGUID {
				expected++
			}
		}
	}
	timer := time.NewTimer(responseTimeout)
	defer timer.Stop()
	poll := time.NewTicker(25 * time.Millisecond)
	defer poll.Stop()
wait:
	for {
		s.mu.Lock()
		done := expected > 0 && len(receipt.Results) >= expected || receipt.Superseded
		s.mu.Unlock()
		if done {
			break
		}
		select {
		case <-poll.C:
		case <-timer.C:
			break wait
		case <-call.Done():
			break wait
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return &questsv1.ShareQuestResult{TransportWritten: true, ServerResponseReceived: len(receipt.Results) != 0, Receipt: proto.Clone(receipt).(*questsv1.QuestShareReceipt), State: s.snapshotLocked()}, nil
}
