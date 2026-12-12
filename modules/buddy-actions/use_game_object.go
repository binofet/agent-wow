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

// UseGameObject transmits one caller-chosen press on a game object. Only a
// malformed request or another body's session is refused: range, object state
// and outcome belong to Lua's observations and to the realm. Every call is its
// own write; an uncertain write is reported as UNKNOWN and never repeated here.
func (s *Service) UseGameObject(ctx context.Context, r *actionsv1.UseGameObjectRequest) (*actionsv1.UseGameObjectResponse, error) {
	guid := r.GetObjectGuid()
	if r.GetSessionId() == "" || r.GetSelfGuid() == 0 || r.GetRequestId() == "" || len(r.GetRequestId()) > 128 ||
		guid>>48 != 0xf110 || guid&0xffffff == 0 {
		return nil, status.Error(codes.InvalidArgument, "session, own body, request id and an exact game object GUID required")
	}
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.session == nil || r.SessionId != s.sessionID || r.SelfGuid != s.selfGUID {
		return nil, status.Error(codes.FailedPrecondition, "current body and session required")
	}
	out := &actionsv1.UseGameObjectResponse{RequestId: r.RequestId, ObjectGuid: guid, Transport: "WRITTEN"}
	// One direct write: the generic send helper may run defensive cleanup on error.
	if _, err := s.session.SendPacket(ctx, &modv1.SendPacketRequest{
		Opcode: opcode.CMSGGameobjUse, Payload: binary.LittleEndian.AppendUint64(nil, guid),
	}); err != nil {
		out.Transport, out.Error = "UNKNOWN", err.Error()
	} else {
		s.state.TransportWrites++
	}
	out.TransportWrites = s.state.TransportWrites
	return out, nil
}
