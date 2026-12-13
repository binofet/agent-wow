package buddyactions

import (
	"context"
	"encoding/binary"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// PressAreaTrigger transmits one caller-chosen area-trigger notice. Only a
// malformed request or another body's session is refused: whether the body
// stands inside the trigger, and what the realm does about it, are not this
// harness's judgement. Every call is its own write; an uncertain write is
// reported as UNKNOWN and never repeated here.
func (s *Service) PressAreaTrigger(ctx context.Context, r *actionsv1.PressAreaTriggerRequest) (*actionsv1.PressAreaTriggerResponse, error) {
	if r.GetSessionId() == "" || r.GetSelfGuid() == 0 || r.GetTriggerId() == 0 || r.GetRequestId() == "" || len(r.GetRequestId()) > 128 {
		return nil, status.Error(codes.InvalidArgument, "session, own body, request id and a nonzero trigger id required")
	}
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.session == nil || r.SessionId != s.sessionID || r.SelfGuid != s.selfGUID {
		return nil, status.Error(codes.FailedPrecondition, "current body and session required")
	}
	out := &actionsv1.PressAreaTriggerResponse{RequestId: r.RequestId, TriggerId: r.TriggerId, Transport: "WRITTEN"}
	// One direct write: the generic send helper may run defensive cleanup on error.
	if _, err := s.session.SendPacket(ctx, &modv1.SendPacketRequest{
		Opcode: opcode.CMSGAreatrigger, Payload: binary.LittleEndian.AppendUint32(nil, r.TriggerId),
	}); err != nil {
		out.Transport, out.Error = "UNKNOWN", err.Error()
	} else {
		s.state.TransportWrites++
	}
	out.TransportWrites = s.state.TransportWrites
	return out, nil
}
