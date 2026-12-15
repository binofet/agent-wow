package buddyquests

import (
	"context"
	"encoding/binary"
	"time"

	questsv1 "github.com/agent-wow/agent-wow/modules/buddy-quests/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const (
	// AzerothCore QueryHandler.cpp HandleQuestPOIQuery ignores a request with
	// more than MAX_QUEST_LOG_SIZE (25) ids.
	maxPOIQueryQuests     = 25
	maxPOIBlocksPerQuest  = 32
	maxPOIPointsPerBlock  = 64
	maxPOIQuestsCached    = 128
	maxPOIQueryReceipt    = 8
	poiQuestHeaderBytes   = 8  // uint32 questId, uint32 blockCount
	poiBlockHeaderBytes   = 32 // 7 x uint32/int32 fields + uint32 pointCount
	poiPointBytes         = 8  // int32 x, int32 y
	poiResponseCountBytes = 4
)

type poiEntry struct {
	poi *questsv1.QuestPoi
	// Response order; the smallest is evicted first.
	response uint64
}

type poiRuntime struct {
	quests    map[uint32]*poiEntry
	sequence  uint64
	responses uint64
	// The receipt whose write began most recently; a matching response
	// attaches here.
	latest   *questsv1.QuestPoiQuery
	receipts []*questsv1.QuestPoiQuery
}

// decodeQuestPOI reads SMSG_QUEST_POI_QUERY_RESPONSE as AzerothCore
// src/server/game/Handlers/QueryHandler.cpp WorldSession::HandleQuestPOIQuery
// writes it: [uint32 questCount] then per quest [uint32 questId][uint32
// blockCount] and per block [uint32 id][int32 objectiveIndex][uint32 mapId]
// [uint32 worldMapAreaId][uint32 floor][uint32 priority][uint32 flags]
// [uint32 pointCount] then pointCount x [int32 x][int32 y]. The frame must be
// exactly that long; the server deduplicates quest ids, so a repeated or zero
// id is malformed. Kept blocks and points are bounded with truncated flags.
func decodeQuestPOI(payload []byte) ([]*questsv1.QuestPoi, error) {
	if len(payload) < poiResponseCountBytes {
		return nil, malformed
	}
	count := uint64(binary.LittleEndian.Uint32(payload))
	off := uint64(poiResponseCountBytes)
	size := uint64(len(payload))
	if count > (size-off)/poiQuestHeaderBytes {
		return nil, malformed
	}
	u32 := func() uint32 {
		v := binary.LittleEndian.Uint32(payload[off:])
		off += 4
		return v
	}
	seen := make(map[uint32]bool, count)
	quests := make([]*questsv1.QuestPoi, 0, count)
	for i := uint64(0); i < count; i++ {
		if size-off < poiQuestHeaderBytes {
			return nil, malformed
		}
		id, blocks := u32(), uint64(u32())
		if id == 0 || seen[id] || blocks > (size-off)/poiBlockHeaderBytes {
			return nil, malformed
		}
		seen[id] = true
		q := &questsv1.QuestPoi{QuestId: id, Known: true, BlockCount: uint32(blocks), BlocksTruncated: blocks > maxPOIBlocksPerQuest}
		for b := uint64(0); b < blocks; b++ {
			if size-off < poiBlockHeaderBytes {
				return nil, malformed
			}
			block := &questsv1.QuestPoiBlock{Id: u32(), ObjectiveIndex: int32(u32()), MapId: u32(), AreaId: u32(), Floor: u32(), Priority: u32(), Flags: u32()}
			points := uint64(u32())
			if points > (size-off)/poiPointBytes {
				return nil, malformed
			}
			block.PointCount, block.PointsTruncated = uint32(points), points > maxPOIPointsPerBlock
			for p := uint64(0); p < points; p++ {
				x, y := int32(u32()), int32(u32())
				if p < maxPOIPointsPerBlock {
					block.Points = append(block.Points, &questsv1.QuestPoiPoint{X: x, Y: y})
				}
			}
			if b < maxPOIBlocksPerQuest {
				q.Blocks = append(q.Blocks, block)
			}
		}
		quests = append(quests, q)
	}
	if off != size {
		return nil, malformed
	}
	return quests, nil
}

func (s *Service) poiSummaryLocked() *questsv1.QuestPoiSummary {
	if s.state.QuestPoi == nil {
		s.state.QuestPoi = &questsv1.QuestPoiSummary{}
	}
	return s.state.QuestPoi
}

func sameQuestSet(ids []uint32, quests []*questsv1.QuestPoi) bool {
	if len(ids) != len(quests) {
		return false
	}
	want := make(map[uint32]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	for _, q := range quests {
		if !want[q.QuestId] {
			return false
		}
	}
	return true
}

func (s *Service) handlePOIPacket(p *modv1.WorldPacket) bool {
	if p.Opcode != opcode.SMSGQuestPoiQueryResponse {
		return false
	}
	quests, err := decodeQuestPOI(p.Payload)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.state.MalformedPackets++
		return true
	}
	if s.poi.quests == nil {
		s.poi.quests = map[uint32]*poiEntry{}
	}
	now := uint64(s.now().UnixMilli())
	s.poi.responses++
	c := s.poiSummaryLocked()
	for _, q := range quests {
		q.ReceivedUnixMs = now
		s.poi.quests[q.QuestId] = &poiEntry{poi: q, response: s.poi.responses}
	}
	for len(s.poi.quests) > maxPOIQuestsCached {
		var oldest uint32
		var at uint64
		for id, e := range s.poi.quests {
			if oldest == 0 || e.response < at || (e.response == at && id < oldest) {
				oldest, at = id, e.response
			}
		}
		delete(s.poi.quests, oldest)
		c.EvictedQuests++
	}
	if q := s.poi.latest; q != nil && !q.Superseded && sameQuestSet(q.QuestIds, quests) {
		q.ResponseReceived = true
	}
	c.KnownQuests, c.ReceivedUnixMs, c.Responses = uint32(len(s.poi.quests)), now, s.poi.responses
	c.Revision++
	s.state.Revision++
	return true
}

func validPOIQuestIDs(ids []uint32) error {
	if len(ids) == 0 || len(ids) > maxPOIQueryQuests {
		return status.Errorf(codes.InvalidArgument, "1 to %d quest_ids are required", maxPOIQueryQuests)
	}
	seen := make(map[uint32]bool, len(ids))
	for _, id := range ids {
		if id == 0 || seen[id] {
			return status.Error(codes.InvalidArgument, "quest_ids must be nonzero and unique")
		}
		seen[id] = true
	}
	return nil
}

func (s *Service) poiReplayLocked(id string) *questsv1.QueryQuestPoiResult {
	for _, receipt := range s.poi.receipts {
		if receipt.RequestId == id {
			return &questsv1.QueryQuestPoiResult{TransportWritten: receipt.TransportWritten, ServerResponseReceived: receipt.ResponseReceived,
				Receipt: proto.Clone(receipt).(*questsv1.QuestPoiQuery), QuestPoi: proto.Clone(s.poiSummaryLocked()).(*questsv1.QuestPoiSummary)}
		}
	}
	return nil
}

// QueryQuestPoi is one mechanical press of CMSG_QUEST_POI_QUERY (0x1E3;
// AzerothCore Opcodes.cpp STATUS_LOGGEDIN). The server's answer is cached as a
// factual observation and read with QuestPoi. Go applies no gameplay gate;
// the same request_id replays its own receipt without writing again.
func (s *Service) QueryQuestPoi(ctx context.Context, r *questsv1.QueryQuestPoiRequest) (*questsv1.QueryQuestPoiResult, error) {
	if r == nil || !explorationID.MatchString(r.RequestId) {
		return nil, status.Error(codes.InvalidArgument, "a bounded request_id ([A-Za-z0-9_-]{1,64}) is required")
	}
	if err := validPOIQuestIDs(r.QuestIds); err != nil {
		return nil, err
	}
	s.mu.Lock()
	if r.SessionId == "" || r.SessionId != s.state.SessionId {
		s.mu.Unlock()
		return nil, status.Error(codes.FailedPrecondition, "quest session changed; read state again")
	}
	if out := s.poiReplayLocked(r.RequestId); out != nil {
		s.mu.Unlock()
		return out, nil
	}
	s.poi.sequence++
	receipt := &questsv1.QuestPoiQuery{RequestId: r.RequestId, Sequence: s.poi.sequence, QuestIds: append([]uint32(nil), r.QuestIds...)}
	if previous := s.poi.latest; previous != nil {
		previous.Superseded = true
	}
	s.poi.latest = receipt
	s.poi.receipts = append(s.poi.receipts, receipt)
	if extra := len(s.poi.receipts) - maxPOIQueryReceipt; extra > 0 {
		s.poi.receipts = append([]*questsv1.QuestPoiQuery(nil), s.poi.receipts[extra:]...)
	}
	c := s.poiSummaryLocked()
	c.LastQuery = receipt
	c.Revision++
	s.state.Revision++
	s.mu.Unlock()
	payload := binary.LittleEndian.AppendUint32(make([]byte, 0, 4+4*len(r.QuestIds)), uint32(len(r.QuestIds)))
	for _, id := range r.QuestIds {
		payload = binary.LittleEndian.AppendUint32(payload, id)
	}
	call, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	// A response may arrive while the write is in flight; it attaches to receipt.
	err := s.send(call, opcode.CMSGQuestPoiQuery, payload)
	s.mu.Lock()
	if err != nil {
		receipt.WriteUnconfirmed = true
		receipt.Failure = "query_write_outcome_unconfirmed"
	} else {
		receipt.TransportWritten = true
	}
	s.poiSummaryLocked().Revision++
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
	return &questsv1.QueryQuestPoiResult{TransportWritten: true, ServerResponseReceived: receipt.ResponseReceived,
		Receipt: proto.Clone(receipt).(*questsv1.QuestPoiQuery), QuestPoi: proto.Clone(s.poiSummaryLocked()).(*questsv1.QuestPoiSummary)}, nil
}

// QuestPoi reads cached POI replies without any game write. An id without a
// cached reply is returned with known=false.
func (s *Service) QuestPoi(_ context.Context, r *questsv1.QuestPoiRequest) (*questsv1.QuestPoiResponse, error) {
	if r == nil {
		r = &questsv1.QuestPoiRequest{}
	}
	if err := validPOIQuestIDs(r.QuestIds); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := &questsv1.QuestPoiResponse{SessionId: s.state.SessionId, Summary: proto.Clone(s.poiSummaryLocked()).(*questsv1.QuestPoiSummary)}
	for _, id := range r.QuestIds {
		if e, ok := s.poi.quests[id]; ok {
			out.Quests = append(out.Quests, proto.Clone(e.poi).(*questsv1.QuestPoi))
		} else {
			out.Quests = append(out.Quests, &questsv1.QuestPoi{QuestId: id})
		}
	}
	return out, nil
}
