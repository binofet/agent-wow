package buddyactions

import (
	"context"
	"math"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type ownedTargetStrideKey struct{}

type ownedTargetStride struct {
	ctx                          context.Context
	speed                        float64
	request                      *actionsv1.ApproachTargetRequest
	owner                        movementOwner
	rawRevision, writtenRevision uint64
	target                       position
	epoch                        uint64
	writerUntil, started         time.Time
	minimumElapsed               time.Duration
	wasProtected                 bool
}

func (b *ownedTargetStride) ownsMotion(s *Service) bool {
	r := b.request
	return r != nil && s.targetMovement.strideRequest == r && !s.closed && s.sessionID == r.SessionId && s.selfGUID == r.SelfGuid &&
		s.encounterVisit.bound && s.encounterVisit.revision == r.VisitId && s.positionRevision == b.rawRevision &&
		s.posRevision == b.writtenRevision && !s.state.MotionUnconfirmed && !s.bodyMoving &&
		(s.movementOwner.token == b.owner.token || s.movementOwner.token == "" && s.movementOwner.revision == b.owner.revision+1)
}

func (b *ownedTargetStride) currentBody(s *Service, w *worldv1.SnapshotResponse) bool {
	return b.ownsMotion(s) && s.matchesCurrentEncounterVisitLocked(w) && w.Self.PositionKnown && w.Self.PositionRevision == b.rawRevision
}

// Keep the same geometry and authority on START and the one subsequent
// heartbeat. The ordinary writer makes its final World read after its clock RPC.
func (b *ownedTargetStride) bind(s *Service, ctx context.Context) context.Context {
	prior, _ := ctx.Value(movementPrewriteGuardKey{}).(movementPrewriteGuard)
	guard := func(c context.Context, w *worldv1.SnapshotResponse) (*worldv1.SnapshotResponse, bool) {
		if prior != nil {
			var ok bool
			if w, ok = prior(c, w); !ok {
				return w, false
			}
		}
		now := s.now()
		elapsed := now.Sub(b.started)
		r := b.request
		at, seen := targetMovementPosition(w, r.TargetGuid, s.posMap)
		valid := c.Err() == nil && s.targetMovement.strideRequest == r && s.matchesCurrentEncounterVisitLocked(w) &&
			w.Self.PositionKnown && w.Self.PositionRevision == b.rawRevision && s.positionRevision == b.rawRevision &&
			s.movementOwner.token == b.owner.token && now.Before(b.owner.until) && now.Before(s.movementOwner.until) &&
			now.Before(s.targetMovement.until) && s.hostEncounterEpoch == b.epoch && (s.hostEncounterKey == "" || now.Before(b.writerUntil)) &&
			s.admitsPolicyEncounterLocked(c, w) && safeSelfCombat(w, s.selfGUID) == "" && !s.state.CastPending && !s.state.MotionUnconfirmed &&
			!s.bodyMoving && !s.state.Traveling && !s.clientControlLost && !s.clientControlRestoring && s.state.InteractionOwner == "" &&
			!s.recovery.state.Active && s.pendingCrowdControlLocked() == nil && !s.state.AutoAttackUnconfirmed &&
			(b.wasProtected || !s.targetProtection.blocks(r.TargetGuid, now)) && seen && distance(at, b.target) <= 1.5 &&
			(!r.Behind || targetMovementBehind(s.followNav.arrival, at)) &&
			(b.writtenRevision == 0 || s.state.Moving && b.ownsMotion(s) && observedRunSpeed(w.Self) == b.speed &&
				elapsed >= b.minimumElapsed && elapsed <= 600*time.Millisecond)
		if !valid {
			s.state.Reason = "target_stride_authority_changed"
		}
		return w, valid
	}
	return context.WithValue(withMovementPrewriteGuard(ctx, guard), ownedTargetStrideKey{}, b)
}

// One accepted START owns at most one stride on its verified ground path. The
// RPC and its physical callback token stay open. Other actions can revoke the
// movement owner, take custody or correct the body while this timer is pending.
func (s *Service) finishOwnedTargetStrideLocked(b *ownedTargetStride) error {
	b.writtenRevision, b.started = s.posRevision, s.posAt
	movement := &s.targetMovement
	from := s.pos
	point, index, length, valid := followStride(from, movement.nav.path, movement.nav.index, b.speed*actionTickPeriod.Seconds(), 2)
	if valid && length > 0 && math.Abs(float64(point.z-from.z)) <= 2 {
		// Stop at the first measured turn, height boundary or endpoint.
		b.minimumElapsed = time.Duration(math.Ceil(length / b.speed * float64(time.Second)))
		s.mu.Unlock()
		waitErr := s.waitBodyMotion(b.ctx, b.minimumElapsed)
		s.mu.Lock()
		if waitErr == nil && s.state.Moving && b.ownsMotion(s) {
			proof := &navigationSpeedProof{from: from, speed: b.speed, elapsed: s.now().Sub(b.started).Seconds()}
			call := context.WithValue(b.ctx, navigationSpeedProofKey{}, proof)
			normalNav := s.followNav
			s.followNav, s.targetMovementExecuting = movement.nav, true
			if s.movementLocked(call, opcode.MSGMoveHeartbeat, point, true) {
				b.writtenRevision = s.posRevision
				movement.nav.index, movement.nav.expected = index, s.pos
			} else {
				movement.view.Phase = s.state.Reason
			}
			s.followNav, s.targetMovementExecuting = normalNav, false
		}
	}
	if s.state.MotionUnconfirmed && movement.strideRequest == b.request {
		return status.Error(codes.Unknown, "target movement transport is unconfirmed")
	}
	if s.state.Moving && b.ownsMotion(s) && !s.stopLocked(b.ctx) {
		if s.state.MotionUnconfirmed {
			return status.Error(codes.Unknown, "target movement STOP transport is unconfirmed")
		}
		return status.Error(codes.FailedPrecondition, "original target movement STOP was not dispatched")
	}
	return nil
}
