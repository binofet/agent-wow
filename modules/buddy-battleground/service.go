package buddybattleground

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"

	battlegroundv1 "github.com/agent-wow/agent-wow/modules/buddy-battleground/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

const (
	maxAttempts     = 32
	maxHonorCredits = 32
	maxSlots        = 8
)

type packetSender interface {
	SendPacket(context.Context, *modv1.SendPacketRequest, ...grpc.CallOption) (*emptypb.Empty, error)
}

type stamped[T any] struct {
	value T
	at    time.Time
}

// Service holds what the server last said and transmits each press it is
// given. It never queues, accepts, leaves or resurrects on its own, and it
// never withholds a press because of queue, combat or match state: the server
// resolves those and Lua reads the outcome.
type Service struct {
	battlegroundv1.UnimplementedBuddyBattlegroundServer
	session  packetSender
	selfGUID uint64
	now      func() time.Time

	mu          sync.Mutex
	sessionID   string
	revision    uint64
	slots       map[uint32]stamped[*battlegroundv1.QueueSlot]
	joinResult  stamped[*battlegroundv1.JoinResult]
	scoreboard  stamped[*battlegroundv1.Scoreboard]
	worldStates *battlegroundv1.WorldStates
	spirit      stamped[*battlegroundv1.SpiritHealerTime]
	credits     []*battlegroundv1.HonorCredit
	creditSeq   uint64
	honorTotal  uint64
	attempts    []*battlegroundv1.Attempt
	attemptSeq  uint64
	malformed   uint64
	ignored     uint64
}

func NewService(session packetSender, sessionID string, selfGUID uint64) *Service {
	return &Service{session: session, sessionID: sessionID, selfGUID: selfGUID, now: time.Now,
		slots: map[uint32]stamped[*battlegroundv1.QueueSlot]{}, worldStates: &battlegroundv1.WorldStates{}}
}

func (s *Service) ageMs(at time.Time) uint64 {
	if d := s.now().Sub(at); d > 0 {
		return uint64(d / time.Millisecond)
	}
	return 0
}

func (s *Service) State(ctx context.Context, _ *emptypb.Empty) (*battlegroundv1.StateResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := &battlegroundv1.StateResponse{SessionId: s.sessionID, Revision: s.revision,
		WorldStates: proto.Clone(s.worldStates).(*battlegroundv1.WorldStates),
		HonorTotal:  s.honorTotal, MalformedPackets: s.malformed, IgnoredPackets: s.ignored}
	for _, entry := range s.slots {
		slot := proto.Clone(entry.value).(*battlegroundv1.QueueSlot)
		slot.AgeMs = s.ageMs(entry.at)
		out.Slots = append(out.Slots, slot)
	}
	sort.Slice(out.Slots, func(i, j int) bool { return out.Slots[i].QueueSlot < out.Slots[j].QueueSlot })
	if v := s.joinResult.value; v != nil {
		out.LastJoinResult = proto.Clone(v).(*battlegroundv1.JoinResult)
		out.LastJoinResult.AgeMs = s.ageMs(s.joinResult.at)
	}
	if v := s.scoreboard.value; v != nil {
		out.Scoreboard = proto.Clone(v).(*battlegroundv1.Scoreboard)
		out.Scoreboard.AgeMs = s.ageMs(s.scoreboard.at)
	}
	if v := s.spirit.value; v != nil {
		out.SpiritHealer = proto.Clone(v).(*battlegroundv1.SpiritHealerTime)
		out.SpiritHealer.AgeMs = s.ageMs(s.spirit.at)
	}
	for _, credit := range s.credits {
		out.HonorCredits = append(out.HonorCredits, proto.Clone(credit).(*battlegroundv1.HonorCredit))
	}
	for _, attempt := range s.attempts {
		out.Attempts = append(out.Attempts, proto.Clone(attempt).(*battlegroundv1.Attempt))
	}
	return out, nil
}

func (s *Service) OnPacket(_ context.Context, packet *modv1.WorldPacket) (*emptypb.Empty, error) {
	apply, err := s.decode(packet)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revision++
	switch {
	case err == nil:
		apply()
	case errors.Is(err, errUnsupported):
		s.ignored++
	default:
		s.malformed++
	}
	// Returning a handler error would terminate the entire gameplay session.
	return &emptypb.Empty{}, nil
}

// decode validates a packet without the lock and returns the state change to
// apply under it.
func (s *Service) decode(packet *modv1.WorldPacket) (func(), error) {
	if packet == nil {
		return nil, errUnsupported
	}
	switch packet.Opcode {
	case uint32(opcode.SMSGBattlefieldStatus):
		slot, err := decodeStatus(packet.Payload)
		if err != nil {
			return nil, err
		}
		return func() {
			if _, seen := s.slots[slot.QueueSlot]; !seen && len(s.slots) >= maxSlots {
				s.ignored++
				return
			}
			slot.ObservedRevision = s.revision
			s.slots[slot.QueueSlot] = stamped[*battlegroundv1.QueueSlot]{slot, s.now()}
		}, nil
	case uint32(opcode.SMSGGroupJoinedBattleground):
		result, err := decodeJoinResult(packet.Payload)
		if err != nil {
			return nil, err
		}
		return func() {
			s.joinResult = stamped[*battlegroundv1.JoinResult]{
				&battlegroundv1.JoinResult{Known: true, Result: result, ObservedRevision: s.revision}, s.now()}
		}, nil
	case uint32(opcode.MSGPVPLogData):
		board, err := decodeScoreboard(packet.Payload)
		if err != nil {
			return nil, err
		}
		return func() {
			board.ObservedRevision = s.revision
			s.scoreboard = stamped[*battlegroundv1.Scoreboard]{board, s.now()}
		}, nil
	case uint32(opcode.SMSGInitWorldStates):
		init, err := decodeWorldStateInit(packet.Payload)
		if err != nil {
			return nil, err
		}
		return func() {
			s.worldStates = &battlegroundv1.WorldStates{Known: true, MapId: init.mapID, ZoneId: init.zoneID,
				AreaId: init.areaID, Values: init.values, ObservedRevision: s.revision}
		}, nil
	case uint32(opcode.SMSGUpdateWorldState):
		id, value, err := decodeWorldStateUpdate(packet.Payload)
		if err != nil {
			return nil, err
		}
		return func() {
			if s.worldStates.Values == nil {
				s.worldStates.Values = map[uint32]int32{}
			}
			if _, seen := s.worldStates.Values[id]; !seen && len(s.worldStates.Values) >= maxWorldStates {
				s.ignored++
				return
			}
			s.worldStates.Values[id] = value
			s.worldStates.ObservedRevision = s.revision
		}, nil
	case uint32(opcode.SMSGAreaSpiritHealerTime):
		guid, ms, err := decodeSpiritHealerTime(packet.Payload)
		if err != nil {
			return nil, err
		}
		return func() {
			s.spirit = stamped[*battlegroundv1.SpiritHealerTime]{&battlegroundv1.SpiritHealerTime{
				Known: true, GuideGuid: guid, NextResurrectMs: ms, ObservedRevision: s.revision}, s.now()}
		}, nil
	case uint32(opcode.SMSGPVPCredit):
		credit, err := decodeHonorCredit(packet.Payload)
		if err != nil {
			return nil, err
		}
		return func() {
			s.creditSeq++
			credit.Sequence = s.creditSeq
			s.honorTotal += uint64(credit.Honor)
			s.credits = append(s.credits, credit)
			if len(s.credits) > maxHonorCredits {
				s.credits = s.credits[len(s.credits)-maxHonorCredits:]
			}
		}, nil
	}
	return nil, errUnsupported
}

func (s *Service) QueueJoin(ctx context.Context, r *battlegroundv1.QueueJoinRequest) (*battlegroundv1.ActionResponse, error) {
	if r == nil || r.BgTypeId == 0 {
		return nil, status.Error(codes.InvalidArgument, "bg_type_id is required")
	}
	guid := r.BattlemasterGuid
	if guid == 0 {
		guid = s.selfGUID
	}
	return s.press(ctx, r.SessionId, r.OperationId, opcode.CMSGBattlemasterJoin, encodeQueueJoin(guid, r.BgTypeId, r.InstanceId, r.AsGroup))
}

func (s *Service) Port(ctx context.Context, r *battlegroundv1.PortRequest) (*battlegroundv1.ActionResponse, error) {
	if r == nil || r.BgTypeId == 0 || r.ArenaType > 255 {
		return nil, status.Error(codes.InvalidArgument, "bg_type_id is required and arena_type must fit one byte")
	}
	return s.press(ctx, r.SessionId, r.OperationId, opcode.CMSGBattlefieldPort, encodePort(uint8(r.ArenaType), r.BgTypeId, r.Enter))
}

func (s *Service) Leave(ctx context.Context, r *battlegroundv1.LeaveRequest) (*battlegroundv1.ActionResponse, error) {
	if r == nil {
		return nil, status.Error(codes.InvalidArgument, "leave request is required")
	}
	return s.press(ctx, r.SessionId, r.OperationId, opcode.CMSGLeaveBattlefield, encodeLeave(r.BgTypeId))
}

func (s *Service) RequestScoreboard(ctx context.Context, r *battlegroundv1.ScoreboardRequest) (*battlegroundv1.ActionResponse, error) {
	if r == nil {
		return nil, status.Error(codes.InvalidArgument, "scoreboard request is required")
	}
	return s.press(ctx, r.SessionId, r.OperationId, opcode.MSGPVPLogData, nil)
}

func (s *Service) SpiritHealerQueue(ctx context.Context, r *battlegroundv1.SpiritHealerRequest) (*battlegroundv1.ActionResponse, error) {
	return s.spiritPress(ctx, r, opcode.CMSGAreaSpiritHealerQueue)
}

func (s *Service) SpiritHealerQuery(ctx context.Context, r *battlegroundv1.SpiritHealerRequest) (*battlegroundv1.ActionResponse, error) {
	return s.spiritPress(ctx, r, opcode.CMSGAreaSpiritHealerQuery)
}

func (s *Service) spiritPress(ctx context.Context, r *battlegroundv1.SpiritHealerRequest, op uint32) (*battlegroundv1.ActionResponse, error) {
	if r == nil || r.GuideGuid == 0 {
		return nil, status.Error(codes.InvalidArgument, "guide_guid is required")
	}
	payload := make([]byte, 8)
	for i := range payload {
		payload[i] = byte(r.GuideGuid >> (8 * i))
	}
	return s.press(ctx, r.SessionId, r.OperationId, op, payload)
}

// press transmits one packet. The only refusals are a malformed request and a
// session that is not this one; both mean the caller is not addressing this
// body. Each call is its own attempt: nothing is coalesced, postponed or
// retried, and a failed callback is kept as UNKNOWN.
func (s *Service) press(ctx context.Context, sessionID, operationID string, op uint32, payload []byte) (*battlegroundv1.ActionResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	if sessionID == "" || len(operationID) > 128 {
		return nil, status.Error(codes.InvalidArgument, "session_id is required and operation_id is at most 128 bytes")
	}
	if s.session == nil {
		return nil, status.Error(codes.FailedPrecondition, "session callback is unavailable")
	}
	s.mu.Lock()
	if sessionID != s.sessionID {
		s.mu.Unlock()
		return nil, status.Error(codes.FailedPrecondition, "session_id is not this session; read state again")
	}
	s.attemptSeq++
	attempt := &battlegroundv1.Attempt{Sequence: s.attemptSeq, OperationId: operationID, Opcode: op, Transport: "PENDING"}
	s.attempts = append(s.attempts, attempt)
	if len(s.attempts) > maxAttempts {
		s.attempts = s.attempts[len(s.attempts)-maxAttempts:]
	}
	s.revision++
	s.mu.Unlock()

	_, err := s.session.SendPacket(ctx, &modv1.SendPacketRequest{Opcode: op, Payload: payload})

	s.mu.Lock()
	defer s.mu.Unlock()
	s.revision++
	if err != nil {
		attempt.Transport, attempt.Error = "UNKNOWN", status.Convert(err).Message()
		return nil, err
	}
	attempt.Transport = "WRITTEN"
	return &battlegroundv1.ActionResponse{TransportWritten: true, AttemptSequence: attempt.Sequence}, nil
}
