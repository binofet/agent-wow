package buddyactions

import (
	"bytes"
	"context"
	"encoding/binary"
	"math"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/spellcast"
	"github.com/agent-wow/agent-wow/pkg/spellcatalog"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// This is a button actuator. Cached gameplay state annotates the outcome; it
// never grants permission to press. Only packet structure, the connected body
// and explicit owner shutdown can prevent transmission.
func (s *Service) castPressLocked(ctx context.Context, r *actionsv1.CastSpellRequest, capability string, decorate func(*supportAttempt)) (*actionsv1.State, error) {
	if r != nil {
		r = proto.Clone(r).(*actionsv1.CastSpellRequest)
	}
	return s.sendCastPressLocked(ctx, r, capability, opcode.CMSGCastSpell, func(count byte) ([]byte, error) { return spellcast.Encode(count, r) }, decorate)
}
func (s *Service) castItemPressLocked(ctx context.Context, r *actionsv1.CastSpellRequest, capability string, itemGuid uint64, itemSlot uint32, decorate func(*supportAttempt)) (*actionsv1.State, error) {
	if r != nil {
		r = proto.Clone(r).(*actionsv1.CastSpellRequest)
	}
	if itemGuid == 0 || itemSlot > math.MaxUint8 {
		return nil, status.Error(codes.InvalidArgument, "nonzero item GUID and byte-sized slot required")
	}
	return s.sendCastPressLocked(ctx, r, capability, opcode.CMSGUseItem, func(count byte) ([]byte, error) {
		return fearBreakItemPacket(&worldv1.EquipmentSlotState{ItemGuid: itemGuid, Slot: itemSlot}, count, r.GetSpellId()), nil
	}, func(op *supportAttempt) {
		op.breakItem = itemGuid
		if decorate != nil {
			decorate(op)
		}
	})
}
func (s *Service) sendCastPressLocked(ctx context.Context, r *actionsv1.CastSpellRequest, capability string, wire uint32, encode func(byte) ([]byte, error), decorate func(*supportAttempt)) (*actionsv1.State, error) {
	if r.GetSessionId() == "" || r.GetSelfGuid() == 0 {
		return nil, status.Error(codes.InvalidArgument, "connected caster identity required")
	}
	if s.closed || s.session == nil || r.SessionId != s.sessionID || r.SelfGuid != s.selfGUID {
		return nil, status.Error(codes.FailedPrecondition, "current connected caster required")
	}
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	if _, err := spellcast.Encode(0, r); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	canonical, err := encode(0)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	token, supplied := modcb.IncomingPolicySpell(ctx)
	if supplied && token == "" {
		return nil, status.Error(codes.InvalidArgument, "malformed cast operation token")
	}
	if held := s.castPressTokens[token]; token != "" && held != nil {
		if held.view.Opcode != wire || held.view.Capability != capability || !bytes.Equal(held.pressPacket, canonical) {
			return nil, status.Error(codes.InvalidArgument, "same cast operation cannot change its packet")
		}
		return s.castPressResultLocked(held), nil
	}
	// Catalog metadata can describe a lifecycle. Missing metadata or learned
	// status never suppresses the selected press.
	catalog := s.spellData
	if catalog == nil {
		catalog = spellcatalog.Default()
	}
	s.spellData = catalog // Retain the same catalog for later aura/effect observations.
	spell, known := catalog.Lookup(r.SpellId)
	until := s.now().Add(3*time.Second + time.Duration(spell.CastMs)*time.Millisecond)
	actualVisit := uint64(0)
	if s.encounterVisit.bound {
		actualVisit = s.encounterVisit.revision
	}
	op := &supportAttempt{view: actionsv1.SpellOperation{SpellId: r.SpellId, TargetGuid: r.GetTargets().GetObjectGuid(), Capability: capability, Phase: "waiting_server", RequestedVisitId: r.VisitId, Opcode: wire, CastCountKnown: true}, until: until, genericSpell: true, genericChannelUnknown: !known, policySpellToken: token, pressManaged: true, pressPacket: append([]byte(nil), canonical...), pressRequest: proto.Clone(r).(*actionsv1.CastSpellRequest)}
	if err := s.initializeSpellLifecycleLocked(op, isChanneledSpell(spell), actualVisit); err != nil {
		return nil, err
	}
	s.castCount++
	op.count = s.castCount
	op.view.CastCount = uint32(op.count)
	if decorate != nil {
		decorate(op)
	}
	s.prepareCastPressProjectionLocked(op)
	s.registerCastPressLocked(op)
	s.supportOp = op
	s.pendingSpell = r.SpellId
	s.pendingTarget = op.view.TargetGuid
	s.castUntil = until
	s.state.CastPending = true
	s.state.LastCastSpellId = r.SpellId
	s.state.LastCastTargetGuid = op.view.TargetGuid
	s.state.LastCastFailure = 0
	payload, err := encode(op.count)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	err = s.sendCastPressPacketLocked(ctx, wire, payload)
	if modcb.PacketWasNotDispatched(err) {
		op.view.Phase = "not_dispatched"
		s.projectCastPressTransportLocked(op)
		s.state.CastPending = false
		s.pendingSpell = 0
		s.pendingTarget = 0
		return s.castPressResultLocked(op), err
	}
	if err != nil {
		op.view.Phase = "transport_unconfirmed_no_retry"
		op.view.TransportOutcomeUnknown = true
	} else {
		op.view.TransportWritten = true
	}
	s.projectCastPressTransportLocked(op)
	if r.FollowMount != nil {
		m := s.startFollowMountLocked(r.SpellId, false)
		m.cast = op
		m.visit = op.view.VisitId
		m.revision = r.FollowMount.OwnerMountRevision
		m.written = err == nil
		if err != nil {
			m.phase = "transport_unknown"
		}
	}
	return s.castPressResultLocked(op), nil
}
func (s *Service) registerCastPressLocked(op *supportAttempt) {
	op.lifecycleEncounter = s.encounterVisit
	// A terminal result retires its counter candidate when that byte is reused.
	// Its receipt/history remains intact. An unresolved older press still makes
	// the repeated wire tuple ambiguous; a new press never suppresses that fact.
	if op.view.CastCountKnown && (op.view.Opcode == opcode.CMSGCastSpell || op.view.Opcode == opcode.CMSGUseItem) {
		for _, old := range s.castPresses {
			if !old.counterRetired && old.view.CastCountKnown && old.count == op.count && old.view.SpellId == op.view.SpellId && (old.view.Opcode == opcode.CMSGCastSpell || old.view.Opcode == opcode.CMSGUseItem) {
				terminal := old.view.ServerFailureKnown || old.view.ChannelEnded || old.view.ServerCastGo && !old.selfChannel && !old.genericChannelUnknown || old.view.Phase == "not_dispatched"
				if terminal {
					old.counterRetired = true
					continue
				}
				op.view.CorrelationAmbiguous = true
				old.view.CorrelationAmbiguous = true
			}
		}
	}

	s.castPresses = append(s.castPresses, op)
	s.castPressRevision++
	if op.policySpellToken != "" {
		if s.castPressTokens == nil {
			s.castPressTokens = map[string]*supportAttempt{}
		}
		s.castPressTokens[op.policySpellToken] = op
	}
}
func (s *Service) castPressStateLocked(out *actionsv1.State) {
	out.SpellPressRevision = s.castPressRevision
	out.SpellPressAmbiguousResults = s.castPressAmbiguousResults
	start := max(0, len(s.castPresses)-64)
	out.SpellPressesTruncated = start != 0
	for _, op := range s.castPresses[start:] {
		out.SpellPresses = append(out.SpellPresses, proto.Clone(&op.view).(*actionsv1.SpellOperation))
	}
	if len(s.castPresses) > 0 {
		out.LastSpellOperation = proto.Clone(&s.castPresses[len(s.castPresses)-1].view).(*actionsv1.SpellOperation)
	}
}
func (s *Service) castPressResultLocked(op *supportAttempt) *actionsv1.State {
	out := s.stateLocked()
	out.LastSpellOperation = proto.Clone(&op.view).(*actionsv1.SpellOperation)
	return out
}
func (s *Service) castPressPacketLocked(code uint32, p []byte) (bool, error) {
	s.closeCastPressObservationsLocked(code, p)
	if handled, err := s.castPressEffectPacketLocked(code, p); handled {
		return true, err
	}
	if code == opcode.MSGChannelStart || code == opcode.MSGChannelUpdate {
		return s.castPressChannelLocked(code, p)
	}
	var caster uint64
	var count byte
	var spell uint32
	var off int
	var failure uint32
	switch code {
	case opcode.SMSGCastFailed:
		if len(p) < 6 {
			return false, nil
		}
		caster, count, spell, failure = s.selfGUID, p[0], binary.LittleEndian.Uint32(p[1:]), uint32(p[5])
	case opcode.SMSGSpellFailure, opcode.SMSGSpellFailedOther:
		g, n, e := readGUID(p)
		if e != nil || len(p) != n+6 {
			return false, nil
		}
		caster, count, spell, failure = g, p[n], binary.LittleEndian.Uint32(p[n+1:]), uint32(p[n+5])
	case opcode.SMSGSpellStart, opcode.SMSGSpellGo:
		var e error
		caster, count, spell, off, e = castEvent(p)
		if e != nil {
			return false, nil
		}
	default:
		return false, nil
	}
	if caster != s.selfGUID {
		return false, nil
	}
	var matches []*supportAttempt
	for _, op := range s.castPresses {
		if !op.counterRetired && op.view.CastCountKnown && op.count == count && op.view.SpellId == spell && (op.view.Opcode == opcode.CMSGCastSpell || op.view.Opcode == opcode.CMSGUseItem) {
			matches = append(matches, op)
		}
	}
	if len(matches) == 0 {
		return false, nil
	}
	if len(matches) != 1 || matches[0].view.CorrelationAmbiguous {
		s.castPressAmbiguousResults++
		s.castPressRevision++
		return true, nil
	}
	op := matches[0]
	if !s.castPressBodyCurrentLocked(op) {
		return true, nil
	}
	hadStart, hadGo := op.view.ServerCastStart, op.view.ServerCastGo
	if code == opcode.SMSGSpellGo && hadGo || code == opcode.SMSGSpellStart && (hadStart || hadGo) {
		return true, nil
	}
	if code == opcode.SMSGSpellStart || code == opcode.SMSGSpellGo {
		if err := s.genericCastEventLocked(op, code, p, off); err != nil {
			return true, err
		}
	} else {
		previousPhase := op.view.Phase
		op.view.ServerFailureKnown = true
		op.view.ServerFailure = failure
		op.view.Phase = "server_rejected_no_replay"
		if hadGo {
			op.view.Phase = "server_cast_go_effect_unverified"
		}
		if op.view.EffectObserved {
			op.view.Phase = previousPhase
		}
		op.effectDeadlineClosed = true
		if !hadGo {
			s.retireResurrectionBindingLocked(op)
		}
		if s.starterSpells.uncertainStrike == op {
			s.starterSpells.uncertainStrike = nil
		}
		if s.supportOp == op && (s.pendingSpell == 0 || s.castCount == op.count && s.pendingSpell == op.view.SpellId && s.pendingTarget == op.view.TargetGuid) {
			s.state.LastCastFailure = failure
			s.state.CastPending = false
			s.pendingSpell = 0
			s.pendingTarget = 0
		}
	}
	s.projectCastPressResultLocked(op, code, p, off, hadStart, hadGo)
	s.castPressRevision++
	s.castPressChanged = append(s.castPressChanged, op)
	return true, nil
}
func (s *Service) castPressChannelLocked(code uint32, p []byte) (bool, error) {
	actor, n, err := readGUID(p)
	if err != nil || actor != s.selfGUID {
		return false, nil
	}
	var matches []*supportAttempt
	if code == opcode.MSGChannelStart {
		if len(p) != n+8 {
			return false, nil
		}
		spell := binary.LittleEndian.Uint32(p[n:])
		n += 4
		for _, op := range s.castPresses {
			if op.view.SpellId == spell && s.castPressBodyCurrentLocked(op) && !op.view.ServerFailureKnown && !op.view.ChannelEnded && op.view.Opcode == opcode.CMSGCastSpell {
				matches = append(matches, op)
			}
		}
	} else {
		if len(p) != n+4 {
			return false, nil
		}
		for _, op := range s.castPresses {
			if s.castPressBodyCurrentLocked(op) && op.view.ChannelStarted && !op.view.ChannelEnded {
				matches = append(matches, op)
			}
		}
	}
	if len(matches) == 0 {
		return false, nil
	}
	if len(matches) != 1 || matches[0].view.CorrelationAmbiguous {
		s.castPressAmbiguousResults++
		s.castPressRevision++
		return true, nil
	}
	op := matches[0]
	if code == opcode.MSGChannelStart && op.view.ChannelStarted {
		return true, nil
	}
	op.selfChannel = true
	op.view.ChannelStarted = true
	op.view.ChannelRemainingMs = binary.LittleEndian.Uint32(p[n:])
	op.view.Phase = "channeling"
	if op.view.ChannelRemainingMs == 0 {
		op.view.ChannelEnded = true
		op.view.Phase = "channel_ended_effect_unverified"
		if s.supportOp == op {
			s.state.CastPending = false
			s.pendingSpell = 0
			s.pendingTarget = 0
		}
	} else {
		op.until = s.now().Add(time.Duration(op.view.ChannelRemainingMs)*time.Millisecond + 3*time.Second)
		if s.supportOp == op {
			s.castUntil = op.until
		}
	}
	s.castPressRevision++
	s.castPressChanged = append(s.castPressChanged, op)
	return true, nil
}
func (s *Service) reportChangedCastPressesLocked(ctx context.Context) {
	for _, op := range s.castPressChanged {
		s.reportCastPressLocked(ctx, op)
	}
	s.castPressChanged = nil
}
func (s *Service) reportCastPressLocked(ctx context.Context, op *supportAttempt) {
	unknownPhase := op.view.Phase == "outcome_unconfirmed_no_retry" || op.view.Phase == "world_transfer_outcome_unconfirmed" || op.view.Phase == "map_changed_outcome_unconfirmed" || op.view.Phase == "target_lost_outcome_unconfirmed" || op.view.Phase == "logout_outcome_unconfirmed"
	if op.policySpellToken != "" && (unknownPhase || op.view.ServerCastStart || op.view.ServerCastGo || op.view.ServerFailureKnown || op.view.ChannelStarted || op.view.ChannelEnded || op.view.Phase == "observed_control_clear_effect_unverified" || op.view.Phase == "observed_ground_mount_state") {
		_ = modcb.ReportPolicySpellEffect(ctx, op.policySpellToken, &op.view)
	}
}

// A canceled read cannot consume a receipt. Rotate a small repeated batch;
// duplicate exact tokens are harmless to the host's existing operation ledger.
func (s *Service) reportPolledCastPressesLocked(ctx context.Context) {
	n := len(s.castPresses)
	if n == 0 {
		return
	}
	for k := 0; k < min(n, 8); k++ {
		i := (s.castPressReportCursor + k) % n
		s.reportCastPressLocked(ctx, s.castPresses[i])
	}
	s.castPressReportCursor = (s.castPressReportCursor + min(n, 8)) % n
}

// Spell presses do not borrow movement, interaction or follow admission. The
// socket owner still enforces authenticated transport and packet integrity.
func (s *Service) sendCastPressPacketLocked(ctx context.Context, code uint32, body []byte) error {
	s.transportSequence++
	s.notePoseNeutralSendLocked(code, body)
	s.lastTransportError = nil
	_, err := s.session.SendPacket(modcb.ForwardPolicySpell(ctx), &modv1.SendPacketRequest{Opcode: code, Payload: append([]byte(nil), body...)})
	if err != nil {
		s.lastTransportError = err
		s.state.LastTransportFailure = &actionsv1.TransportFailure{Sequence: s.transportSequence, Opcode: code, Error: err.Error(), OutcomeUnknown: !modcb.PacketWasNotDispatched(err)}
		return err
	}
	s.state.TransportWrites++
	return nil
}
