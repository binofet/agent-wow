package buddyparty

import (
	"context"
	"time"

	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Ready check wire (AzerothCore, normal public client/server packets):
// https://github.com/azerothcore/azerothcore-wotlk/blob/8d145b2159b6d5ad22e62066f88e1bc57983d7ba/src/server/game/Handlers/GroupHandler.cpp#L764-L819
// https://github.com/azerothcore/azerothcore-wotlk/blob/8d145b2159b6d5ad22e62066f88e1bc57983d7ba/src/server/game/Groups/Group.cpp#L2131-L2154
//
//   - CMSG MSG_RAID_READY_CHECK, empty payload: start request. The server
//     silently ignores it unless the sender is leader or assistant.
//   - CMSG MSG_RAID_READY_CHECK, uint8 state: answer (1 ready, 0 not ready).
//     The server does not track an active check; it relays any answer.
//   - SMSG MSG_RAID_READY_CHECK: uint64 initiator GUID, broadcast to every
//     member including the initiator.
//   - SMSG MSG_RAID_READY_CHECK_CONFIRM: uint64 member GUID + uint8 state, sent
//     only to the leader and assistants (Group::BroadcastReadyCheck). Offline
//     members are reported with state 0 right after the start.
//   - SMSG MSG_RAID_READY_CHECK_FINISHED: empty, broadcast after a leader or
//     assistant client sends the empty finished opcode.
const maxRequestIDBytes = 128

type readyCheckEvent struct {
	kind      uint32
	guid      uint64
	wireState uint32
}

func decodeReadyCheck(operation uint32, payload []byte) (*readyCheckEvent, error) {
	r := reader{data: payload}
	event := &readyCheckEvent{kind: operation}
	switch operation {
	case uint32(opcode.MSGRaidReadyCheck):
		event.guid = r.u64()
	case uint32(opcode.MSGRaidReadyCheckConfirm):
		event.guid, event.wireState = r.u64(), r.u8()
	case uint32(opcode.MSGRaidReadyCheckFinished):
	default:
		return nil, errUnsupported
	}
	if err := r.finish(); err != nil {
		return nil, err
	}
	if operation != uint32(opcode.MSGRaidReadyCheckFinished) && !playerGUID(event.guid) {
		return nil, errMalformed
	}
	return event, nil
}

func readyAnswer(wireState uint32) partyv1.ReadyCheckAnswerState {
	switch wireState {
	case 1:
		return partyv1.ReadyCheckAnswerState_READY_CHECK_ANSWER_READY
	case 0:
		return partyv1.ReadyCheckAnswerState_READY_CHECK_ANSWER_NOT_READY
	}
	return partyv1.ReadyCheckAnswerState_READY_CHECK_ANSWER_UNKNOWN
}

// applyReadyCheck runs with s.mu held after s.state.Revision was advanced.
// It returns false when the packet has no observed check to apply to.
func (s *Service) applyReadyCheck(event *readyCheckEvent) bool {
	now := s.clock()
	check := s.state.ReadyCheck
	switch event.kind {
	case uint32(opcode.MSGRaidReadyCheck):
		s.readySequence++
		s.readyStarted = now
		check = &partyv1.ReadyCheck{Sequence: s.readySequence, Active: true, InitiatorGuid: event.guid,
			InitiatedBySelf: event.guid == s.selfGUID, StartedUnixMs: now.UnixMilli(), StartedRevision: s.state.Revision}
		if group := s.state.Group; group.GetKnown() && group.GetInGroup() {
			for _, member := range group.Members {
				if len(check.Members) < maxMembers {
					check.Members = append(check.Members, &partyv1.ReadyCheckMember{Guid: member.Guid})
				}
			}
		}
		s.state.ReadyCheck = check
	case uint32(opcode.MSGRaidReadyCheckConfirm):
		if check == nil {
			return false
		}
		var entry *partyv1.ReadyCheckMember
		for _, member := range check.Members {
			if member.Guid == event.guid {
				entry = member
			}
		}
		if entry == nil {
			if len(check.Members) >= maxMembers {
				return false
			}
			entry = &partyv1.ReadyCheckMember{Guid: event.guid}
			check.Members = append(check.Members, entry)
		}
		entry.Answer, entry.WireState, entry.Reported, entry.ReportedRevision = readyAnswer(event.wireState), event.wireState, true, s.state.Revision
	default:
		if check == nil {
			return false
		}
		if !check.Finished {
			check.Finished, check.FinishedRevision, check.FinishedUnixMs = true, s.state.Revision, now.UnixMilli()
		}
		check.Active = false
	}
	return true
}

func validRequestID(id string) bool { return id != "" && len(id) <= maxRequestIDBytes }

// StartReadyCheck writes the leader/assistant start request. It does not check
// leadership: the server's decision is observed as a new ready_check sequence.
func (s *Service) StartReadyCheck(ctx context.Context, request *partyv1.StartReadyCheckRequest) (*partyv1.StartReadyCheckResponse, error) {
	if request == nil || request.SessionId == "" || !validRequestID(request.RequestId) {
		return nil, status.Error(codes.InvalidArgument, "session_id and request_id (at most 128 bytes) are required")
	}
	if err := s.pressReady(ctx, request.SessionId); err != nil {
		return nil, err
	}
	s.mu.Lock()
	prior := s.state.ReadyCheck.GetSequence()
	s.state.Revision++
	s.mu.Unlock()
	if _, err := s.session.SendPacket(ctx, &modv1.SendPacketRequest{Opcode: uint32(opcode.MSGRaidReadyCheck)}); err != nil {
		return nil, err
	}
	return &partyv1.StartReadyCheckResponse{RequestId: request.RequestId, TransportWritten: true, PriorCheckSequence: prior}, nil
}

// AnswerReadyCheck writes a member answer for the active observed check.
// Repeated answers are distinct presses and are all written.
func (s *Service) AnswerReadyCheck(ctx context.Context, request *partyv1.AnswerReadyCheckRequest) (*partyv1.AnswerReadyCheckResponse, error) {
	if request == nil || request.SessionId == "" || !validRequestID(request.RequestId) {
		return nil, status.Error(codes.InvalidArgument, "session_id and request_id (at most 128 bytes) are required")
	}
	if err := s.pressReady(ctx, request.SessionId); err != nil {
		return nil, err
	}
	answer, wire := partyv1.ReadyCheckAnswerState_READY_CHECK_ANSWER_NOT_READY, byte(0)
	if request.Ready {
		answer, wire = partyv1.ReadyCheckAnswerState_READY_CHECK_ANSWER_READY, 1
	}
	s.mu.Lock()
	check := s.state.ReadyCheck
	if !check.GetActive() {
		s.mu.Unlock()
		return nil, status.Error(codes.FailedPrecondition, "no active observed ready check")
	}
	if request.CheckSequence != 0 && request.CheckSequence != check.Sequence {
		s.mu.Unlock()
		return nil, status.Error(codes.FailedPrecondition, "check_sequence is not the current observed ready check; read state again")
	}
	sequence := check.Sequence
	check.OwnAnswer, check.OwnAnswerSent, check.OwnAnswerRequestId = answer, false, request.RequestId
	s.state.Revision++
	s.mu.Unlock()
	_, err := s.session.SendPacket(ctx, &modv1.SendPacketRequest{Opcode: uint32(opcode.MSGRaidReadyCheck), Payload: []byte{wire}})
	s.mu.Lock()
	if check := s.state.ReadyCheck; err == nil && check.GetSequence() == sequence && check.OwnAnswerRequestId == request.RequestId {
		check.OwnAnswerSent = true
	}
	s.state.Revision++
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return &partyv1.AnswerReadyCheckResponse{RequestId: request.RequestId, TransportWritten: true, CheckSequence: sequence, Ready: request.Ready}, nil
}

// pressReady performs only identity/session checks. Ready-check presses are
// not serialized behind other party actions.
func (s *Service) pressReady(ctx context.Context, sessionID string) error {
	if err := ctx.Err(); err != nil {
		return status.FromContextError(err).Err()
	}
	if s.session == nil {
		return status.Error(codes.FailedPrecondition, "session callback is unavailable")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if sessionID != s.state.SessionId {
		return status.Error(codes.FailedPrecondition, "session_id does not match this session")
	}
	return nil
}

func (s *Service) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}
