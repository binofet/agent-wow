package buddyactions

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"math/bits"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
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

// One monotonic CAS slot avoids an unbounded request-ID history. An exact
// retry reads its reserved operation; a stale revision never writes again.
// Policy reload, lease expiry and elapsed time do not erase uncertain sends.
type flightpathTracker struct {
	revision                     uint64
	request                      *actionsv1.FlightpathQueryRequest
	operation                    *actionsv1.FlightpathOperation
	expectLearning               bool
	arrivalReplyScope            *modv1.TransportScope
	certifiedArrivalMenuRevision uint64
	naturalNpcRevision           uint64
	superseded                   []*actionsv1.FlightpathOperation
	// ambiguousNpc: a superseded query possibly reached this flightmaster, so
	// its next reply may answer either query.
	ambiguousNpc uint64
}

const maxSupersededFlightpath = 16

// supersedeLocked ends an unresolved query's custody when Lua makes a new
// distinct press. Its facts stay on its own record; it is never replayed.
func (f *flightpathTracker) supersedeLocked(next uint64) {
	op := f.operation
	f.ambiguousNpc = 0
	if !op.GetPending() {
		return
	}
	old := proto.Clone(op).(*actionsv1.FlightpathOperation)
	old.Pending, old.Phase = false, "superseded_unresolved"
	f.superseded = append(f.superseded, old)
	if n := len(f.superseded); n > maxSupersededFlightpath {
		f.superseded = f.superseded[n-maxSupersededFlightpath:]
	}
	if old.NpcGuid == next && (old.TransportWritten || old.TransportUnknown) {
		f.ambiguousNpc = next
	}
}

// settleLocked records a reply on the current query, marking it ambiguous
// when a superseded query to the same NPC may be the one answered.
func (f *flightpathTracker) settleLocked(op *actionsv1.FlightpathOperation) {
	if f.ambiguousNpc != 0 && f.ambiguousNpc == op.NpcGuid {
		op.CorrelationAmbiguous = true
	}
	f.ambiguousNpc = 0
}

func (s *Service) flightpathObservationLocked() *actionsv1.FlightpathObservationResponse {
	out := &actionsv1.FlightpathObservationResponse{
		SessionId: s.sessionID, SelfGuid: s.selfGUID, VisitId: s.encounterVisit.revision,
		Revision: s.flightpath.revision, VisitBound: !s.closed && s.encounterVisit.bound,
	}
	if s.flightpath.operation != nil {
		out.Operation = proto.Clone(s.flightpath.operation).(*actionsv1.FlightpathOperation)
	}
	for _, op := range s.flightpath.superseded {
		out.SupersededQueries = append(out.SupersededQueries, proto.Clone(op).(*actionsv1.FlightpathOperation))
	}
	s.flightpathActivationObservationLocked(out)
	return out
}

// This read neither queries the realm nor expires an unresolved operation.
func (s *Service) FlightpathObservation(ctx context.Context, _ *emptypb.Empty) (*actionsv1.FlightpathObservationResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reconcileFlightpathTransferLocked(ctx)
	return s.flightpathObservationLocked(), nil
}

func (s *Service) flightpathOperationCurrentLocked(op *actionsv1.FlightpathOperation) bool {
	return op != nil && !s.closed && op.SessionId == s.sessionID && op.SelfGuid == s.selfGUID &&
		s.encounterVisit.bound && op.VisitId != 0 && op.VisitId == s.encounterVisit.revision
}

func (s *Service) flightpathQueryBodyReasonLocked(r *actionsv1.FlightpathQueryRequest, w *worldv1.SnapshotResponse) string {
	if r.NaturalLandingRevision != 0 {
		if !s.naturalTaxiLandingLocked(r.ActivationRevision, r.NaturalLandingRevision, w) {
			return "natural_taxi_landing_changed"
		}
		return ""
	}
	flags := w.GetSelf().GetUnitFlags()
	if r.Mode == "status" || r.Mode == "discover" {
		// A stationary ordinary rider can speak to a currently witnessed
		// flightmaster. Paid departures still require an ordinary unmounted body.
		flags = s.groundTravelUnitFlags(w.GetSelf())
	}
	return safeQuestCharacterFlags(w, r.SelfGuid, movementflags.GroundCompatible, flags)
}

func (s *Service) flightpathQueryGuardLocked(ctx context.Context, r *actionsv1.FlightpathQueryRequest, w *worldv1.SnapshotResponse, now time.Time, ground flightpathGroundProof) string {
	stop := ground.stop
	if ctx.Err() != nil {
		return "flightpath_query_canceled"
	}
	if s.sessionID != r.SessionId || s.selfGUID != r.SelfGuid || !s.matchesCurrentEncounterVisitLocked(w) || w.VisitRevision != r.VisitId {
		return "flightpath_body_or_visit_changed"
	}
	if !s.ownsFlightpathQuery(r) || s.interactionUntil.Sub(now) < time.Second {
		return "flightpath_exploration_lease_changed_or_expiring"
	}
	if r.Mode == "arrival" && s.flightpathActivation.operation.GetCurrentSegment() != nil {
		binding := s.idleInteraction
		if binding.sessionID != r.SessionId || binding.selfGUID != r.SelfGuid || binding.visit != r.VisitId || binding.token != r.Token {
			return "flightpath_adopted_arrival_current_idle_parent_lease_required"
		}
	}
	if s.state.Moving || s.bodyMoving || s.state.MotionUnconfirmed || s.clientControlLost || s.clientControlRestoring ||
		s.state.CastPending || s.state.AutoAttackRequested || s.state.AutoAttacking || s.state.AutoAttackUnconfirmed ||
		s.autoTarget != 0 || s.autoStopping || s.encounterSwing.target != 0 || s.state.Traveling || s.questApproaching ||
		s.state.Practicing || s.fargodeep.active || s.recovery.state.Active {
		return "flightpath_other_body_action_pending"
	}
	if reason := s.flightpathQueryBodyReasonLocked(r, w); reason != "" {
		return "flightpath_" + reason
	}
	self := w.Self
	natural := r.NaturalLandingRevision != 0
	if !natural && (ground.source == nil && self.PositionAgeMs > 2000 || self.MovementFlags&0xff != 0) || !self.ChannelSpellKnown ||
		!self.ChannelObjectKnown || self.ChannelSpellId != 0 || self.ChannelObjectGuid != 0 {
		return "flightpath_stationary_current_unchanneled_body_required"
	}
	if !natural && (!s.posKnown || !finite(s.pos) || s.posMap != self.MapId || s.positionRevision != self.PositionRevision) {
		return "flightpath_client_position_changed"
	}
	if ground.source != nil && stop == nil && (s.posEstimated || s.pos != playerPosition(self)) {
		return "flightpath_received_stationary_position_changed"
	}
	if stop != nil {
		npc := w.GetRequestedCreature()
		if w.Self.PositionInferred || r.Mode == "arrival" ||
			stop.Opcode != opcode.MSGMoveStop || !samePortalCoreVisit(stop.TransportScope, portalObservedWorldScope(w, r.SelfGuid)) ||
			npc.GetGuid() != r.NpcGuid || !w.GetRequestedCreatureStationaryPositionKnown() {
			return "flightpath_ground_arrival_or_flightmaster_changed"
		}
		i, ok := movementinfo.OwnFrame(stop.Payload, r.SelfGuid)
		if !ok || !movementflags.GroundCompatible(i.Flags, uint32(i.ExtraFlags)) || i.Flags&0xff != 0 ||
			i.FallTime != 0 || (position{i.X, i.Y, i.Z, i.Orientation}) != s.pos {
			return "flightpath_written_ground_stop_does_not_match_client_position"
		}
	}
	if len(w.NearbyCreatures) > 32 || len(w.QuestGivers) > 64 || len(w.LootableCorpses) > 64 {
		return "flightpath_world_observation_bounds"
	}
	entry := uint32(r.NpcGuid >> 24 & 0xffffff)
	var seen *worldv1.CreatureState
	for _, group := range [][]*worldv1.CreatureState{{w.RequestedCreature}, w.NearbyCreatures, w.QuestGivers, w.LootableCorpses, {w.OwnerTarget}} {
		for _, npc := range group {
			if npc == nil || npc.Guid != r.NpcGuid {
				continue
			}
			p := position{npc.X, npc.Y, npc.Z, npc.Orientation}
			if npc.Entry != entry || !npc.Present || !npc.MapKnown || npc.MapId != self.MapId || !npc.PositionKnown ||
				!natural && ground.source == nil && (npc.PositionAgeMs > 2000 || npc.ObservationAgeMs > 2000) || npc.PositionRevision == 0 || !finite(p) ||
				!npc.AliveKnown || !npc.Alive || !npc.HealthKnown || npc.Health == 0 || !npc.UnitFlagsKnown ||
				npc.NpcFlags&0x2000 == 0 || npc.UnitFlags&0x80000 != 0 || npc.MovementFlags&0x080000ff != 0 ||
				npc.Trajectory != nil && npc.Trajectory.Known && (!npc.Trajectory.Stopped || npc.Trajectory.TransportRelative) {
				return "flightpath_actual_stationary_flightmaster_required"
			}
			if natural {
				if !npc.StationaryPositionKnown || !(distance(naturalTaxiReference(w), p) <= naturalTaxiInteractionRange(w, npc)) {
					return "flightpath_natural_landing_flightmaster_out_of_range"
				}
			} else if !(distance(s.pos, p) <= 5 && math.Abs(float64(s.pos.z-p.z)) <= 2.5) {
				return "flightpath_flightmaster_out_of_range"
			}
			if seen != nil && (seen.PositionRevision != npc.PositionRevision ||
				seen.X != npc.X || seen.Y != npc.Y || seen.Z != npc.Z || seen.Orientation != npc.Orientation) {
				return "flightpath_flightmaster_views_disagree"
			}
			seen = npc
		}
	}
	if seen == nil {
		return "flightpath_flightmaster_not_observed"
	}
	if natural {
		s.flightpath.naturalNpcRevision = seen.PositionRevision
	}
	return ""
}

type flightpathGroundProof struct {
	source *modv1.TransportScope
	stop   *modv1.WorldPacket
}

// A received stationary image is a distinct possible source for a free query.
// It supplies no estimated position, movement receipt or paid departure.
func (s *Service) receivedFlightmasterGround(r *actionsv1.FlightpathQueryRequest, w *worldv1.SnapshotResponse) *modv1.TransportScope {
	if r.Mode != "status" && r.Mode != "discover" || w.GetRequestedCreature().GetGuid() != r.NpcGuid || !w.GetRequestedCreatureStationaryPositionKnown() {
		return nil
	}
	return s.receivedInteractionGround(r.SelfGuid, r.VisitId, w)
}

func (s *Service) receivedInteractionGround(selfGUID, visit uint64, w *worldv1.SnapshotResponse) *modv1.TransportScope {
	if s.state.Moving || s.state.MotionUnconfirmed || !s.matchesCurrentEncounterVisitLocked(w) || w.VisitRevision != visit {
		return nil
	}
	self, raw := w.Self, w.GetSelfMovementFacts()
	current := portalObservedWorldScope(w, selfGUID)
	if self == nil || !self.PositionKnown || self.PositionInferred || s.posEstimated && s.posMap == self.MapId && s.positionRevision == self.PositionRevision || !raw.GetKnown() || raw.Revision == 0 ||
		raw.SelfGuid != selfGUID || raw.VisitRevision != visit || !raw.MapKnown || raw.MapId != self.MapId ||
		!samePortalCoreVisit(raw.TransportScope, current) || raw.TransportScope.MotionRevision == 0 || raw.TransportScope.MotionRevision > current.MotionRevision {
		return nil
	}
	i, n, err := movementinfo.DecodePrefix(raw.WireImage)
	if err != nil || n != len(raw.WireImage) || !i.AllFinite() || !movementflags.GroundCompatible(i.Flags, uint32(i.ExtraFlags)) || i.Flags&0xff != 0 || i.FallTime != 0 ||
		(position{i.X, i.Y, i.Z, i.Orientation}) != playerPosition(self) {
		return nil
	}
	return raw.TransportScope
}

// The realm need not echo ordinary ground movement or refresh a stationary
// spawn. A departure can use the body's last written STOP and a final World
// read of that exact NPC. Arrival settlement has its own observed spline proof.
func (s *Service) flightpathGroundObservationLocked(ctx context.Context, r *actionsv1.FlightpathQueryRequest, w *worldv1.SnapshotResponse) (context.Context, *worldv1.SnapshotResponse, flightpathGroundProof, string) {
	if r.Mode == "arrival" {
		return ctx, w, flightpathGroundProof{}, ""
	}
	npc := w.GetRequestedCreature()
	surface := s.hasSurfaceBodyAt(w)
	if npc.GetGuid() != r.NpcGuid || !w.GetRequestedCreatureStationaryPositionKnown() {
		if surface {
			return ctx, nil, flightpathGroundProof{}, "flightpath_ground_arrival_or_flightmaster_changed"
		}
		return ctx, w, flightpathGroundProof{}, ""
	}
	if !surface && w.GetSelf().GetPositionAgeMs() <= 2000 && npc.PositionAgeMs <= 2000 && npc.ObservationAgeMs <= 2000 {
		return ctx, w, flightpathGroundProof{}, ""
	}
	var stop *modv1.WorldPacket
	var err error
	if surface {
		stop, err = s.currentSurfaceReportLocked(ctx, w)
	} else {
		stop, err = modcb.ReadSettledBodySource(ctx, s.session, r.SessionId, r.SelfGuid)
	}
	if err != nil && (surface || status.Code(err) != codes.FailedPrecondition || s.receivedFlightmasterGround(r, w) == nil) {
		return ctx, nil, flightpathGroundProof{}, "flightpath_written_ground_stop_unavailable"
	}
	final, err := s.snapshot(ctx, r.NpcGuid)
	if err != nil {
		return ctx, nil, flightpathGroundProof{}, "flightpath final world observation unavailable"
	}
	if surface && !s.surfaceInteractionStopMatches(final, stop) {
		return ctx, nil, flightpathGroundProof{}, "flightpath_written_ground_stop_does_not_match_client_position"
	}
	ground := flightpathGroundProof{stop: stop, source: stop.GetTransportScope()}
	if stop == nil {
		ground.source = s.receivedFlightmasterGround(r, final)
		if ground.source == nil || !proto.Equal(ground.source, w.GetSelfMovementFacts().GetTransportScope()) {
			return ctx, nil, flightpathGroundProof{}, "flightpath_received_stationary_body_changed"
		}
	}
	ctx, reason := flightpathCountedWorld(ctx, final)
	return ctx, final, ground, reason
}

func flightpathWorldPacketCount(final *worldv1.SnapshotResponse) uint64 {
	n, overflow := bits.Add64(final.ObservedPackets, final.IgnoredPackets, 0)
	n, overflow2 := bits.Add64(n, final.MalformedPackets, 0)
	if overflow != 0 || overflow2 != 0 || n == math.MaxUint64 {
		return 0
	}
	return n
}

func flightpathCountedWorld(ctx context.Context, final *worldv1.SnapshotResponse) (context.Context, string) {
	n := flightpathWorldPacketCount(final)
	if n == 0 {
		return ctx, "flightpath_world_packet_sequence_unavailable"
	}
	return modcb.WithFlightpathWorldPackets(ctx, n), ""
}

func (s *Service) QueryFlightpath(ctx context.Context, request *actionsv1.FlightpathQueryRequest) (*actionsv1.FlightpathObservationResponse, error) {
	ctx = modcb.ForwardPolicySpell(ctx)
	if request == nil || request.SessionId == "" || len(request.SessionId) > 128 || request.SelfGuid == 0 || request.VisitId == 0 ||
		request.Token == "" || len(request.Token) > 128 || request.NpcGuid>>48 != 0xf130 || request.NpcGuid&0xffffff == 0 ||
		(request.Mode != "status" && request.Mode != "discover" && request.Mode != "arrival") ||
		(request.Mode == "arrival" && (request.ActivationRevision == 0 || (request.CompletionRevision == 0) == (request.NaturalLandingRevision == 0))) ||
		(request.Mode != "arrival" && (request.ActivationRevision != 0 || request.CompletionRevision != 0 || request.NaturalLandingRevision != 0)) ||
		request.Opportunity != nil && (request.Mode == "arrival" || request.Opportunity.Guid != request.NpcGuid || request.Opportunity.PositionRevision == 0) {
		return nil, status.Error(codes.InvalidArgument, "exact session body visit exploration token flightmaster and query mode required")
	}
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	r := proto.Clone(request).(*actionsv1.FlightpathQueryRequest)
	s.mu.Lock()
	defer s.mu.Unlock()
	f := &s.flightpath
	if r.ExpectedRevision != f.revision {
		if f.request != nil && proto.Equal(r, f.request) {
			return s.flightpathObservationLocked(), nil
		}
		return nil, status.Error(codes.Aborted, "flightpath query revision changed")
	}
	if r.Mode == "arrival" {
		if !s.flightpathAcceptedCurrentLocked(r.ActivationRevision) {
			return nil, status.Error(codes.FailedPrecondition, "current accepted activation and actual acceptance scope required")
		}
		if r.NaturalLandingRevision != 0 && f.operation.GetActivationRevision() == r.ActivationRevision &&
			f.operation.GetNaturalLandingRevision() == r.NaturalLandingRevision && (f.operation.TransportWritten || f.operation.TransportUnknown) {
			return nil, status.Error(codes.FailedPrecondition, "natural landing menu already attempted")
		}
	} else if a := s.flightpathActivation.operation; a.GetPending() && !s.flightpathActivationUncertainLocked() {
		// An accepted flight is a known live booking; its menu custody stays.
		return nil, status.Error(codes.FailedPrecondition, "flightpath activation remains unsettled; its menu custody is retained")
	}
	if f.revision == math.MaxUint64 {
		return nil, status.Error(codes.ResourceExhausted, "flightpath revision exhausted")
	}
	if r.SessionId != s.sessionID || r.SelfGuid != s.selfGUID || !s.encounterVisit.bound ||
		r.VisitId != s.encounterVisit.revision || !s.ownsFlightpathQuery(r) {
		return nil, status.Error(codes.FailedPrecondition, "current body visit and owned exploration token required")
	}
	expectLearning := false
	activation := s.flightpathActivation.operation
	var baselineActivation *actionsv1.FlightpathActivationOperation
	if r.Mode == "arrival" {
		baselineActivation = proto.Clone(activation).(*actionsv1.FlightpathActivationOperation)
	}
	if r.Mode == "discover" {
		prior := f.operation
		if !s.flightpathOperationCurrentLocked(prior) || prior.NpcGuid != r.NpcGuid ||
			(!prior.StatusKnown && !prior.Learned && !prior.MenuKnown) {
			return nil, status.Error(codes.FailedPrecondition, "current matching flightmaster status or menu baseline required")
		}
		expectLearning = prior.StatusKnown && !prior.NodeKnown
	}
	// Reserve before callbacks as well as transport. A known refusal after
	// reservation remains inspectable if the unary reply is lost; it cannot be
	// confused with an uncertain game send by the existing task-call ledger.
	if r.Mode != "arrival" {
		s.supersedeUncertainActivationLocked()
	}
	f.supersedeLocked(r.NpcGuid)
	f.revision++
	f.request, f.expectLearning = r, expectLearning
	f.arrivalReplyScope = nil
	f.naturalNpcRevision = 0
	f.operation = &actionsv1.FlightpathOperation{Revision: f.revision, SessionId: r.SessionId, SelfGuid: r.SelfGuid,
		VisitId: r.VisitId, NpcGuid: r.NpcGuid, Mode: r.Mode, Pending: true, Phase: "reserved"}
	if r.Mode == "arrival" {
		f.operation.ActivationRevision, f.operation.CompletionRevision, f.operation.NaturalLandingRevision = r.ActivationRevision, r.CompletionRevision, r.NaturalLandingRevision
	}
	op := f.operation
	refuse := func(reason string) (*actionsv1.FlightpathObservationResponse, error) {
		op.Pending, op.Phase, op.Error = false, "not_dispatched", boundedPolicyDiagnostic(reason, 240)
		return s.flightpathObservationLocked(), nil
	}
	// Finish World, position conversion and clock callbacks before the final
	// pure admission checks. No dependency lookup follows admission.
	w, err := s.snapshot(ctx, r.NpcGuid)
	if err != nil {
		return refuse("flightpath world observations unavailable: " + err.Error())
	}
	ctx, w, ground, reason := s.flightpathGroundObservationLocked(ctx, r, w)
	if reason != "" {
		return refuse(reason)
	}
	if reason := s.flightpathQueryBodyReasonLocked(r, w); reason != "" {
		return refuse("flightpath_" + reason)
	}
	if r.Opportunity != nil && !s.currentFlightmasterLocked(w, r.Opportunity) {
		return refuse("observed_flightmaster_or_owner_intent_changed")
	}
	if r.NaturalLandingRevision == 0 && !s.refreshPositionLocked(w) {
		return refuse("flightpath_client_position_changed")
	}
	now := s.now()
	if reason := s.flightpathQueryGuardLocked(ctx, r, w, now, ground); reason != "" {
		return refuse(reason)
	}
	if r.Mode == "arrival" {
		if r.NaturalLandingRevision == 0 {
			if reason := s.flightpathRetiredWorldReasonLocked(r.ActivationRevision, r.CompletionRevision, w); reason != "" {
				return refuse(reason)
			}
		} else {
			ctx, reason = flightpathCountedWorld(ctx, w)
			if reason != "" {
				return refuse(reason)
			}
		}
		if s.flightpathActivation.operation != activation || !proto.Equal(activation, baselineActivation) {
			return refuse("flightpath_arrival_activation_changed")
		}
		op.TransportScope = cloneFlightpathScope(w.SelfMotionAuthority.TransportScope)
	}
	if f.revision != op.Revision || f.operation != op || f.request != r || !op.Pending {
		return nil, status.Error(codes.Aborted, "flightpath query changed before transport")
	}
	op.Phase = "requested"
	payload := make([]byte, 8)
	binary.LittleEndian.PutUint64(payload, r.NpcGuid)
	opcodeID := uint32(opcode.CMSGTaxinodeStatusQuery)
	if r.Mode == "discover" || r.Mode == "arrival" {
		opcodeID = opcode.CMSGTaxiqueryavailablenodes
	}
	packetScope := ground.source
	if r.NaturalLandingRevision != 0 {
		packetScope = cloneFlightpathScope(op.TransportScope)
		packetScope.TaxiArrivalQueryRevision = op.Revision
	}
	if err := s.sendPacketLocked(ctx, opcodeID, payload, packetScope); err != nil {
		op.Error = boundedPolicyDiagnostic(err.Error(), 240)
		if modcb.PacketWasNotDispatched(err) {
			op.Pending = false
			op.Phase = "not_dispatched"
		} else {
			op.TransportUnknown = true
			op.Phase = "transport_unknown"
		}
	} else {
		op.TransportWritten = true
	}
	return s.flightpathObservationLocked(), nil
}

// Only one reserved, still-current operation can consume a reply. Unsolicited,
// foreign-NPC or old-visit packets cannot authorize another request. The
// identity-free learning notice alone never produces a node ID or menu.
func (s *Service) flightpathPacketLocked(opcodeID uint32, payload []byte, scopes ...*modv1.TransportScope) (bool, error) {
	op := s.flightpath.operation
	current := s.flightpathOperationCurrentLocked(op) && op.Pending &&
		(op.Phase == "requested" || op.Phase == "transport_unknown")
	switch opcodeID {
	case opcode.SMSGTaxinodeStatus:
		npc, known, err := decodeFlightpathStatus(payload)
		if err != nil {
			return true, err
		}
		if !current || npc != op.NpcGuid {
			return true, nil
		}
		if op.Mode == "arrival" {
			return true, nil
		}
		op.StatusKnown, op.NodeKnown = true, known
		s.flightpath.settleLocked(op)
		if op.Mode == "status" {
			op.Pending = false
			op.Phase = "status_observed"
		} else if s.flightpath.expectLearning && known && op.LearningNoticeObserved {
			op.Learned = true
			op.Pending = false
			op.Phase = "learned"
		}
		return true, nil
	case opcode.SMSGNewTaxiPath:
		if len(payload) != 0 {
			return true, errors.New("taxi learning notice must be empty")
		}
		if current && op.Mode == "discover" && s.flightpath.expectLearning {
			op.LearningNoticeObserved = true
			if op.StatusKnown && op.NodeKnown {
				op.Learned = true
				op.Pending = false
				op.Phase = "learned"
			}
		}
		return true, nil
	case opcode.SMSGShowtaxinodes:
		npc, source, nodes, err := decodeFlightpathMenu(payload)
		if err != nil {
			return true, err
		}
		var scope *modv1.TransportScope
		if len(scopes) != 0 {
			scope = scopes[0]
		}
		arrival := current && op.Mode == "arrival" && s.flightpathArrivalReplyScopeLocked(op, scope)
		if current && npc == op.NpcGuid && (op.Mode == "discover" || arrival) {
			op.MenuKnown, op.SourceNode, op.KnownNodes = true, source, nodes
			s.flightpath.settleLocked(op)
			op.Pending = false
			op.Phase = "menu_observed"
			if arrival {
				s.flightpath.arrivalReplyScope = cloneFlightpathScope(scope)
			}
		}
		return true, nil
	}
	return false, nil
}
