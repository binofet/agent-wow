package buddyquests

import (
	"context"
	"encoding/binary"
	"fmt"
	"time"

	questsv1 "github.com/agent-wow/agent-wow/modules/buddy-quests/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const (
	maxGiverStatuses       = 256
	maxGiverStatusReceipts = 8
	giverStatusEntryBytes  = 9 // uint64 guid, uint8 status
)

// AzerothCore src/server/game/Quests/QuestDef.h enum QuestGiverStatus.
var giverStatusNames = [...]string{"none", "unavailable", "low_level_available", "low_level_reward_rep",
	"low_level_available_rep", "incomplete", "reward_rep", "available_rep", "available", "reward2", "reward"}

func giverStatusName(v uint32) string {
	if int(v) < len(giverStatusNames) {
		return giverStatusNames[v]
	}
	return fmt.Sprintf("unknown_%d", v)
}

func giverObjectKind(guid uint64) string {
	switch guid >> 48 {
	case 0xF130:
		return "creature"
	case 0xF150:
		return "vehicle"
	case 0xF140:
		return "pet"
	case 0xF110:
		return "gameobject"
	}
	return "unknown"
}

type giverStatusRuntime struct {
	sequence uint64
	latest   *questsv1.GiverStatusQuery
	receipts []*questsv1.GiverStatusQuery
}

type giverStatusEntry struct {
	guid   uint64
	status uint32
}

// decodeGiverStatusMultiple reads SMSG_QUESTGIVER_STATUS_MULTIPLE as AzerothCore
// Player::SendQuestGiverStatusMultiple writes it: [uint32 count] then count x
// [uint64 guid][uint8 status]. The frame must be exactly that long; a zero or
// repeated guid is malformed.
func decodeGiverStatusMultiple(payload []byte) ([]giverStatusEntry, error) {
	if len(payload) < 4 {
		return nil, malformed
	}
	count := uint64(binary.LittleEndian.Uint32(payload))
	if uint64(len(payload)-4) != count*giverStatusEntryBytes {
		return nil, malformed
	}
	out := make([]giverStatusEntry, 0, count)
	seen := make(map[uint64]bool, count)
	for off := 4; off < len(payload); off += giverStatusEntryBytes {
		g := binary.LittleEndian.Uint64(payload[off:])
		if g == 0 || seen[g] {
			return nil, malformed
		}
		seen[g] = true
		out = append(out, giverStatusEntry{g, uint32(payload[off+8])})
	}
	return out, nil
}

func (s *Service) giverSummaryLocked() *questsv1.GiverStatusesSummary {
	if s.state.GiverStatusesSummary == nil {
		s.state.GiverStatusesSummary = &questsv1.GiverStatusesSummary{}
	}
	return s.state.GiverStatusesSummary
}

func (s *Service) putGiverStatusLocked(e giverStatusEntry, source string, now uint64) {
	if s.state.GiverStatuses == nil {
		s.state.GiverStatuses = map[uint64]*questsv1.GiverStatusObservation{}
	}
	s.state.GiverStatuses[e.guid] = &questsv1.GiverStatusObservation{NpcGuid: e.guid, Status: e.status,
		StatusName: giverStatusName(e.status), ReceivedUnixMs: now, Source: source, ObjectKind: giverObjectKind(e.guid)}
	c := s.giverSummaryLocked()
	for len(s.state.GiverStatuses) > maxGiverStatuses {
		var oldest uint64
		var at uint64
		first := true
		for g, o := range s.state.GiverStatuses {
			if first || o.ReceivedUnixMs < at || (o.ReceivedUnixMs == at && g < oldest) {
				oldest, at, first = g, o.ReceivedUnixMs, false
			}
		}
		delete(s.state.GiverStatuses, oldest)
		c.Evicted++
	}
	c.Known = uint32(len(s.state.GiverStatuses))
}

// recordSingleGiverStatusLocked keeps a well-formed SMSG_QUESTGIVER_STATUS
// mark, whether or not an interaction asked for it.
func (s *Service) recordSingleGiverStatusLocked(g *questsv1.GiverStatus) {
	s.putGiverStatusLocked(giverStatusEntry{g.NpcGuid, g.Status}, "status", uint64(s.now().UnixMilli()))
	c := s.giverSummaryLocked()
	c.SingleResponses++
	c.Revision++
	s.state.Revision++
}

func (s *Service) handleGiverStatusPacket(p *modv1.WorldPacket) bool {
	if p.Opcode != opcode.SMSGQuestgiverStatusMultiple {
		return false
	}
	entries, err := decodeGiverStatusMultiple(p.Payload)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.state.MalformedPackets++
		return true
	}
	now := uint64(s.now().UnixMilli())
	// The full list is the server's whole visible set: it replaces every
	// earlier mark.
	s.state.GiverStatuses = nil
	for _, e := range entries {
		s.putGiverStatusLocked(e, "status_multiple", now)
	}
	c := s.giverSummaryLocked()
	c.Known = uint32(len(s.state.GiverStatuses))
	c.MultipleResponses++
	c.LastMultipleReceivedUnixMs, c.LastMultipleCount = now, uint32(len(entries))
	if q := s.giverStatus.latest; q != nil && !q.Superseded {
		q.ResponseReceived = true
	}
	c.Revision++
	s.state.Revision++
	return true
}

func (s *Service) giverResultLocked(receipt *questsv1.GiverStatusQuery) *questsv1.QueryGiverStatusesResult {
	out := &questsv1.QueryGiverStatusesResult{TransportWritten: receipt.TransportWritten, ServerResponseReceived: receipt.ResponseReceived,
		Receipt: proto.Clone(receipt).(*questsv1.GiverStatusQuery), Summary: proto.Clone(s.giverSummaryLocked()).(*questsv1.GiverStatusesSummary),
		GiverStatuses: make(map[uint64]*questsv1.GiverStatusObservation, len(s.state.GiverStatuses))}
	for g, o := range s.state.GiverStatuses {
		out.GiverStatuses[g] = proto.Clone(o).(*questsv1.GiverStatusObservation)
	}
	return out
}

// QueryGiverStatuses is one mechanical press of
// CMSG_QUESTGIVER_STATUS_MULTIPLE_QUERY (0x417, empty payload; AzerothCore
// QuestHandler.cpp HandleQuestgiverStatusMultipleQuery). It reports marks and
// applies no gameplay gate: Lua decides where to walk. The same request_id
// replays its own receipt without writing again; a new request_id is a new
// press even while an earlier one is unanswered.
func (s *Service) QueryGiverStatuses(ctx context.Context, r *questsv1.QueryGiverStatusesRequest) (*questsv1.QueryGiverStatusesResult, error) {
	if r == nil || !explorationID.MatchString(r.RequestId) {
		return nil, status.Error(codes.InvalidArgument, "a bounded request_id ([A-Za-z0-9_-]{1,64}) is required")
	}
	s.mu.Lock()
	if r.SessionId == "" || r.SessionId != s.state.SessionId {
		s.mu.Unlock()
		return nil, status.Error(codes.FailedPrecondition, "quest session changed; read state again")
	}
	for _, old := range s.giverStatus.receipts {
		if old.RequestId == r.RequestId {
			out := s.giverResultLocked(old)
			s.mu.Unlock()
			return out, nil
		}
	}
	s.giverStatus.sequence++
	receipt := &questsv1.GiverStatusQuery{RequestId: r.RequestId, Sequence: s.giverStatus.sequence}
	if previous := s.giverStatus.latest; previous != nil && !previous.ResponseReceived {
		previous.Superseded = true
	}
	s.giverStatus.latest = receipt
	s.giverStatus.receipts = append(s.giverStatus.receipts, receipt)
	if extra := len(s.giverStatus.receipts) - maxGiverStatusReceipts; extra > 0 {
		s.giverStatus.receipts = append([]*questsv1.GiverStatusQuery(nil), s.giverStatus.receipts[extra:]...)
	}
	c := s.giverSummaryLocked()
	c.LastQuery = receipt
	c.Revision++
	s.state.Revision++
	s.mu.Unlock()
	call, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	err := s.send(call, opcode.CMSGQuestgiverStatusMultipleQuery, nil)
	s.mu.Lock()
	if err != nil {
		receipt.WriteUnconfirmed = true
		receipt.Failure = "query_write_outcome_unconfirmed"
	} else {
		receipt.TransportWritten = true
	}
	s.giverSummaryLocked().Revision++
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
	if !receipt.ResponseReceived && !receipt.Superseded && receipt.Failure == "" {
		// AzerothCore sends no frame when no object is visible.
		receipt.Failure = "no_response_nothing_visible_or_lost"
		s.giverSummaryLocked().Revision++
		s.state.Revision++
	}
	return s.giverResultLocked(receipt), nil
}
