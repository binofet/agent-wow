package buddyactions

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// recoveryLeaseDuration bounds how far a ghost walks its verified route with
// no further Lua press. A ghost cannot be attacked, so the bound only limits
// travel after the Lua worker disappears.
const recoveryLeaseDuration = 3 * time.Second

// recoveryEntranceYards is how close the ghost must be before it aims for the
// near inside of an entrance volume; the same reach a living entry uses.
const recoveryEntranceYards = 12

// recoveryChainYards is how much of the current leg may remain when the next
// one is verified and joined on: about two seconds of ghost travel.
const recoveryChainYards = 20

// ApproachCorpse executes one verified physical route step toward this death's
// exact server-queried corpse location. Lua chooses range, continuation, retry,
// stopping and whether to reclaim; this method never runs a recovery loop.
func (s *Service) ApproachCorpse(ctx context.Context, q *actionsv1.CorpseApproachRequest) (out *actionsv1.State, resultErr error) {
	if q == nil || q.Stop && (q.TriggerId != 0 || q.EnterInstance) || q.SessionId == "" || q.SelfGuid == 0 || q.DeathEpoch == 0 || q.ExpectedPositionRevision == 0 ||
		!q.Stop && (q.CorpseQueryRevision == 0 || math.IsNaN(float64(q.RangeYards)) || math.IsInf(float64(q.RangeYards), 0) || q.RangeYards <= 0) {
		return nil, status.Error(codes.InvalidArgument, "current body/death/pose and exact query/range required")
	}
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	before := s.transportSequence
	defer func() {
		if resultErr == nil && s.transportSequence > before && modcb.PacketWasNotDispatched(s.lastTransportError) {
			resultErr = s.lastTransportError
		}
	}()
	if s.closed || q.SessionId != s.sessionID || q.SelfGuid != s.selfGUID {
		return nil, status.Error(codes.FailedPrecondition, "corpse approach body/session changed")
	}
	w, err := s.snapshot(ctx)
	if err != nil || !recoverySelf(w, s.selfGUID) || q.DeathEpoch != s.recovery.state.DeathEpoch || q.ExpectedPositionRevision != w.Self.PositionRevision {
		return nil, status.Error(codes.FailedPrecondition, "current observed death and pose required")
	}
	r := &s.recovery
	if s.state.InteractionOwner != "" && !s.recoveryOwnsLocked() {
		return nil, status.Error(codes.FailedPrecondition, "another physical interaction owns this body")
	}
	s.refreshPositionLocked(w)
	if s.state.MotionUnconfirmed {
		return nil, status.Error(codes.FailedPrecondition, "actual fresh stopped pose required after unknown movement")
	}
	if !q.Stop && (!r.state.GhostMovementSupported || !ghostSelf(w, s.selfGUID) || !r.state.CorpseQueryKnown || !r.state.CorpseFound ||
		q.CorpseQueryRevision != r.state.CorpseQueryRevision || r.state.CorpseLocation == nil || w.Self.MapId != r.state.CorpseLocation.MapId) {
		return nil, status.Error(codes.FailedPrecondition, "actual ghost on the server query marker map and exact current query required")
	}
	var to position
	entranceInside := false
	if !q.Stop {
		to = position{x: r.state.CorpseLocation.X, y: r.state.CorpseLocation.Y, z: r.state.CorpseLocation.Z}
		if q.TriggerId != 0 || q.EnterInstance {
			volume, found := areaTriggerReference(q.TriggerId)
			if !found || volume.SourceMap != w.Self.MapId || volume.DestinationMap != r.state.CorpseMapId || volume.DestinationMap == volume.SourceMap {
				return nil, status.Error(codes.FailedPrecondition, "exact public entrance for the queried corpse dungeon required")
			}
			to = position{x: float32(volume.X), y: float32(volume.Y), z: float32(volume.Z)}
			// The centre of a portal volume usually lies past the walkable
			// floor, so a route to it does not exist and the ghost wedged a
			// few yards short. Aim for the near inside of the volume, the
			// same point a living entry walks to, but only near the doorway: from farther off or from the side the
			// near-inside point can lie in the portal's wall, while the route
			// toward the centre still brings the ghost to the doorway.
			near := position{}
			if x, y, ok := volume.InteriorApproach(float64(s.pos.x), float64(s.pos.y), volume.Z); ok {
				near = position{x: float32(x), y: float32(y), z: float32(volume.Z)}
			}
			if r := &s.recovery; r.path != nil && r.pathTarget != to && distance(r.pathTarget, near) <= 2 {
				// That point slides along the edge as the ghost moves; keep
				// the one this route was planned to.
				to = r.pathTarget
			} else if near != (position{}) && distance(s.pos, near) <= recoveryEntranceYards {
				to = near
			}
			entranceInside = volume.Contains(w.Self.MapId, float64(s.pos.x), float64(s.pos.y), float64(s.pos.z), .3)
		} else if w.Self.MapId != r.state.CorpseMapId {
			return nil, status.Error(codes.FailedPrecondition, "cross-map corpse navigation requires an explicit qualified entrance")
		}
	}
	if r.token == "" {
		r.token = fmt.Sprintf("death-motion-%d", q.DeathEpoch)
		s.interactionToken = r.token
		s.state.InteractionOwner = "recovery"
	}
	r.state.Active = true
	// A short execution lease prevents movement continuing without another Lua
	// input. It must outlast the gap between two Lua presses: at the one
	// second encounter horizon every press arrived just after expiry, so a
	// ghost stopped and started again about once a second all the way back.
	s.interactionUntil = s.now().Add(recoveryLeaseDuration)
	call := modcb.ForwardPolicySpell(ctx)
	if q.Stop {
		s.finishRecoveryMotionLocked(call, "stopped", "explicit_Lua_corpse_route_stop")
		return s.stateLocked(), nil
	}
	if q.EnterInstance {
		volume, _ := areaTriggerReference(q.TriggerId) // Validated before acquiring ownership.
		return s.enterCorpseInstanceLocked(ctx, q, w, volume)
	}
	if entranceInside || distance(s.pos, to) <= float64(q.RangeYards) {
		s.finishRecoveryMotionLocked(call, "within_requested_range", "observed_pose_within_requested_range")
		return s.stateLocked(), nil
	}
	if r.path != nil && (r.pathTarget != to || w.Self.MapId != r.mapID || w.Self.PositionRevision != r.revision || distance(s.pos, r.expected) > .05) {
		if !s.stopLocked(call) {
			r.state.Reason = "route_pose_changed_waiting_for_stop"
			return s.stateLocked(), nil
		}
		r.path = nil
	}
	plan := func(from position) ([]position, error) {
		if s.planRecoveryPath != nil {
			return s.planRecoveryPath(ctx, s.navDataDir, w.Self.MapId, from, to, float64(q.RangeYards))
		}
		return s.mapNavigationPath(ctx, s.navDataDir, w.Self.MapId, from, to)
	}
	// A long run is walked as short verified legs. Stopping at the end of
	// each one to plan the next made the ghost halt every few seconds. While
	// it is still walking, verify the next leg from this leg's end and join
	// it on, so the walk continues without a stop.
	if r.path != nil && s.state.Moving && len(r.path) >= 2 {
		end := r.path[len(r.path)-1]
		if distance(end, to) > float64(q.RangeYards) && routeRemaining(s.pos, r.path, r.index) <= recoveryChainYards {
			revision := s.positionRevision
			next, err := plan(end)
			fresh, e := s.snapshot(ctx)
			if err == nil && e == nil && len(next) >= 2 && distance(next[0], end) <= .5 && validMapNavigationPath(next, end, next[len(next)-1]) &&
				ghostSelf(fresh, s.selfGUID) && fresh.Self.MapId == r.mapID && fresh.Self.PositionRevision == revision &&
				r.state.DeathEpoch == q.DeathEpoch && r.state.CorpseQueryRevision == q.CorpseQueryRevision {
				joined := append(append([]position(nil), r.path[r.index:]...), next[1:]...)
				r.path, r.index = joined, 0
				r.state.VerifiedLegs++
				r.state.Reason = "next_verified_leg_joined"
			} else if err != nil {
				r.state.Reason = "next_leg_not_joined: " + err.Error()
			} else {
				r.state.Reason = "next_leg_not_joined: start, bounds or pose changed"
			}
		}
	}
	if r.path == nil {
		from, revision := s.pos, s.positionRevision
		path, planErr := plan(from)
		if planErr == nil && (len(path) < 2 || !validMapNavigationPath(path, from, path[len(path)-1])) {
			planErr = errors.New("corpse route failed finite geometry/endpoint validation")
		}
		if planErr != nil {
			s.state.NavReason = navigationDiagnostic(planErr, s.navDataDir)
			s.finishRecoveryMotionLocked(call, "route_unavailable", s.state.NavReason)
			return s.stateLocked(), status.Error(codes.FailedPrecondition, "verified corpse route unavailable")
		}
		fresh, e := s.snapshot(ctx)
		if e != nil || !ghostSelf(fresh, s.selfGUID) || fresh.Self.MapId != w.Self.MapId || fresh.Self.PositionRevision != revision || r.state.DeathEpoch != q.DeathEpoch || r.state.CorpseQueryRevision != q.CorpseQueryRevision || s.clientControlLost || s.clientControlRestoring {
			s.finishRecoveryMotionLocked(call, "route_refused", "ghost/query changed during route planning")
			return s.stateLocked(), status.Error(codes.FailedPrecondition, "ghost/query changed during route planning")
		}
		r.path, r.index, r.mapID, r.revision, r.expected = path, 0, w.Self.MapId, revision, from
		r.pathTarget = to
		r.state.VerifiedLegs++
	}
	if routeRemaining(s.pos, r.path, r.index) <= math.Min(.75, float64(q.RangeYards)) {
		s.finishRecoveryMotionLocked(call, "route_leg_complete", "measured_verified_leg_endpoint")
		return s.stateLocked(), nil
	}
	r.state.Phase = "following_verified_ghost_route"
	index := r.index
	// A late press advances at most the shared bounded checkpoint instead of
	// stopping at the leg's start; Lua's press cadence is not a movement bound.
	if ok, _ := s.navigationStepResultLocked(call, r.path, &r.index, finite, float64(w.Self.RunSpeed), true); !ok {
		r.index = index
		r.state.MovementUnconfirmed = s.state.MotionUnconfirmed
		r.state.Reason = "route_step_not_completed"
		if !s.state.Moving && !s.state.MotionUnconfirmed {
			s.finishRecoveryMotionLocked(call, "route_refused", "route_step_not_completed")
		}
		return s.stateLocked(), nil
	}
	r.expected = s.pos
	return s.stateLocked(), nil
}

// ReclaimCorpse is one normal exact reclaim request. It never selects a corpse,
// waits on a policy timer or interprets transport as resurrection success.
func (s *Service) ReclaimCorpse(ctx context.Context, q *actionsv1.ReclaimCorpseRequest) (*actionsv1.State, error) {
	if q == nil || q.SessionId == "" || q.SelfGuid == 0 || q.DeathEpoch == 0 || q.ExpectedPositionRevision == 0 || q.CorpseGuid == 0 || q.ExpectedCorpseRevision == 0 {
		return nil, status.Error(codes.InvalidArgument, "exact current body/death/pose/corpse required")
	}
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || q.SessionId != s.sessionID || q.SelfGuid != s.selfGUID {
		return nil, status.Error(codes.FailedPrecondition, "reclaim body/session changed")
	}
	w, err := s.snapshot(ctx)
	r := &s.recovery
	if err != nil || !ghostSelf(w, s.selfGUID) || q.DeathEpoch != r.state.DeathEpoch || q.ExpectedPositionRevision != w.Self.PositionRevision || !r.state.GhostMovementSupported || s.clientControlLost || s.clientControlRestoring {
		return nil, status.Error(codes.FailedPrecondition, "actual supported current ghost/death/pose required")
	}
	s.refreshPositionLocked(w)
	if s.state.Moving || s.state.MotionUnconfirmed || s.state.InteractionOwner != "" && !s.recoveryOwnsLocked() {
		return nil, status.Error(codes.FailedPrecondition, "stopped current body required before reclaim")
	}
	if r.state.ReclaimAttempted {
		return s.stateLocked(), nil
	}
	c := w.OwnCorpse
	location := r.state.CorpseLocation
	if !r.state.CorpseQueryKnown || !r.state.CorpseFound || location == nil || c == nil || c.Guid != q.CorpseGuid || c.PositionRevision != q.ExpectedCorpseRevision || c.Guid>>48 != 0xf101 || c.OwnerGuid != s.selfGUID || !c.Present || !c.MapKnown || c.MapId != w.Self.MapId || !c.PositionKnown || !finite(position{x: c.X, y: c.Y, z: c.Z}) || !c.FlagsKnown || c.Flags&1 != 0 ||
		location.MapId != c.MapId || r.state.CorpseMapId != c.MapId || distance(position{x: c.X, y: c.Y, z: c.Z}, position{x: location.X, y: location.Y, z: location.Z}) > 2 || distance(s.pos, position{x: c.X, y: c.Y, z: c.Z}) > 35 {
		return nil, status.Error(codes.FailedPrecondition, "exact actual own corpse in legal reclaim range required")
	}
	if r.state.ReclaimDelayKnown && s.now().Before(r.delayUntil) {
		return nil, status.Error(codes.FailedPrecondition, "observed server reclaim delay remains")
	}
	r.state.CorpseGuid = c.Guid
	r.state.ReclaimAttempted = true
	r.state.Phase = "reclaim_requested"
	err = s.sendPacketLocked(modcb.ForwardPolicySpell(ctx), opcode.CMSGReclaimCorpse, binary.LittleEndian.AppendUint64(nil, c.Guid))
	r.state.ReclaimWritten = err == nil
	if modcb.PacketWasNotDispatched(err) {
		r.state.ReclaimAttempted = false
		r.state.Phase = "reclaim_not_dispatched"
		return s.stateLocked(), err
	}
	if err != nil {
		r.state.Reason = "reclaim_transport_unconfirmed_no_retry"
	}
	return s.stateLocked(), nil
}
