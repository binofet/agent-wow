package buddyactions

import (
	"context"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math"
	"slices"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/buddynav"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"github.com/agent-wow/agent-wow/pkg/movementflags"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

// The optional parent lease permits this one normal body input while retaining
// its exact already-admitted idle custody. It does not acquire, renew, release
// or call the generic idle guard while its own physical movement is active.
// One forward input may hold the key this long. A human runs a straight leg
// with one key press; 500 ms made every pull walk a series of taps.
const maxBodyInputMs = 2500

func (s *Service) bodyIdleLeaseCurrentLocked(r *actionsv1.BodyMovementRequest, now time.Time) bool {
	b := s.idleInteraction
	return r.IdleToken != "" && !s.closed && s.sessionID == r.SessionId && s.selfGUID == r.SelfGuid &&
		s.encounterVisit.bound && s.encounterVisit.revision == r.VisitId && s.state.InteractionOwner == "exploration" &&
		!s.state.InteractionHarvest && len(s.state.HarvestGuardGuids) == 0 && s.interactionUntil.Sub(now) >= time.Second &&
		subtle.ConstantTimeCompare([]byte(r.IdleToken), []byte(s.interactionToken)) == 1 &&
		b.sessionID == r.SessionId && b.selfGUID == r.SelfGuid && b.visit == r.VisitId && b.token == r.IdleToken
}

// MoveBody executes one caller-selected input. It neither chooses a direction
// nor retries a failed route. Local physical proof does not call FindPath.
func (s *Service) MoveBody(ctx context.Context, r *actionsv1.BodyMovementRequest) (*actionsv1.State, error) {
	out, err := s.moveBody(ctx, r)
	s.noteMovementCall(ctx, "move_body", err)
	return out, err
}

func (s *Service) moveBody(ctx context.Context, r *actionsv1.BodyMovementRequest) (*actionsv1.State, error) {
	// backpedal is an ordinary short ground step taken backward: the body keeps
	// facing opposite its travel bearing and moves at its observed run-back rate.
	backpedal := r.GetLanding() == "backpedal"
	if backpedal && r.GetJump() {
		return nil, status.Error(codes.InvalidArgument, "a backpedal step cannot jump")
	}
	if r.GetLanding() == "" || backpedal {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 3*time.Second+time.Duration(r.GetDurationMs())*time.Millisecond)
		defer cancel()
	} else if r.Landing != "ground_or_water" && r.Landing != "follow_water" || r.Landing == "follow_water" && (r.Jump || r.IdleToken != "") {
		return nil, status.Error(codes.InvalidArgument, "unknown or incompatible body landing mode")
	}
	if r.GetSessionId() == "" || r.GetSelfGuid() == 0 || r.GetVisitId() == 0 || r.GetSequenceId() == 0 ||
		len(r.GetIdleToken()) > 128 ||
		math.IsNaN(float64(r.BearingRadians)) || math.IsInf(float64(r.BearingRadians), 0) || math.Abs(float64(r.BearingRadians)) > math.Pi+.001 ||
		!r.WitnessPose && !r.Jump && (r.DurationMs == 0 || r.DurationMs > maxBodyInputMs) ||
		r.WitnessPose && (r.Jump || r.DurationMs != 0 || r.BearingRadians != 0 || r.Landing != "" || r.IdleToken != "") {
		return nil, status.Error(codes.InvalidArgument, "current body, visit, sequence and bounded relative input required")
	}
	r = proto.Clone(r).(*actionsv1.BodyMovementRequest)
	if backpedal {
		r.Landing = ""
	}
	token, supplied := modcb.IncomingPolicySpell(ctx)
	var decoded [32]byte
	if n, err := hex.Decode(decoded[:], []byte(token)); !supplied || err != nil || n != len(decoded) || hex.EncodeToString(decoded[:]) != token {
		return nil, status.Error(codes.PermissionDenied, "authenticated policy body movement required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.session == nil || r.SessionId != s.sessionID || r.SelfGuid != s.selfGUID || s.bodyMoving {
		return nil, status.Error(codes.FailedPrecondition, "current connected and available own body required")
	}
	w, err := s.snapshot(ctx)
	passenger := w.GetSelf().GetMovementFlagsKnown() && w.GetSelf().GetMovementFlags() == passengerFlag &&
		w.GetSelf().GetExtraMovementFlags() == 0 && r.Landing != "follow_water"
	compatible := movementflags.GroundCompatible
	if passenger {
		compatible = func(f, x uint32) bool { return f == passengerFlag && x == 0 }
	}
	pace := s.bodyInputPaceLocked(w.GetSelf())
	if err != nil || s.paidTaxiBodyHeld(w) || !s.matchesCurrentEncounterVisitLocked(w) || r.VisitId != s.encounterVisit.revision || !s.admitsPolicyEncounterLocked(ctx, w) ||
		safeSelfMovementFlags(w, s.selfGUID, compatible, pace.unitFlags(w.GetSelf())) != "" || !s.refreshPositionLocked(w) || s.clientControlLost || s.clientControlRestoring || s.state.MotionUnconfirmed ||
		s.state.CastPending || s.state.Traveling || r.IdleToken == "" && s.state.InteractionOwner != "" ||
		r.IdleToken != "" && !s.bodyIdleLeaseCurrentLocked(r, s.now()) || s.recovery.state.Active ||
		!w.Self.MovementFlagsKnown || !compatible(w.Self.MovementFlags, w.Self.ExtraMovementFlags) ||
		r.Jump && w.Self.MovementFlags&0x20000000 != 0 || r.Landing != "" && w.Self.MovementFlags&movementflags.PassiveModifiers != 0 {
		return nil, status.Error(codes.FailedPrecondition, "current controllable ground body and its Lua writer required")
	}
	if old := s.state.BodyMovement; old != nil && old.SequenceId == r.SequenceId && old.VisitId == r.VisitId {
		return s.stateLocked(), nil
	}
	if r.WitnessPose {
		return s.witnessPoseLocked(ctx, r, w, passenger), nil
	}
	speed := pace.run
	if backpedal {
		speed = observedRunBackSpeed(w.GetSelf())
	}
	if speed == 0 {
		return nil, status.Error(codes.FailedPrecondition, "observed normal movement speed required")
	}
	from, revision, mapID := s.pos, s.positionRevision, s.posMap
	bearing := float64(from.o) + float64(r.BearingRadians)
	followRevision, followedGUID := s.followRevision, w.GetOwner().GetGuid()
	var followedPosition position
	if r.Landing == "follow_water" && w.GetOwner() != nil {
		followedPosition = playerPosition(w.Owner)
	}
	followWaterCurrent := func(fresh *worldv1.SnapshotResponse, landingStarted bool) bool {
		owner := fresh.GetOwner()
		if !s.state.Following || !s.now().Before(s.followUntil) || s.followRevision != followRevision || s.movementOwner.owner != "" || followedGUID == 0 ||
			owner.GetGuid() != 0 && owner.GetGuid() != followedGUID {
			return false
		}
		// Once the confirmed forward input starts a completely measured crossing,
		// a visibility gap cannot change gravity or the fixed landing. New input
		// still needs a current swimmer. Revocation/correction fences every frame.
		if !owner.GetPresent() {
			return landingStarted
		}
		if !landingStarted {
			unitFlags := func(p *worldv1.PlayerState) uint32 {
				if p == fresh.Self {
					return s.groundTravelUnitFlags(p)
				}
				return p.GetUnitFlags()
			}
			if safePlayerMovementFlags(fresh, s.selfGUID, swimFollowCompatible, swimFollowCompatible, unitFlags, s.ownerGUID) != "" || distance(followedPosition, playerPosition(owner)) > 1.5 {
				return false
			}
		}
		return owner.GetGuid() == followedGUID && owner.GetAliveKnown() && owner.GetAlive() &&
			owner.GetMapKnown() && owner.GetMapId() == mapID && owner.GetPositionKnown() && !owner.GetPositionInferred() && finite(playerPosition(owner)) &&
			owner.GetMovementFlagsKnown() && swimFollowCompatible(owner.GetMovementFlags(), owner.GetExtraMovementFlags()) && owner.GetZ() < from.z
	}
	if r.Landing != "" && s.swimming || r.Landing == "follow_water" && (s.state.Moving || !followWaterCurrent(w, false)) {
		return nil, status.Error(codes.FailedPrecondition, "current ground body and observed lower follow destination required")
	}
	if r.Landing == "follow_water" {
		bearing = math.Atan2(float64(w.Owner.Y-from.y), float64(w.Owner.X-from.x))
	}
	view := &actionsv1.BodyMovementState{SequenceId: r.SequenceId, VisitId: r.VisitId, Phase: "checking_local_physics"}
	s.state.BodyMovement = view
	var motion *idleMotionScope
	if !passenger && (r.IdleToken != "" || r.Landing != "") {
		ctx = modcb.ForwardPolicySpell(ctx)
		motion, err = s.newBodyMotionScopeLocked(ctx, r.IdleToken, w, false, r.Landing, &pace)
		if err != nil {
			view.Phase, view.Detail = "body_scope_not_dispatched", boundedPolicyDiagnostic(err.Error(), 240)
			return s.stateLocked(), nil
		}
		ctx = context.WithValue(ctx, idleMotionScopeKey{}, motion)
	}
	plan := s.bodyMotionPlan
	if plan == nil {
		plan = buddynav.PlanBodyMotionContext
		if r.Landing != "" {
			plan = buddynav.PlanBodyLandingContext
		}
	}
	s.bodyMoving = true
	ownerEpoch, priorUntil := s.hostEncounterEpoch, s.hostEncounterUntil
	reservedUntil := s.now().Add(3 * time.Second)
	// Step cannot publish a new ownership decision during a synchronous
	// dispatch. Reserve only this bounded input; explicit revocation changes
	// the epoch and still fences every subsequent packet.
	if s.hostEncounterKey != "" && s.hostEncounterUntil.Before(reservedUntil) {
		s.hostEncounterUntil = reservedUntil
	}
	defer func() {
		s.bodyMoving = false
		s.lastStep = s.now()
		if s.hostEncounterEpoch == ownerEpoch && s.hostEncounterVisit == r.VisitId && s.hostEncounterUntil.Equal(reservedUntil) {
			s.hostEncounterUntil = priorUntil
			if ctx.Err() == nil && !s.state.MotionUnconfirmed && s.encounterVisit.bound && s.encounterVisit.revision == r.VisitId {
				s.hostEncounterUntil = s.now().Add(encounterLeaseDuration)
			}
		}
	}()
	extendLanding := func(duration time.Duration) {
		if r.Landing != "" && s.hostEncounterKey != "" && s.hostEncounterEpoch == ownerEpoch && s.hostEncounterVisit == r.VisitId && s.hostEncounterUntil.Equal(reservedUntil) {
			reservedUntil = s.now().Add(duration + encounterLeaseDuration)
			s.hostEncounterUntil = reservedUntil
		}
	}
	if passenger {
		s.moveSurfaceBodyLocked(ctx, r, w, pace, view, extendLanding)
		return s.stateLocked(), nil
	}
	dataDir := s.navDataDir
	trail := s.swimTrail
	if r.Landing == "follow_water" && trail.visit == r.VisitId {
		trail.points = slices.Clone(trail.points)
	} else {
		trail.points = nil
	}
	swimPlan := s.planSwimPath
	if swimPlan == nil {
		swimPlan = buddynav.PlanSwimContext
	}
	s.mu.Unlock()
	points, err := plan(ctx, dataDir, mapID, buddynav.Point{X: from.x, Y: from.y, Z: from.z}, bearing, speed, time.Duration(r.DurationMs)*time.Millisecond, r.Jump)
	if r.Landing == "follow_water" && err == nil && len(points) >= 2 {
		// A stationary follower can take one supported tap up to the lip.
		// Prove the next input reaches water and that this pool connects
		// to the observed destination before writing even the approach.
		last := points[len(points)-1]
		if !last.Swimming {
			var next []buddynav.BodyMotionSample
			next, err = plan(ctx, dataDir, mapID, last.Point, bearing, speed, time.Duration(r.DurationMs)*time.Millisecond, false)
			if err == nil && len(next) >= 2 {
				last = next[len(next)-1]
			}
		}
		if err == nil && !last.Swimming {
			err = errors.New("forward approach does not reach a measured water crossing")
		}
		if err == nil {
			var path []buddynav.SwimPoint
			path, err = swimPlan(ctx, dataDir, mapID, last.Point, swimPoint(followedPosition))
			if disconnectedSwimRoute(err) && len(trail.points) > 1 {
				if joined := trail.routeFrom(ctx, dataDir, mapID, last.Point, swimPoint(followedPosition), true, w.GetOwner(), swimPlan); len(joined) > 0 {
					path, err = joined, nil
				}
			}
			if err == nil && (len(path) < 2 || !path[0].Swimming || trailDistance(path[0].Point, last.Point) > 2 ||
				trailDistance(path[len(path)-1].Point, swimPoint(followedPosition)) > 2) {
				err = errors.New("water landing does not connect to the observed follow destination")
			}
		}
	}
	s.mu.Lock()
	// The planner samples every 50 ms of a press up to 2500 ms (f50cfe8a);
	// a fixed 24 refused every step longer than 1150 ms as invalid.
	maxSamples := buddynav.BodyInputSampleLimit
	if r.Landing != "" {
		maxSamples = buddynav.BodyLandingSampleLimit(speed)
	}
	if err != nil || len(points) < 2 || len(points) > maxSamples {
		view.Phase = "local_physics_refused"
		if err != nil {
			view.Detail = navigationDiagnostic(err, dataDir)
		} else {
			view.Detail = "local physics returned an invalid finite trajectory"
		}
		return s.stateLocked(), nil
	}
	if points[0].Settling && w.Self.UnitFlags_2&movementflags.CannotTurn != 0 {
		bearing = float64(from.o)
	}
	needsWater := r.Landing == "follow_water" || points[len(points)-1].Swimming
	allowsInput := func(p *worldv1.PlayerState) bool {
		return p != nil && p.UnitFlags_2&movementflags.ForcedOrFeign == 0 && p.DynamicFlags&0x20 == 0 && p.PlayerFlags&ghostFlag == 0 &&
			(!needsWater || p.UnitFlags&movementflags.CannotSwim == 0) &&
			(p.UnitFlags_2&movementflags.CannotTurn == 0 || math.Abs(math.Remainder(float64(from.o)-bearing, 2*math.Pi)) < .00001)
	}
	if !allowsInput(w.Self) {
		view.Phase, view.Detail = "body_scope_not_dispatched", "observed body cannot perform the selected turn or movement mode"
		return s.stateLocked(), nil
	}
	if deadline, bounded := ctx.Deadline(); r.Landing != "" && bounded && time.Until(deadline) < points[len(points)-1].At {
		view.Phase, view.Detail = "body_scope_not_dispatched", "remaining RPC deadline cannot cover the measured landing"
		return s.stateLocked(), nil
	}
	extendLanding(points[len(points)-1].At)
	check := func(landingStarted, ownFalling, ownSwimming bool, lastFrame *movingSurfaceBody) (*worldv1.SnapshotResponse, bool) {
		fresh, e := s.snapshot(ctx)
		compatible := func(flags, extra uint32) bool {
			if r.Landing != "" && extra == 0 && (ownFalling && (flags == 0x1000 || flags == 0x1001) ||
				ownSwimming && (flags == swimMovementFlag || flags == swimMovementFlag|1)) {
				return true
			}
			if r.Jump && ownFalling && extra == 0 && flags&^movementflags.PassiveModifiers == 0x1001 {
				// The previous frame of this finite jump may now be the body's
				// current input even when the realm still shows a passenger.
				if lastFrame != nil && lastFrame == s.surfaceFollow.body && lastFrame.info.Flags == flags && lastFrame.info.JumpPresent && !lastFrame.info.TransportPresent {
					_, err := s.currentSurfaceReportLocked(ctx, fresh)
					return err == nil
				}
			}
			return movementflags.GroundCompatible(flags, extra)
		}
		// A new realm rate governs later input. Once this body's own fall is
		// launched, its written velocity and gravity fix the remaining samples
		// and the landing; abandoning them in the air leaves a frame the realm
		// rate order cannot be answered from (live DMW 2026-12-15 20:23).
		owner := s.hostEncounterKey == "" || s.trustedEncounterHostLocked(ctx) && s.hostEncounterVisit == r.VisitId && s.hostEncounterEpoch == ownerEpoch
		leaseCurrent := true
		if r.IdleToken != "" {
			now := s.now()
			leaseCurrent = s.bodyIdleLeaseCurrentLocked(r, now) && s.idleMotionCurrentLocked(motion, fresh, now)
		}
		if e != nil || s.closed || !owner || !leaseCurrent || !allowsInput(fresh.GetSelf()) || r.Landing == "follow_water" && !followWaterCurrent(fresh, landingStarted) || r.Landing != "" && fresh.GetSelf().GetMovementFlags()&movementflags.PassiveModifiers != 0 ||
			!s.matchesCurrentEncounterVisitLocked(fresh) || fresh.VisitRevision != r.VisitId ||
			fresh.Self.PositionRevision != revision || fresh.Self.MapId != mapID ||
			!ownFalling && s.bodyInputPaceLocked(fresh.Self) != pace || safeSelfMovementFlags(fresh, s.selfGUID, compatible, pace.unitFlags(fresh.Self)) != "" || s.clientControlLost || s.clientControlRestoring {
			if s.state.Moving && (e != nil || fresh.GetSelf().GetPositionRevision() == revision) {
				// This module's own check refused the next frame before any
				// send attempt. With a current World read, no earlier UNKNOWN
				// and no failed transport, every written frame's outcome is
				// known: the realm holds the last written pose, which it never
				// echoes back. Owe exactly one fresh STOP there (knownMotionStop)
				// instead of waiting forever for a fresh pose (live DMW 16 Dec
				// 23:41:44: 18 minutes of anchor_not_witnessed).
				known := e == nil && motion == nil && view.TransportWritten && !s.state.MotionUnconfirmed &&
					(s.state.LastTransportFailure == nil || !s.state.LastTransportFailure.OutcomeUnknown)
				s.state.MotionUnconfirmed = true
				if known {
					s.markKnownMotionStopLocked()
				}
			}
			if e == nil {
				s.refreshPositionLocked(fresh)
			}
			view.Phase = "body_or_authoritative_position_changed"
			return nil, false
		}
		return fresh, true
	}
	if r.RespectCreatureClearances && !points[0].Settling {
		ctx = context.WithValue(ctx, bodyRouteClearanceKey{}, true)
	}
	ctx = modcb.ForwardPolicySpell(ctx)
	if backpedal {
		ctx = context.WithValue(ctx, bodyBackpedalKey{}, true)
	}
	if s.executeBodyTrajectoryLocked(ctx, from, points, bearing, speed, r.Jump, r.Landing != "", w.Self.MovementFlags&movementflags.PassiveModifiers, view, motion, check) && r.Landing == "follow_water" && !s.swimming {
		s.state.Reason = "follow_water_approach_written"
	}
	return s.stateLocked(), nil
}

// The same physical writer clocks a finite input or the measured airborne leg
// of a destination route. Its caller supplies the existing movement authority.
func (s *Service) executeBodyTrajectoryLocked(ctx context.Context, from position, points []buddynav.BodyMotionSample, bearing, speed float64, jump, landing bool, passive uint32, view *actionsv1.BodyMovementState, motion *idleMotionScope, check func(bool, bool, bool, *movingSurfaceBody) (*worldv1.SnapshotResponse, bool)) bool {
	settling := points[0].Settling
	airborne := jump || settling
	backward := ctx.Value(bodyBackpedalKey{}) == true && !settling && !jump
	start := uint32(opcode.MSGMoveStartForward)
	facing := bearing
	if backward {
		start, facing = opcode.MSGMoveStartBackward, bearing+math.Pi
	}
	horizontalSpeed, verticalSpeed := speed, float64(buddynav.BodyJumpVelocity)
	if !jump {
		verticalSpeed = 0
	}
	if settling {
		horizontalSpeed, verticalSpeed = 0, 0
	}
	var motionClock uint32
	landingStarted := false
	ownFalling, ownSwimming := false, false
	var lastFrame *movingSurfaceBody
	fallTime := points[0].FallTime
	if settling && fallTime > 0 && s.destinationFlight != nil {
		verticalSpeed = destinationGravitySource(s.lastWorld, s.pos).initial
	}
	sourceAge := fallTime
	inWater := false
	var write func(uint32, position, time.Duration, bool, bool) bool
	stopGrounded := func() {
		if view.TransportWritten && s.state.Moving {
			write(opcode.MSGMoveStop, s.pos, 0, false, false)
		}
	}
	write = func(code uint32, p position, elapsed time.Duration, falling, moving bool) bool {
		if ctx.Err() != nil {
			view.Phase = "body_input_interrupted"
			s.state.MotionUnconfirmed = s.state.MotionUnconfirmed || s.state.Moving
			return false
		}
		if _, ok := check(landingStarted, ownFalling, ownSwimming, lastFrame); !ok {
			return false
		}
		clock, e := s.session.GetClock(ctx, &emptypb.Empty{})
		if e != nil || clock == nil {
			view.Phase = "body_clock_or_position_unavailable"
			s.state.MotionUnconfirmed = s.state.MotionUnconfirmed || s.state.Moving
			return false
		}
		w, current := check(landingStarted, ownFalling, ownSwimming, lastFrame)
		if !current {
			return false
		}
		if f := s.destinationFlight; f != nil && f.release && !f.airborne && code != opcode.MSGMoveStop {
			stopGrounded()
			return false
		}
		// Check each voluntary ground step against the World obtained after
		// GetClock. A launched fall still owes its physical landing and STOP.
		if ctx.Value(bodyRouteClearanceKey{}) == true && !ownFalling && code != opcode.MSGMoveStop {
			if regions := s.routeClearances(ctx, w); len(regions) > 0 {
				path := []buddynav.Point{surfacePoint(s.pos), surfacePoint(p)}
				if code == opcode.MSGMoveSetFacing || code == start || code == opcode.MSGMoveJump {
					path = make([]buddynav.Point, len(points))
					for i, sample := range points {
						path[i] = sample.Point
					}
				}
				if _, err := buddynav.RouteWithClearances(ctx, s.navDataDir, s.posMap, path, regions, false); err != nil {
					if view.TransportWritten && s.state.Moving && !write(opcode.MSGMoveStop, s.pos, 0, false, false) {
						return false // Preserve the cleanup's own failure or UNKNOWN.
					}
					view.Phase = "local_physics_refused"
					if view.TransportWritten {
						view.Phase = "creature_clearance_stopped"
					}
					view.Detail = navigationDiagnostic(err, s.navDataDir)
					return false
				}
			}
		}
		if guard, ok := ctx.Value(movementPointsBodyGuardKey{}).(func(position, bool) bool); ok && !guard(p, moving) {
			view.Phase = "movement_points_prewrite_changed"
			s.state.MotionUnconfirmed = s.state.MotionUnconfirmed || s.state.Moving
			// A revoked next leg never authorizes travel, but this exact input
			// still owes STOP after its own START. Reuse all ordinary clock,
			// body/visit/epoch checks; keep uncertainty even if STOP is written.
			if moving && view.TransportWritten && s.state.Moving {
				write(opcode.MSGMoveStop, s.pos, 0, false, false)
				view.Phase = "movement_points_prewrite_changed"
			}
			return false
		}
		p.o = float32(math.Remainder(facing, 2*math.Pi))
		stamp := clock.ClientTimeMs
		if elapsed > 0 {
			stamp = motionClock + uint32(elapsed/time.Millisecond)
		}
		packetTime := elapsed
		if landing && (!settling || s.destinationFlight != nil) {
			packetTime = fallTime
		}
		f := s.destinationFlight
		groundStop := code == opcode.MSGMoveStop && f != nil && f.release && !f.airborne
		if groundStop {
			// The rejected sample never started its fall or entered water.
			packetTime = 0
		}
		packet := bodyMovementPacket(s.selfGUID, stamp, p, passive, packetTime, bearing, horizontalSpeed, verticalSpeed, falling, moving)
		if backward && moving && !falling {
			// MOVEMENTFLAG_BACKWARD replaces MOVEMENTFLAG_FORWARD for the same ground input.
			n := len(packedGUID(s.selfGUID))
			binary.LittleEndian.PutUint32(packet[n:], binary.LittleEndian.Uint32(packet[n:])&^0x1|0x2)
		}
		wetWrite := inWater && !groundStop
		if wetWrite {
			flags := passive | swimMovementFlag
			if moving {
				flags |= 1
			}
			packet = swimMovementPacket(s.selfGUID, stamp, p, 0, flags)
		}
		if sendErr := s.sendPacketLocked(ctx, code, packet); sendErr != nil {
			if f := s.destinationFlight; f != nil && f.release && !f.airborne && code != opcode.MSGMoveStop && modcb.RouteOwnerChangeBeforeWrite(sendErr) {
				stopGrounded()
				return false
			}
			if !view.TransportWritten && (motion == nil || motion.writes == 0) && modcb.PacketWasNotDispatched(sendErr) {
				view.Phase, view.Detail = "body_scope_not_dispatched", boundedPolicyDiagnostic(sendErr.Error(), 240)
				return false
			}
			if motion == nil && view.TransportWritten && !s.state.MotionUnconfirmed && modcb.PacketWasNotDispatched(sendErr) {
				// The core refused this frame before the socket, e.g. a self update
				// advanced its motion revision. Every earlier frame was written and
				// this one was not: the realm holds the last written pose, which the
				// server never echoes back. Never replay the refused frame; only one
				// fresh, fully validated STOP at that written pose is owed.
				view.Phase, view.Detail = "body_frame_not_dispatched_stop_owed", boundedPolicyDiagnostic(sendErr.Error(), 240)
				s.state.MotionUnconfirmed = true
				s.markKnownMotionStopLocked()
				return false
			}
			view.Phase, s.state.MotionUnconfirmed = "transport_unconfirmed_no_retry", true
			if motion != nil {
				view.Phase = "body_scope_unconfirmed_no_retry"
				view.TransportWritten = motion.writes > 0
			}
			view.Detail = boundedPolicyDiagnostic(sendErr.Error(), 240)
			s.publishClientMovementLocked(ctx, nil, p, false)
			return false
		}
		view.TransportWritten, view.PositionEstimated = true, true
		lastFrame = s.surfaceFollow.body
		s.releasePaidTaxiBody(w)
		if code == opcode.MSGMoveStartForward && points[len(points)-1].Swimming {
			landingStarted = true
		}
		ownFalling, ownSwimming = ownFalling || falling, wetWrite
		if f := s.destinationFlight; f != nil && falling {
			f.airborne = true
		}
		if code == start || code == opcode.MSGMoveJump || falling && elapsed == 0 {
			motionClock = stamp
		}
		view.X, view.Y, view.Z = p.x, p.y, p.z
		s.pos, s.posEstimated, s.posAt, s.state.Moving = p, true, s.now(), moving || falling
		s.swimming = wetWrite
		s.posRevision++
		s.publishClientMovementLocked(ctx, w, p, true)
		return true
	}
	if settling {
		if !write(opcode.MSGMoveHeartbeat, from, 0, true, false) {
			return false
		}
	} else {
		if !write(opcode.MSGMoveSetFacing, from, 0, false, false) || !write(start, from, 0, false, true) {
			return false
		}
		if jump && !write(opcode.MSGMoveJump, from, 0, true, true) {
			return false
		}
	}
	view.Phase = "executing_body_input"
	started := s.now()
	for i := 1; i < len(points); i++ {
		sample := points[i]
		wait := sample.At - s.now().Sub(started)
		if wait > 0 {
			s.mu.Unlock()
			err := s.waitBodyMotion(ctx, wait)
			s.mu.Lock()
			if err != nil {
				view.Phase, s.state.MotionUnconfirmed = "body_input_interrupted", true
				return false
			}
		}
		last := i == len(points)-1
		if f := s.destinationFlight; f != nil && f.release && f.airborne && !settling && !last {
			// Motion continues at its last written velocity up to the release
			// report. From that measured point onward only gravity remains.
			vertical, e := buddynav.PlanBodyGravityContext(ctx, s.navDataDir, s.posMap, sample.Point, bearing, sample.FallTime, verticalSpeed)
			if e != nil || len(vertical) < 2 {
				view.Phase = "released_fall_geometry_unavailable"
				s.state.MotionUnconfirmed = true
				return false
			}
			fallTime, horizontalSpeed, settling, airborne = sample.FallTime, 0, true, true
			p := navPosition(sample.Point)
			if !write(opcode.MSGMoveHeartbeat, p, sample.At, true, false) {
				return false
			}
			for j := range vertical {
				vertical[j].At += sample.At
			}
			points, i = vertical, 0
			continue
		}
		code := uint32(opcode.MSGMoveHeartbeat)
		fallTime = sample.FallTime
		if settling && fallTime == 0 && !last {
			fallTime = sourceAge + sample.At
		}
		inWater = sample.Swimming
		flying := airborne || fallTime > 0
		if inWater {
			code = opcode.MSGMoveStartSwim
		} else if last && flying {
			code = opcode.MSGMoveFallLand
		}
		point := position{x: sample.Point.X, y: sample.Point.Y, z: sample.Point.Z}
		if !write(code, point, sample.At, flying && !last, !settling) {
			return false
		}
	}
	fallTime = 0
	if write(opcode.MSGMoveStop, s.pos, 0, false, false) {
		view.Phase = "body_input_written"
		if settling {
			view.Phase = "body_settled_written"
		}
		s.followNav.Reset()
		s.targetMovement.nav.Reset()
		return true
	}
	return false
}

func (s *Service) waitBodyMotion(ctx context.Context, duration time.Duration) error {
	if s.bodyMotionWait != nil {
		return s.bodyMotionWait(ctx, duration)
	}
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

type bodyBackpedalKey struct{}

// observedRunBackSpeed is the body's own observed UnitMoveType 2 rate.
func observedRunBackSpeed(p *worldv1.PlayerState) float64 {
	for _, rate := range p.GetMovementRates() {
		if rate.GetMoveType() == 2 {
			if v := float64(rate.GetRate()); !math.IsNaN(v) && v >= 0.1 && v <= 14 {
				return v
			}
		}
	}
	return 0
}

func bodyMovementPacket(guid uint64, clock uint32, p position, passive uint32, elapsed time.Duration, bearing, speed, verticalSpeed float64, falling, moving bool) []byte {
	packet := movementPacket(guid, clock, p, moving)
	n := len(packedGUID(guid))
	flags := binary.LittleEndian.Uint32(packet[n:]) | passive
	if falling {
		flags |= 0x1000
	}
	binary.LittleEndian.PutUint32(packet[n:], flags)
	binary.LittleEndian.PutUint32(packet[n+26:], uint32(elapsed/time.Millisecond))
	if falling {
		for _, value := range []float32{float32(verticalSpeed), float32(math.Sin(bearing)), float32(math.Cos(bearing)), float32(speed)} {
			packet = binary.LittleEndian.AppendUint32(packet, math.Float32bits(value))
		}
	}
	return packet
}

// witnessPoseLocked writes one zero-distance heartbeat at the body's current
// pose. The realm never echoes own movement, so an own pose it left inferred
// (a settled self spline) is witnessed only by a pose this client wrote
// against the same position revision. Lua presses it; the outcome is factual:
// witness_pose_written, or witness_pose_refused with the reason.
//
// AzerothCore adopts a plain heartbeat's position with no correction
// (HandleMoverRelocation -> UpdatePosition) and silently drops client
// movement while the player's own move spline is not finalized. So the press
// writes only a pose the realm itself supplied: a received or already written
// pose, or an inferred one that is a finished realm spline's own end point.
// A dead-reckoned or acknowledged estimate (knockback_ack), an active realm
// spline, and a transport passenger are refused.
func (s *Service) witnessPoseLocked(ctx context.Context, r *actionsv1.BodyMovementRequest, w *worldv1.SnapshotResponse, passenger bool) *actionsv1.State {
	view := &actionsv1.BodyMovementState{SequenceId: r.SequenceId, VisitId: r.VisitId, Phase: "witness_pose_refused"}
	s.state.BodyMovement = view
	self := w.GetSelf()
	source := self.GetPositionInference()
	switch {
	case passenger || self.GetMovementFlags()&0x200 != 0:
		view.Detail = "body_on_transport"
	case self.GetMovementFlags()&0xff != 0 || s.state.Moving:
		view.Detail = "body_moving"
	case w.GetSelfMotionAuthority().GetTransportScope().GetSplineActive():
		view.Detail = "realm_spline_active"
	case self.GetPositionInferred() && source != "realm_spline_destination" && source != "realm_taxi_destination":
		view.Detail = "pose_not_realm_supplied"
		if source != "" {
			view.Detail += ":" + source
		}
	}
	if view.Detail != "" {
		return s.stateLocked()
	}
	s.state.Reason = ""
	if !s.movementLocked(ctx, opcode.MSGMoveHeartbeat, s.pos, false) {
		view.Detail = s.state.Reason
		if s.state.MotionUnconfirmed {
			view.Phase = "witness_pose_unconfirmed_no_retry"
		}
		if view.Detail == "" {
			view.Detail = "movement_not_written"
		}
		return s.stateLocked()
	}
	view.Phase, view.TransportWritten, view.PositionEstimated = "witness_pose_written", true, true
	view.X, view.Y, view.Z = s.pos.x, s.pos.y, s.pos.z
	return s.stateLocked()
}
