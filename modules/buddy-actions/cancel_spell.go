package buddyactions

import (
	"bytes"
	"context"
	"encoding/binary"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// CancelSpell is a new explicit /stopcasting button press. Observed channel
// state and the optional old operation revision are correlation facts, never
// permission to transmit it. Transport alone does not end an older cast.
func (s *Service) CancelSpell(ctx context.Context, r *actionsv1.CancelSpellRequest) (*actionsv1.State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r != nil {
		r = proto.Clone(r).(*actionsv1.CancelSpellRequest)
	}
	if r.GetSessionId() == "" || r.GetSelfGuid() == 0 {
		return nil, status.Error(codes.InvalidArgument, "connected caster identity required")
	}
	if s.closed || s.session == nil || r.SessionId != s.sessionID || r.SelfGuid != s.selfGUID {
		return nil, status.Error(codes.FailedPrecondition, "current connected caster required")
	}
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	token, supplied := modcb.IncomingPolicySpell(ctx)
	if supplied && token == "" {
		return nil, status.Error(codes.InvalidArgument, "malformed cancellation operation token")
	}
	wire := uint32(opcode.CMSGCancelCast)
	canonical := []byte{0}
	if r.Channel {
		wire = opcode.CMSGCancelChannelling
		canonical = nil
	}
	canonical = binary.LittleEndian.AppendUint32(canonical, r.SpellId)
	if held := s.castPressTokens[token]; token != "" && held != nil {
		if held.view.Opcode != wire || !bytes.Equal(held.pressPacket, canonical) {
			return nil, status.Error(codes.InvalidArgument, "same cancellation operation cannot change its packet")
		}
		return s.castPressResultLocked(held), nil
	}
	visit := uint64(0)
	if s.encounterVisit.bound {
		visit = s.encounterVisit.revision
	}
	op := &supportAttempt{view: actionsv1.SpellOperation{SpellId: r.SpellId, Capability: "cancel_spell", Phase: "waiting_transport", Opcode: wire, RequestedVisitId: r.VisitId, CancelAttempted: true}, pressManaged: true, pressPacket: append([]byte(nil), canonical...), policySpellToken: token}
	if err := s.initializeSpellLifecycleLocked(op, false, visit); err != nil {
		return nil, err
	}
	if !r.Channel {
		s.cancelCastCount++
		op.count = s.cancelCastCount
		op.view.CastCountKnown = true
		op.view.CastCount = uint32(op.count)
	}
	var matches []*supportAttempt
	for _, old := range s.castPresses {
		if old.pressManaged && old.genericSpell && (r.SpellId == 0 || old.view.SpellId == r.SpellId) {
			if r.ExpectedOperationRevision != 0 {
				if old.view.OperationRevision == r.ExpectedOperationRevision {
					matches = append(matches, old)
				}
			} else if r.Channel && old.view.ChannelStarted && !old.view.ChannelEnded || !r.Channel && old == s.supportOp {
				matches = append(matches, old)
			}
		}
	}
	if len(matches) == 1 {
		op.view.RelatedOperationRevision = matches[0].view.OperationRevision
	} else if len(matches) > 1 {
		op.view.CorrelationAmbiguous = true
	}
	s.registerCastPressLocked(op)
	payload := append([]byte(nil), canonical...)
	if !r.Channel {
		payload[0] = op.count
	}
	err := s.sendCastPressPacketLocked(ctx, wire, payload)
	if modcb.PacketWasNotDispatched(err) {
		op.view.Phase = "not_dispatched"
		return s.castPressResultLocked(op), err
	}
	if err != nil {
		op.view.Phase = "cancel_transport_unconfirmed_no_retry"
		op.view.TransportOutcomeUnknown = true
		op.view.CancelOutcomeUnknown = true
	} else {
		op.view.Phase = "cancel_transport_written_effect_unverified"
		op.view.TransportWritten = true
		op.view.CancelTransportWritten = true
	}
	if len(matches) == 1 {
		old := matches[0]
		old.view.CancelAttempted = true
		old.view.CancelOutcomeUnknown = old.view.CancelOutcomeUnknown || err != nil
		old.view.CancelTransportWritten = old.view.CancelTransportWritten || err == nil
	}
	return s.castPressResultLocked(op), nil
}
