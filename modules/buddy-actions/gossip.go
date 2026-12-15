package buddyactions

import (
	"context"
	"encoding/binary"
	"math"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/channelstate"
	"github.com/agent-wow/agent-wow/pkg/gossip"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementflags"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

type gossipTracker struct {
	state               actionsv1.GossipObservationResponse
	request             *actionsv1.GossipRequest
	conversationRequest *actionsv1.GossipRequest
	scope               *modv1.TransportScope
	npcPositionRevision uint64
	conversation        bool
	// ambiguousNpc is an NPC an unresolved superseded press possibly reached:
	// its next menu or close cannot be told apart from the new press's answer.
	ambiguousNpc uint64
}

const maxSupersededGossip = 16

// supersedeUnresolvedLocked ends an unresolved press's custody when Lua makes a
// new distinct press. Its write facts stay on its own record; nothing about its
// outcome is guessed, and it is never replayed.
func (g *gossipTracker) supersedeUnresolvedLocked(next uint64) {
	op := g.state.Operation
	if !op.GetPending() {
		g.ambiguousNpc = 0
		return
	}
	old := proto.Clone(op).(*actionsv1.GossipOperation)
	old.Pending, old.Phase = false, "superseded_unresolved"
	g.state.SupersededOperations = append(g.state.SupersededOperations, old)
	if n := len(g.state.SupersededOperations); n > maxSupersededGossip {
		g.state.SupersededOperations = g.state.SupersededOperations[n-maxSupersededGossip:]
	}
	g.state.SupersededUnresolved++
	g.ambiguousNpc = 0
	if old.NpcGuid == next && (old.TransportWritten || old.TransportUnknown) {
		g.ambiguousNpc = next
	}
}

func (s *Service) gossipViewLocked() *actionsv1.GossipObservationResponse {
	v := proto.Clone(&s.gossip.state).(*actionsv1.GossipObservationResponse)
	v.SessionId, v.SelfGuid = s.sessionID, s.selfGUID
	v.VisitId, v.VisitBound = s.encounterVisit.revision, s.encounterVisit.bound && !s.closed
	return v
}

func (s *Service) GossipObservation(ctx context.Context, _ *emptypb.Empty) (*actionsv1.GossipObservationResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gossipViewLocked(), nil
}

func (s *Service) observeGossipLocked(p *modv1.WorldPacket) bool {
	g := &s.gossip
	switch p.Opcode {
	case opcode.SMSGLoginVerifyWorld, opcode.SMSGNewWorld, opcode.SMSGTransferPending:
		g.conversation = false
		g.state.Menu = nil
		g.ambiguousNpc = 0
		op := g.state.Operation
		if op.GetPending() && (op.TransportWritten || op.TransportUnknown) && p.Opcode != opcode.SMSGTransferPending && validEncounterWorldEntry(p.Payload) &&
			s.encounterVisit.bound && op.VisitId != s.encounterVisit.revision {
			op.Pending, op.Phase = false, "visit_ended_without_response"
		}
		return false
	}
	if !modcb.GossipMenuEvent(p.Opcode) {
		return false
	}
	g.state.Menu = nil
	if g.state.MenuSequence == math.MaxUint64 {
		g.conversation = false
		return true
	}
	g.state.MenuSequence++
	if p.Opcode != opcode.SMSGGossipMessage && p.Opcode != opcode.SMSGGossipComplete {
		// Another NPC dialog invalidates selection. Its unvalidated payload
		// cannot attest that the pending gossip operation was answered.
		g.conversation = false
		return false
	}
	scope := s.summoning.visitScope
	r, op := g.conversationRequest, g.state.Operation
	current := r != nil && op != nil && s.encounterVisit.bound && r.VisitId == s.encounterVisit.revision
	if current {
		scope = g.scope
	}
	scoped := s.encounterVisit.bound && samePortalCoreVisit(p.TransportScope, scope) && p.TransportScope.MapId == s.encounterVisit.mapID
	if p.Opcode == opcode.SMSGGossipComplete {
		if len(p.Payload) != 0 {
			s.state.MalformedPackets++
			g.conversation = false
			return true
		}
		g.state.ReceivedCloses++
		// The empty close has no sender or success code. Record only the UI
		// transition after a known write; never settle an ambiguous transport.
		if current && scoped && g.conversation && g.request == r && op.Pending && op.TransportWritten {
			op.Pending, op.Phase, op.ResponseSequence = false, "menu_closed", g.state.MenuSequence
			op.CorrelationAmbiguous = g.ambiguousNpc == op.NpcGuid
			g.ambiguousNpc = 0
		}
		g.conversation = false
		return true
	}
	m, err := gossip.Decode(p.Payload)
	if err != nil {
		s.state.MalformedPackets++
		g.conversation = false
		return true
	}
	g.state.ReceivedMenus++
	if !scoped {
		g.conversation = false
		return true
	}
	v := &actionsv1.GossipMenu{Sequence: g.state.MenuSequence, NpcGuid: m.GUID, MenuId: m.ID, TitleTextId: m.TitleTextID}
	for _, o := range m.Options {
		v.Options = append(v.Options, &actionsv1.GossipOption{OptionId: o.ID, Icon: o.Icon, BoxMoney: o.BoxMoney, Coded: o.Coded, Text: o.Text, BoxText: o.BoxText})
	}
	for _, q := range m.Quests {
		v.QuestIds = append(v.QuestIds, q.ID)
	}
	g.state.Menu = v
	if !current || !g.conversation {
		g.conversation = false
		return true
	}
	if g.request == r && op.Pending && op.TransportWritten {
		op.Pending, op.ResponseSequence = false, v.Sequence
		op.CorrelationAmbiguous = g.ambiguousNpc != 0 && g.ambiguousNpc == m.GUID
		g.ambiguousNpc = 0
		if m.GUID == op.NpcGuid {
			op.Phase = "menu_observed"
		} else {
			op.Phase = "menu_replaced"
		}
	}
	if m.GUID != r.NpcGuid {
		g.conversation = false
	}
	return true
}

func (g *gossipTracker) payload(r *actionsv1.GossipRequest) (uint32, []byte, error) {
	p := binary.LittleEndian.AppendUint64(nil, r.NpcGuid)
	v := r.Selection
	if v == nil {
		return opcode.CMSGGossipHello, p, nil
	}
	m := g.state.Menu
	if !g.conversation || m == nil || v.MenuSequence == 0 || v.MenuSequence != m.Sequence || v.MenuId != m.MenuId || m.NpcGuid != r.NpcGuid ||
		g.conversationRequest.GetToken() != r.Token || g.conversationRequest.GetVisitId() != r.VisitId || v.OptionId == nil {
		return 0, nil, status.Error(codes.FailedPrecondition, "the selected NPC menu or its owning lease has changed")
	}
	for _, o := range m.Options {
		if o.OptionId != *v.OptionId {
			continue
		}
		if o.BoxMoney != v.ExpectedBoxMoney || o.Coded != (v.Code != nil) || !gossip.ValidText(v.GetCode(), 255) {
			return 0, nil, status.Error(codes.FailedPrecondition, "selection must match the displayed cost and coded input")
		}
		p = binary.LittleEndian.AppendUint32(p, m.MenuId)
		p = binary.LittleEndian.AppendUint32(p, o.OptionId)
		if v.Code != nil {
			p = append(p, (*v.Code)...)
			p = append(p, 0)
		}
		return opcode.CMSGGossipSelectOption, p, nil
	}
	return 0, nil, status.Error(codes.FailedPrecondition, "option ID is absent from the current NPC menu")
}

// The ray starts at a known physical STOP, or a complete received stationary
// MovementInfo. The socket independently checks that source again after draining.
type gossipPosition struct {
	self, npc   position
	npcRevision uint64
	mapID       uint32
}

func (s *Service) gossipPositionLocked(w *worldv1.SnapshotResponse, r *actionsv1.GossipRequest, stop *modv1.WorldPacket) (gossipPosition, *modv1.TransportScope, error) {
	var p gossipPosition
	if !s.matchesCurrentEncounterVisitLocked(w) || w.VisitRevision != r.VisitId || safeQuestCharacterFlags(w, r.SelfGuid, movementflags.GroundCompatible, s.groundTravelUnitFlags(w.GetSelf())) != "" {
		return p, nil, status.Error(codes.FailedPrecondition, "a current living ground body and visit are required")
	}
	self, c := w.Self, w.GetRequestedCreature()
	if !self.HealthKnown || self.Health == 0 || self.PositionInferred || self.PositionRevision == 0 || self.MovementFlags&0xff != 0 || !channelstate.Idle(self) ||
		c.GetGuid() != r.NpcGuid || c.Entry != uint32(r.NpcGuid>>24)&0xffffff || !c.Present || !c.MapKnown || c.MapId != self.MapId ||
		!c.AliveKnown || !c.Alive || !c.UnitFlagsKnown || c.UnitFlags&(0x80000|0x2000000) != 0 || !c.NpcFlagsKnown || c.NpcFlags == 0 ||
		!c.PositionKnown || c.PositionRevision == 0 || c.MovementFlags&0x080000ff != 0 || c.Trajectory.GetKnown() && (!c.Trajectory.Stopped || c.Trajectory.TransportRelative) ||
		!w.RequestedCreatureStationaryPositionKnown && (!c.MovementFlagsKnown || c.PositionAgeMs > 2000 || c.ObservationAgeMs > 2000) {
		return p, nil, status.Error(codes.FailedPrecondition, "current stationary body and observed interactable NPC are required")
	}
	p = gossipPosition{self: playerPosition(self), npc: position{c.X, c.Y, c.Z, c.Orientation}, npcRevision: c.PositionRevision, mapID: self.MapId}
	var scope *modv1.TransportScope
	if stop != nil {
		i, ok := movementinfo.OwnFrame(stop.Payload, r.SelfGuid)
		if stop.Opcode != opcode.MSGMoveStop || !samePortalCoreVisit(stop.TransportScope, portalObservedWorldScope(w, r.SelfGuid)) ||
			!ok || !movementflags.GroundCompatible(i.Flags, uint32(i.ExtraFlags)) || i.Flags&0xff != 0 || i.FallTime != 0 {
			return p, nil, status.Error(codes.FailedPrecondition, "current known stationary body receipt required")
		}
		p.self = position{i.X, i.Y, i.Z, i.Orientation}
		if s.posKnown && (s.posMap != p.mapID || s.positionRevision != self.PositionRevision || s.pos != p.self) {
			return p, nil, status.Error(codes.FailedPrecondition, "the observed body and its current STOP disagree")
		}
		scope = stop.TransportScope
	} else {
		scope = s.receivedInteractionGround(r.SelfGuid, r.VisitId, w)
	}
	if scope == nil || !finite(p.self) || !finite(p.npc) || distance(p.self, p.npc) > 5 {
		return p, nil, status.Error(codes.FailedPrecondition, "current stationary source within NPC interaction distance required")
	}
	return p, scope, nil
}

func (s *Service) GossipInteract(ctx context.Context, request *actionsv1.GossipRequest) (*actionsv1.GossipObservationResponse, error) {
	if request == nil || request.SessionId == "" || len(request.SessionId) > 128 || request.SelfGuid == 0 || request.VisitId == 0 ||
		len(request.Token) == 0 || len(request.Token) > 128 || !gossip.ValidText(request.GetSelection().GetCode(), 255) || !modcb.ValidGossipInput(opcode.CMSGGossipHello, binary.LittleEndian.AppendUint64(nil, request.NpcGuid)) {
		return nil, status.Error(codes.InvalidArgument, "current session, body, visit, exploration token and creature GUID required")
	}
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	r := proto.Clone(request).(*actionsv1.GossipRequest)
	s.mu.Lock()
	defer s.mu.Unlock()
	g := &s.gossip
	if r.ExpectedRevision != g.state.Revision {
		if proto.Equal(r, g.request) {
			return s.gossipViewLocked(), nil
		}
		return nil, status.Error(codes.Aborted, "gossip operation revision changed")
	}
	if g.state.Revision == math.MaxUint64 || g.state.MenuSequence == math.MaxUint64 {
		return nil, status.Error(codes.ResourceExhausted, "gossip sequence exhausted")
	}
	idle := &actionsv1.IdleInteractionRequest{SessionId: r.SessionId, SelfGuid: r.SelfGuid, VisitId: r.VisitId, Owner: "exploration", Token: r.Token}
	if reason := s.idleInteractionGuardLocked(ctx, idle, s.now()); reason != "" {
		return nil, status.Error(codes.FailedPrecondition, reason)
	}
	opcodeID, payload, err := g.payload(r)
	if err != nil {
		return nil, err
	}
	stop, err := modcb.ReadSettledBodySource(ctx, s.session, r.SessionId, r.SelfGuid)
	if err != nil && status.Code(err) != codes.FailedPrecondition {
		return nil, err
	}
	w, err := s.readWorldSnapshot(ctx, r.NpcGuid)
	if err != nil {
		return nil, err
	}
	p, scope, err := s.gossipPositionLocked(w, r, stop)
	if err != nil {
		return nil, err
	}
	if r.Selection != nil && g.npcPositionRevision != p.npcRevision {
		return nil, status.Error(codes.FailedPrecondition, "the NPC has changed since this conversation")
	}
	clear, err := s.staticLineOfSightLocked(ctx, p.mapID, p.self, p.npc)
	if err != nil || !clear {
		return nil, status.Error(codes.FailedPrecondition, "verified NPC line of sight required")
	}
	w, err = s.readWorldSnapshot(ctx, r.NpcGuid)
	if err != nil {
		return nil, err
	}
	final, source, err := s.gossipPositionLocked(w, r, stop)
	if err != nil {
		return nil, err
	}
	n := flightpathWorldPacketCount(w)
	if n == 0 || final != p || !proto.Equal(scope, source) {
		return nil, status.Error(codes.FailedPrecondition, "NPC or body changed after sight check")
	}
	now := s.now()
	if reason := s.idleInteractionGuardLocked(ctx, idle, now); reason != "" {
		return nil, status.Error(codes.FailedPrecondition, reason)
	}
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	call, cancel := context.WithTimeout(modcb.WithGossipWindow(ctx, n, g.state.MenuSequence), s.interactionUntil.Sub(now))
	defer cancel()
	g.supersedeUnresolvedLocked(r.NpcGuid)
	g.state.Revision++
	op := &actionsv1.GossipOperation{Revision: g.state.Revision, VisitId: r.VisitId, NpcGuid: r.NpcGuid, Phase: "awaiting_menu", Pending: true}
	if r.Selection != nil {
		op.FromMenuSequence = r.Selection.MenuSequence
		op.OptionId = proto.Uint32(r.Selection.GetOptionId())
	}
	g.state.Operation = op
	// The CAS reservation is retained even if the unary response is lost.
	// Only a definite pre-write refusal leaves the original menu selectable.
	if err = s.sendPacketLocked(call, opcodeID, payload, source); err != nil && modcb.PacketWasNotDispatched(err) {
		op.Pending, op.Phase, op.Failure = false, "not_dispatched", boundedPolicyDiagnostic(err.Error(), 240)
		g.request = r
		return s.gossipViewLocked(), nil
	}
	g.request, g.conversationRequest, g.scope, g.npcPositionRevision = r, r, clonePortalScope(source), p.npcRevision
	g.state.Menu = nil
	g.conversation = err == nil
	if err != nil {
		op.TransportUnknown, op.Phase, op.Failure = true, "transport_unknown", boundedPolicyDiagnostic(err.Error(), 240)
	} else {
		op.TransportWritten = true
		if r.Selection == nil {
			g.state.HelloWrites++
		} else {
			g.state.SelectionWrites++
		}
	}
	return s.gossipViewLocked(), nil
}
