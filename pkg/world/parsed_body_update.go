package world

import (
	"context"
	"strings"
	"time"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementflags"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

// Every revision in (from, through] is a separately committed, harmless World
// object update. A skipped revision, physical write, or other incoming movement
// can never join this interval. The session mutex protects these fields.
type parsedBodyUpdates struct {
	receivedCoverage      receivedBodyCoverage
	impulseCoverage       receivedBodyCoverage
	rateCoverage          receivedBodyCoverage
	settledRateCoverage   receivedBodyCoverage
	livingRateCoverage    receivedBodyCoverage
	rateMountRevision     uint64
	rateLivingRevision    uint64
	ratePending           bool
	canFlyPending         bool
	waterWalkPending      bool
	settledWaterWalk      uint64
	through, pending      uint64
	self, follow, settled bodyUpdateRange
	scope                 *modv1.TransportScope
	changed               chan struct{}
	ownerBarrier          uint64
	ownerPositions        []observedOwnerPosition

	// Since the last physical own write, count revisions positively
	// classified as harmless to that body. The World object worker and the
	// socket reader each process their own packets in order, independently.
	ownHarmless, lastObject uint64
	settledChannel          uint64
	settledStun             uint64
	settledPosture          uint64
	rootPosition            uint64
	rootPositionRevision    uint64
	rootScope               *modv1.TransportScope
	rootKnown, rootActive   bool
	rootOrderKnown          bool
	rootOrderCounter        uint32
	stunScope               *modv1.TransportScope
	stunRevision            uint64
	stunKnown, stunActive   bool
	channelRevision         uint64
	channelActive           bool
	channelKnown            bool
	channelScope            *modv1.TransportScope
}

type observedOwnerPosition struct {
	through uint64
	point   movementinfo.FollowPosition
}

type bodyUpdateRange struct {
	from, barrier uint64
	reason        string
	producer      bodyUpdateProducer
}

func (r *bodyUpdateRange) observe(revision uint64, continuous bool, result string, producer bodyUpdateProducer) {
	if result != modcb.BodyUpdateHarmless {
		r.from, r.barrier, r.reason = revision, revision, result
		r.producer = producer
	} else if !continuous {
		r.from = revision - 1
	}
}

const bodyUpdateWait = 200 * time.Millisecond

func sameBodyScope(a, b *modv1.TransportScope) bool {
	if a == nil || b == nil || !a.VisitBound || !b.VisitBound || a.SplineActive || b.SplineActive || a.ConnectionId == "" || a.SelfGuid == 0 || a.VisitRevision == 0 {
		return false
	}
	c := cloneTransportScope(a)
	c.MotionRevision = b.MotionRevision
	return proto.Equal(c, b)
}

func (u *parsedBodyUpdates) signal() {
	if u.changed != nil {
		close(u.changed)
		u.changed = nil
	}
}

func (s *Session) recordParsedBodyUpdate(scope *modv1.TransportScope, result string, positions ...movementinfo.FollowPosition) {
	s.recordBodyUpdate(scope, result, true, positions...)
}

func (s *Session) recordBodyUpdate(scope *modv1.TransportScope, result string, objectUpdate bool, positions ...movementinfo.FollowPosition) {
	producer := bodyUpdateProducer{}
	if objectUpdate {
		producer.class = "object"
	}
	s.recordBodyUpdateProduced(scope, result, objectUpdate, producer, positions...)
}

func (s *Session) recordBodyUpdateProduced(scope *modv1.TransportScope, result string, objectUpdate bool, producer bodyUpdateProducer, positions ...movementinfo.FollowPosition) {
	result, stunState, _ := strings.Cut(result, "|stun_state=")
	result, channelState, _ := strings.Cut(result, "|channel_state=")
	if channelState != "active" && channelState != "idle" && channelState != "unknown" {
		channelState = ""
	}
	if result == modcb.BodyUpdateChannelActive {
		channelState = "active"
	}
	if result == modcb.BodyUpdateChannelIdle {
		channelState = "idle"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	u, current := &s.bodyUpdates, s.transportScopeSnapshot
	if !sameBodyScope(scope, current) || scope.MotionRevision == 0 || scope.MotionRevision > current.MotionRevision {
		return
	}
	if report := s.ownMovementReportSnapshot; report != nil && scope.MotionRevision > report.TransportScope.MotionRevision &&
		(!objectUpdate || scope.MotionRevision > u.lastObject) {
		if result == waterWalkUnchanged {
			u.settledWaterWalk++
		}
		if result == modcb.BodyUpdatePosture {
			u.settledPosture++
		}
		if objectUpdate && result == modcb.BodyUpdateStunState {
			u.settledStun++
		}
		if objectUpdate && (result == modcb.BodyUpdateChannelActive || result == modcb.BodyUpdateChannelIdle) {
			u.settledChannel++
		}
		if objectUpdate {
			u.lastObject = scope.MotionRevision
		}
		if result == modcb.BodyUpdateHarmless || modcb.BodyUpdateIsOwnerOnly(result) {
			u.ownHarmless++
		}
	}
	// A paired mount update changes pace, but does not change the measured
	// point. Previous movement attempts and impulse tracking retain the barrier.
	mount := objectUpdate && result == modcb.BodyUpdateMountState
	// A stationary death and a later revival are each non-displacing life
	// transitions. Both belong only to the stationary rate-ACK coverage.
	living := objectUpdate && (result == modcb.BodyUpdateLivingState || result == modcb.BodyUpdateDeathState)
	if !sameBodyScope(u.rateCoverage.scope, scope) {
		u.rateMountRevision = 0
		u.rateLivingRevision = 0
	}
	rateHarmless := mount || result == modcb.BodyUpdateHarmless || modcb.BodyUpdateIsOwnerOnly(result)
	if u.rateCoverage.observe(scope, objectUpdate, rateHarmless) && mount {
		u.rateMountRevision = scope.MotionRevision
	}
	if result == modcb.BodyUpdateMountState {
		result = modcb.BodyUpdateSelfField
	}
	if result == modcb.BodyUpdateLivingState || result == modcb.BodyUpdateDeathState {
		// Life transitions continue to revoke every gameplay/impulse proof.
		// Only stationary rate-ACK coverage receives the separate positive fact.
		result = modcb.BodyUpdateSelfField
	}
	stun := result == modcb.BodyUpdateStunState
	if stun && stunState != "active" && stunState != "idle" {
		stunState = "unknown"
	}
	channel := result == modcb.BodyUpdateChannelActive || result == modcb.BodyUpdateChannelIdle
	if channelState != "" && (!sameBodyScope(u.channelScope, scope) || scope.MotionRevision > u.channelRevision) {
		u.channelRevision, u.channelActive, u.channelKnown, u.channelScope = scope.MotionRevision, channelState == "active", channelState != "unknown", cloneTransportScope(scope)
	}
	if (stunState == "active" || stunState == "idle" || stunState == "unknown") && (!sameBodyScope(u.stunScope, scope) || scope.MotionRevision > u.stunRevision) {
		u.stunRevision, u.stunKnown, u.stunActive, u.stunScope = scope.MotionRevision, stunState != "unknown", stunState == "active", cloneTransportScope(scope)
	}
	// Preserve separately committed positive receipts even when the other
	// producer has already advanced the latest contiguous range past this one.
	settledHarmless := result == waterWalkUnchanged || result == modcb.BodyUpdateHarmless || modcb.BodyUpdateIsOwnerOnly(result) || result == modcb.BodyUpdatePosture || channel || stun
	u.settledRateCoverage.observe(scope, objectUpdate, mount || settledHarmless)
	if u.livingRateCoverage.observe(scope, objectUpdate, mount || living || settledHarmless) && living {
		u.rateLivingRevision = scope.MotionRevision
	}
	coverageChanged := u.receivedCoverage.observe(scope, objectUpdate, settledHarmless)
	// A confirmed forced trajectory can continue through nonspatial posture,
	// but never borrow settled-only stun/channel/control recovery credit.
	u.impulseCoverage.observe(scope, objectUpdate, result == modcb.BodyUpdateHarmless || modcb.BodyUpdateIsOwnerOnly(result) || result == modcb.BodyUpdatePosture)
	same := sameBodyScope(u.scope, scope)
	if same && scope.MotionRevision <= u.through {
		if coverageChanged {
			u.signal()
		}
		return
	}
	if !same {
		u.self, u.follow, u.settled = bodyUpdateRange{}, bodyUpdateRange{}, bodyUpdateRange{}
	}
	continuous := same && u.through == scope.MotionRevision-1
	if !continuous {
		u.ownerPositions = u.ownerPositions[:0]
		u.ownerBarrier = scope.MotionRevision - 1
	}
	if modcb.BodyUpdateIsOwnerOnly(result) {
		u.recordOwnerMotion(scope.MotionRevision, result, positions)
		if result == modcb.BodyUpdateOwnerTravel {
			result = modcb.BodyUpdateOwnerMovement
		}
	}
	strict := result
	if channel || stun {
		strict = modcb.BodyUpdateSelfField
	}
	u.follow.observe(scope.MotionRevision, continuous, strict, producer)
	if modcb.BodyUpdateIsOwnerOnly(result) {
		result = modcb.BodyUpdateHarmless
	}
	if channel || stun {
		result = modcb.BodyUpdateSelfField
	}
	u.self.observe(scope.MotionRevision, continuous, result, producer)
	if result == modcb.BodyUpdatePosture || result == waterWalkUnchanged || channel || stun {
		result = modcb.BodyUpdateHarmless
	}
	u.settled.observe(scope.MotionRevision, continuous, result, producer)
	u.scope, u.through = cloneTransportScope(scope), scope.MotionRevision
	u.signal()
}

// Preserve every distinct witnessed position since the candidate's own last
// write. Moving away and back must revoke that candidate. Identical stationary
// heartbeats need only their latest revision. Missing history stays a barrier.
func (u *parsedBodyUpdates) recordOwnerMotion(rev uint64, class string, points []movementinfo.FollowPosition) {
	if class != modcb.BodyUpdateOwnerTravel || len(points) == 0 || len(points) > modcb.MaxOwnerPositions {
		u.ownerBarrier = rev
		return
	}
	for _, p := range points {
		if !p.Valid() {
			u.ownerBarrier = rev
			return
		}
		n := len(u.ownerPositions)
		if n != 0 && u.ownerPositions[n-1].point == p {
			u.ownerPositions[n-1].through = rev
			continue
		}
		if n == modcb.MaxOwnerPositions {
			u.ownerBarrier = max(u.ownerBarrier, u.ownerPositions[0].through)
			copy(u.ownerPositions, u.ownerPositions[1:])
			u.ownerPositions = u.ownerPositions[:n-1]
		}
		u.ownerPositions = append(u.ownerPositions, observedOwnerPosition{rev, p})
	}
}

func (u *parsedBodyUpdates) ownerStayedNear(after uint64, anchor movementinfo.FollowPosition) bool {
	if u.ownerBarrier > after {
		return false
	}
	observed := false
	for _, p := range u.ownerPositions {
		if p.through > after {
			if !p.point.WithinDestination(anchor) {
				return false
			}
			observed = true
		}
	}
	return observed
}

// An empty reason qualifies the original physical source. A pending callback
// may justify waiting before the final socket drain, never after that drain.
func (s *Session) bodyProofLocked(ctx context.Context, before, current *modv1.TransportScope) (reason string, pending bool) {
	if s.bodyUpdates.waterWalkPending {
		return "own_water_walk_ack_pending", false
	}
	if s.bodyUpdates.canFlyPending {
		return "own_can_fly_ack_pending", false
	}
	if s.bodyUpdates.ratePending && !isOwnJumpTail(ctx) {
		return "own_movement_rate_ack_pending", false
	}
	reason, pending = s.poseProofLocked(ctx, before, current)
	// Protocol ACKs call poseProofLocked directly. A new gameplay selection
	// and its final socket check additionally require positive channel idle.
	if reason == "" && modsession.IsSettledBodySource(ctx) && sameBodyScope(s.bodyUpdates.channelScope, current) && (!s.bodyUpdates.channelKnown || s.bodyUpdates.channelActive) {
		if !s.bodyUpdates.channelKnown {
			return modcb.BodyUpdateChannelUnknown, false
		}
		return modcb.BodyUpdateChannelActive, false
	}
	if reason == "" && modsession.IsSettledBodySource(ctx) && !s.bodyUpdates.stationaryControlClear(current) {
		return "own_control_not_cleared", false
	}
	return reason, pending
}

func (u *parsedBodyUpdates) stationaryControlClear(current *modv1.TransportScope) bool {
	return (!sameBodyScope(u.stunScope, current) || u.stunKnown && !u.stunActive) && (!sameBodyScope(u.rootScope, current) || u.rootKnown && !u.rootActive)
}

// Physical pose continuity is also needed to answer the realm while a speed
// order is pending. Gameplay uses bodyProofLocked, which requires its ACK.
func (s *Session) poseProofLocked(ctx context.Context, before, current *modv1.TransportScope) (reason string, pending bool) {
	if s.state.Status != InWorld || current.GetSelfGuid() != s.state.Character.GUID || !sameBodyScope(before, current) ||
		!proto.Equal(s.transportScopeSnapshot, current) || before.MotionRevision > current.MotionRevision {
		return "body_or_visit_changed", false
	}
	if h, watched := modsession.RouteHull(ctx); watched && s.routeHulls.waitingFor(h.GUID) {
		return modcb.BodyUpdateMissing, true
	}
	if before.MotionRevision == current.MotionRevision {
		return "", false
	}
	u := &s.bodyUpdates
	same := sameBodyScope(u.scope, current)
	r := u.proofRange(ctx, before)
	// Every revision must have a positive non-spatial receipt from this exact
	// stationary write. No missing, displaced or unknown event can fill a gap.
	if modsession.IsSettledBodySource(ctx) && same && u.stationaryControlClear(current) &&
		s.ownMovementReportSnapshot.GetOpcode() == opcode.MSGMoveStop && proto.Equal(s.ownMovementReportSnapshot.GetTransportScope(), before) &&
		u.settledStun+u.rootPosition > 0 && u.ownHarmless+u.settledChannel+u.settledStun+u.settledPosture+u.settledWaterWalk+u.rootPosition == current.MotionRevision-before.MotionRevision {
		return "", false
	}

	if same && r.barrier > before.MotionRevision {
		return r.reason, false
	}
	if same && u.through == current.MotionRevision && r.from <= before.MotionRevision {
		return "", false
	}
	// World can deliver an earlier harmless object update after the socket
	// classified a later owner heartbeat. The counted receipts still cover
	// every revision since this exact physical STOP, including validated
	// non-displacing posture receipts and NPC prewrite.
	if modsession.IsSettledBodySource(ctx) && s.ownMovementReportSnapshot.GetOpcode() == opcode.MSGMoveStop &&
		proto.Equal(s.ownMovementReportSnapshot.GetTransportScope(), before) && u.ownHarmless+u.settledChannel+u.settledPosture+u.settledWaterWalk == current.MotionRevision-before.MotionRevision {
		return "", false
	}
	if u.pending == current.MotionRevision && (!same || u.through < current.MotionRevision) {
		return modcb.BodyUpdateMissing, true
	}
	// A current received own body is not an old client movement attempt.
	// Require its exact original scope and every intervening revision's positive
	// classification; current channel/control and physical checks still follow.
	if modsession.IsSettledBodySource(ctx) && proto.Equal(s.parsedOwnPose.GetTransportScope(), before) && u.receivedCoverage.covers(before, current) {
		return "", false
	}
	return unobservedBodyUpdate, false
}

const unobservedBodyUpdate = "intervening_motion_or_unobserved_update"

// Call after poseProofLocked has checked the body, visit and revision order.
// Every counted revision was positively classified as harmless to self since
// this original write. A replacement report resets the counter.
func (s *Session) writtenSelfReceiptsLocked(report *modv1.WorldPacket, current *modv1.TransportScope) bool {
	return report != nil && report == s.ownMovementReportSnapshot &&
		s.bodyUpdates.ownHarmless == current.MotionRevision-report.TransportScope.MotionRevision
}

func (u *parsedBodyUpdates) mountPositionCovered(before, current *modv1.TransportScope, stationary bool) bool {
	if before.GetMotionRevision() >= u.rateMountRevision {
		return false
	}
	if stationary {
		return u.settledRateCoverage.covers(before, current)
	}
	return u.rateCoverage.covers(before, current)
}

// This exception belongs only to rateBodySourceReason. It does not participate
// in poseProofLocked, general settled inputs, or impulse position coverage.
func (u *parsedBodyUpdates) livingRatePositionCovered(before, current *modv1.TransportScope) bool {
	return before.GetMotionRevision() < u.rateLivingRevision && u.livingRateCoverage.covers(before, current)
}

// A pending non-displacing rate cannot cancel a previously verified server
// impulse. Gameplay still requires bodyProof and the completed rate ACK.
func (s *Session) protocolPoseRefusal(ctx context.Context, before, current *modv1.TransportScope) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	reason, _ := s.poseProofLocked(ctx, before, current)
	if reason == "" {
		return ""
	}
	return ratePoseReasonLabel(reason) + s.bodyProofProducerDiagnosticLocked(ctx, before, current, reason)
}

func (s *Session) bodyProof(ctx context.Context, before, current *modv1.TransportScope) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	reason, _ := s.bodyProofLocked(ctx, before, current)
	return reason
}

func (s *Session) waitBodyProof(ctx context.Context, before, current *modv1.TransportScope, deadline time.Time) (waited bool) {
	for time.Now().Before(deadline) {
		s.mu.Lock()
		_, pending := s.bodyProofLocked(ctx, before, current)
		if !pending {
			s.mu.Unlock()
			return waited
		}
		if s.bodyUpdates.changed == nil {
			s.bodyUpdates.changed = make(chan struct{})
		}
		ch := s.bodyUpdates.changed
		s.mu.Unlock()
		waited = true
		timer := time.NewTimer(time.Until(deadline))
		select {
		case <-ctx.Done():
			timer.Stop()
			return true
		case <-timer.C:
			return true
		case <-ch:
			timer.Stop()
		}
	}
	return waited
}

func (s *Session) bodyInputReport(ctx context.Context, id string) (*modv1.WorldPacket, string) {
	deadline := time.Now().Add(bodyUpdateWait)
	s.mu.RLock()
	original := s.ownMovementReportSnapshot
	s.mu.RUnlock()
	for {
		s.mu.RLock()
		report, scope := s.ownMovementReportSnapshot, s.transportScopeSnapshot
		if ctx.Err() != nil || report == nil || report != original || id != "" && id != s.ownMovementAttemptSnapshot {
			s.mu.RUnlock()
			return nil, "exact_write_unavailable"
		}
		if modsession.IsSettledBodySource(ctx) {
			i, ok := movementinfo.OwnFrame(report.Payload, scope.GetSelfGuid())
			if id != "" || report.Opcode != opcode.MSGMoveStop || !ok || !(i.BodyWaterEntry(false) || movementflags.GroundCompatible(i.Flags, uint32(i.ExtraFlags)) && i.Flags&0x1ff == 0) {
				s.mu.RUnlock()
				return nil, "settled_stop_unavailable"
			}
		}
		reason, pending := s.bodyProofLocked(ctx, report.TransportScope, scope)
		// Only the fresh settled-source read above accepts this exact STOP
		// as a starting position. Recheck outstanding orders, control and
		// channel at the current scope before handing its original bytes back.
		if modsession.IsSettledBodySource(ctx) && (reason == modcb.BodyUpdateSelfField || reason == unobservedBodyUpdate) &&
			s.bodyUpdates.mountPositionCovered(report.TransportScope, scope, true) {
			reason, pending = s.bodyProofLocked(ctx, scope, scope)
		}
		// Factual reads by the original writer can recover after the socket
		// classified an owner's heartbeat ahead of an earlier World callback.
		// Every intervening revision must have independently cleared self.
		// New movement still goes through its ordinary dispatch checks.
		if reason == unobservedBodyUpdate && id != "" && modsession.IsSelfBodyInput(ctx) &&
			s.writtenSelfReceiptsLocked(report, scope) {
			reason = ""
		}
		if reason == "" {
			packet := proto.Clone(report).(*modv1.WorldPacket)
			s.mu.RUnlock()
			return packet, ""
		}
		diagnosticReason, producerReason := reason, reason
		if reason == "own_movement_rate_ack_pending" {
			producerReason, _ = s.poseProofLocked(ctx, report.TransportScope, scope)
			label := "ready"
			if producerReason != "" {
				label = ratePoseReasonLabel(producerReason)
			}
			diagnosticReason += " report_pose=" + label
		}
		diagnosticReason += s.bodyProofProducerDiagnosticLocked(ctx, report.TransportScope, scope, producerReason)
		s.mu.RUnlock()
		if !pending || !time.Now().Before(deadline) {
			return nil, diagnosticReason
		}
		s.waitBodyProof(ctx, report.TransportScope, scope, deadline)
	}
}
