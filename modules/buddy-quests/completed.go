package buddyquests

import (
	"context"
	"encoding/binary"
	"sort"
	"time"

	questsv1 "github.com/agent-wow/agent-wow/modules/buddy-quests/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const (
	// WotLK has fewer quest templates than this; a larger server list is kept
	// to this bound and marked truncated rather than rejected.
	maxCompletedQuests       = 65536
	maxCompletedQuestFilter  = 64
	maxCompletedQueryReceipt = 8
)

type completedRuntime struct {
	ids      map[uint32]struct{}
	sequence uint64
	// The receipt whose write began most recently; a response attaches here.
	latest   *questsv1.CompletedQuestsQuery
	receipts []*questsv1.CompletedQuestsQuery
}

// decodeCompletedQuests reads SMSG_QUERY_QUESTS_COMPLETED_RESPONSE. AzerothCore
// src/server/game/Handlers/QuestHandler.cpp WorldSession::HandleQueryQuestsCompleted
// writes [uint32 rew_count] then one uint32 quest id per Player::m_RewardedQuests
// entry. The frame must be exactly that long.
func decodeCompletedQuests(payload []byte) ([]uint32, bool, error) {
	if len(payload) < 4 {
		return nil, false, malformed
	}
	count := uint64(binary.LittleEndian.Uint32(payload))
	if uint64(len(payload)-4) != count*4 {
		return nil, false, malformed
	}
	kept := min(count, maxCompletedQuests)
	ids := make([]uint32, 0, kept)
	for i := uint64(0); i < count; i++ {
		id := binary.LittleEndian.Uint32(payload[4+4*i:])
		if id == 0 {
			return nil, false, malformed
		}
		if i < kept {
			ids = append(ids, id)
		}
	}
	return ids, count > kept, nil
}

func (s *Service) completedSummaryLocked() *questsv1.CompletedQuestsSummary {
	if s.state.CompletedQuests == nil {
		s.state.CompletedQuests = &questsv1.CompletedQuestsSummary{}
	}
	return s.state.CompletedQuests
}

func (s *Service) handleCompletedPacket(p *modv1.WorldPacket) bool {
	if p.Opcode != opcode.SMSGQueryQuestsCompletedResponse {
		return false
	}
	ids, truncated, err := decodeCompletedQuests(p.Payload)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.state.MalformedPackets++
		return true
	}
	set := make(map[uint32]struct{}, len(ids))
	for _, id := range ids {
		set[id] = struct{}{}
	}
	s.completed.ids = set
	c := s.completedSummaryLocked()
	c.Known, c.Truncated, c.Count, c.ObservedRewardCount = true, truncated, uint32(len(set)), 0
	c.ReceivedUnixMs = uint64(s.now().UnixMilli())
	if q := s.completed.latest; q != nil && !q.Superseded {
		q.ResponseReceived = true
	}
	c.Revision++
	s.state.Revision++
	return true
}

// observeRewardLocked records this client's own SMSG_QUESTGIVER_QUEST_COMPLETE:
// the server sends it only to the rewarded player (Player::RewardQuest).
func (s *Service) observeRewardLocked(id uint32) {
	if id == 0 {
		return
	}
	if s.completed.ids == nil {
		s.completed.ids = map[uint32]struct{}{}
	}
	if _, ok := s.completed.ids[id]; ok || len(s.completed.ids) >= maxCompletedQuests {
		return
	}
	s.completed.ids[id] = struct{}{}
	c := s.completedSummaryLocked()
	c.Count, c.ObservedRewardCount = uint32(len(s.completed.ids)), c.ObservedRewardCount+1
	c.Revision++
	s.state.Revision++
}

func (s *Service) completedReplayLocked(id string) *questsv1.QueryCompletedQuestsResult {
	for _, receipt := range s.completed.receipts {
		if receipt.RequestId == id {
			return &questsv1.QueryCompletedQuestsResult{TransportWritten: receipt.TransportWritten, ServerResponseReceived: receipt.ResponseReceived,
				Receipt: proto.Clone(receipt).(*questsv1.CompletedQuestsQuery), CompletedQuests: proto.Clone(s.completedSummaryLocked()).(*questsv1.CompletedQuestsSummary)}
		}
	}
	return nil
}

// QueryCompletedQuests is one mechanical press of CMSG_QUERY_QUESTS_COMPLETED
// (0x500, empty payload; AzerothCore Opcodes.cpp STATUS_LOGGEDIN). The server's
// answer is recorded as a factual observation. Go applies no gameplay gate;
// the same request_id replays its own receipt without writing again.
func (s *Service) QueryCompletedQuests(ctx context.Context, r *questsv1.QueryCompletedQuestsRequest) (*questsv1.QueryCompletedQuestsResult, error) {
	if r == nil || !explorationID.MatchString(r.RequestId) {
		return nil, status.Error(codes.InvalidArgument, "a bounded request_id ([A-Za-z0-9_-]{1,64}) is required")
	}
	s.mu.Lock()
	if r.SessionId == "" || r.SessionId != s.state.SessionId {
		s.mu.Unlock()
		return nil, status.Error(codes.FailedPrecondition, "quest session changed; read state again")
	}
	if out := s.completedReplayLocked(r.RequestId); out != nil {
		s.mu.Unlock()
		return out, nil
	}
	s.completed.sequence++
	receipt := &questsv1.CompletedQuestsQuery{RequestId: r.RequestId, Sequence: s.completed.sequence}
	if previous := s.completed.latest; previous != nil {
		previous.Superseded = true
	}
	s.completed.latest = receipt
	s.completed.receipts = append(s.completed.receipts, receipt)
	if extra := len(s.completed.receipts) - maxCompletedQueryReceipt; extra > 0 {
		s.completed.receipts = append([]*questsv1.CompletedQuestsQuery(nil), s.completed.receipts[extra:]...)
	}
	c := s.completedSummaryLocked()
	c.LastQuery = receipt
	c.Revision++
	s.state.Revision++
	s.mu.Unlock()
	call, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	// A response may arrive while the write is in flight; it attaches to receipt.
	err := s.send(call, opcode.CMSGQueryQuestsCompleted, nil)
	s.mu.Lock()
	if err != nil {
		receipt.WriteUnconfirmed = true
		receipt.Failure = "query_write_outcome_unconfirmed"
	} else {
		receipt.TransportWritten = true
	}
	s.completedSummaryLocked().Revision++
	s.state.Revision++
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	timer := time.NewTimer(responseTimeout)
	defer timer.Stop()
	poll := time.NewTicker(25 * time.Millisecond)
	defer poll.Stop()
wait:
	for {
		s.mu.Lock()
		done := receipt.ResponseReceived || receipt.Superseded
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
	return &questsv1.QueryCompletedQuestsResult{TransportWritten: true, ServerResponseReceived: receipt.ResponseReceived,
		Receipt: proto.Clone(receipt).(*questsv1.CompletedQuestsQuery), CompletedQuests: proto.Clone(s.completedSummaryLocked()).(*questsv1.CompletedQuestsSummary)}, nil
}

// CompletedQuests reads observed membership without any game write.
func (s *Service) CompletedQuests(_ context.Context, r *questsv1.CompletedQuestsRequest) (*questsv1.CompletedQuestsResponse, error) {
	if r == nil {
		r = &questsv1.CompletedQuestsRequest{}
	}
	if len(r.QuestIds) > maxCompletedQuestFilter {
		return nil, status.Errorf(codes.InvalidArgument, "at most %d quest_ids may be filtered", maxCompletedQuestFilter)
	}
	for _, id := range r.QuestIds {
		if id == 0 {
			return nil, status.Error(codes.InvalidArgument, "quest_ids must be nonzero")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := &questsv1.CompletedQuestsResponse{SessionId: s.state.SessionId, Summary: proto.Clone(s.completedSummaryLocked()).(*questsv1.CompletedQuestsSummary)}
	if len(r.QuestIds) == 0 {
		for id := range s.completed.ids {
			out.QuestIds = append(out.QuestIds, id)
		}
	} else {
		seen := map[uint32]bool{}
		for _, id := range r.QuestIds {
			if _, ok := s.completed.ids[id]; ok && !seen[id] {
				seen[id] = true
				out.QuestIds = append(out.QuestIds, id)
			}
		}
	}
	sort.Slice(out.QuestIds, func(i, j int) bool { return out.QuestIds[i] < out.QuestIds[j] })
	return out, nil
}
