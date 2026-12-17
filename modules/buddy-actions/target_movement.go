package buddyactions

import (
	"context"
	"encoding/hex"
	"errors"
	"math"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/buddynav"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// targetMovementIntent caches a caller-selected physical destination. It never
// selects enemies, spells, party roles, or whether combat should continue.
// Each fresh Lua decision advances the route once; Tick cannot author a move.
type targetMovementIntent struct {
	view             actionsv1.TargetMovementState
	writerSession    string
	writerSelf       uint64
	writerEpoch      uint64
	until            time.Time
	nav              followNavigation
	constraintTarget position
	strideRequest    *actionsv1.ApproachTargetRequest
	// openRevision is the written pose of an ownerless approach whose forward
	// input this call left running. Only that exact pose may expire natively.
	openRevision  uint64
	transitProbe  approachTransitProbe
	transitActive bool
}

func (s *Service) targetMovementSnapshotLocked() *actionsv1.TargetMovementState {
	if s.targetMovement.view.TargetGuid == 0 {
		return nil
	}
	out := proto.Clone(&s.targetMovement.view).(*actionsv1.TargetMovementState)
	if !s.now().Before(s.targetMovement.until) && !out.Ready {
		out.Phase = "awaiting_movement_decision"
	}
	return out
}

func (s *Service) targetMovementActiveLocked() bool {
	return s.targetMovement.view.TargetGuid != 0 && s.targetMovement.view.VisitId == s.encounterVisit.revision &&
		(s.hostEncounterKey == "" || s.hostEncounterActiveLocked()) && s.now().Before(s.targetMovement.until)
}

// approachBodyUnavailableLocked reports why no client movement can be written
// for this body now, or "" when it can. These are physical facts about who
// moves the body, never a judgement about whether Lua should approach.
func (s *Service) approachBodyUnavailableLocked(w *worldv1.SnapshotResponse, stop bool) string {
	switch {
	case s.clientControlLost:
		// SMSG_CLIENT_CONTROL_UPDATE withdrew movement: the server moves the
		// body (fear, charm) and would not accept a client movement write.
		return "client_control_lost"
	case s.clientControlRestoring:
		return "client_control_restoring"
	}
	if reason := safeSelfCombat(w, s.selfGUID); reason != "" {
		return reason
	}
	if !s.refreshPositionLocked(w) {
		return "own_position_changed_while_moving"
	}
	if !stop && s.state.MotionUnconfirmed {
		return "earlier_motion_unconfirmed"
	}
	return ""
}

// ApproachTarget executes one ordinary ground-navigation step for an exact
// observed unit/corpse and requested geometric constraints. Range, LoS and
// behind are caller inputs, not a second Go combat/CC policy. Autoswing is
// deliberately preserved: closing on a runner must not cancel its attack.
func (s *Service) ApproachTarget(ctx context.Context, r *actionsv1.ApproachTargetRequest) (*actionsv1.State, error) {
	out, err := s.approachTarget(ctx, r)
	s.noteMovementCall(ctx, "approach_target", err)
	return out, err
}

func (s *Service) approachTarget(ctx context.Context, r *actionsv1.ApproachTargetRequest) (*actionsv1.State, error) {
	if r.GetSessionId() == "" || r.GetSelfGuid() == 0 || r.GetTargetGuid() == 0 || r.GetVisitId() == 0 ||
		!validTargetBandRequest(r) || math.IsNaN(float64(r.RangeYards)) || math.IsInf(float64(r.RangeYards), 0) || !r.Stop && r.RangeYards <= 0 {
		return nil, status.Error(codes.InvalidArgument, "current session, body, visit, exact target and finite positive range required")
	}
	r = proto.Clone(r).(*actionsv1.ApproachTargetRequest)
	token, supplied := modcb.IncomingPolicySpell(ctx)
	var tokenBytes [32]byte
	if n, err := hex.Decode(tokenBytes[:], []byte(token)); !supplied || err != nil || n != len(tokenBytes) || hex.EncodeToString(tokenBytes[:]) != token {
		return nil, status.Error(codes.PermissionDenied, "authenticated policy movement operation required")
	}
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.session == nil || r.SessionId != s.sessionID || r.SelfGuid != s.selfGUID {
		return nil, status.Error(codes.FailedPrecondition, "current connected body required")
	}
	w, err := s.snapshot(ctx, r.TargetGuid)
	if err != nil || !s.matchesCurrentEncounterVisitLocked(w) || r.VisitId != s.encounterVisit.revision || !s.admitsPolicyEncounterLocked(ctx, w) {
		return nil, status.Error(codes.FailedPrecondition, "current observed visit and its Lua writer required")
	}
	if reason := s.approachBodyUnavailableLocked(w, r.Stop); reason != "" {
		// Nothing is written. Name the exact physical fact so Lua can tell a
		// server-held body (fear, charm) from its own earlier uncertain write.
		return nil, status.Error(codes.FailedPrecondition, "current controllable own ground position required: "+reason)
	}
	ctx = modcb.ForwardPolicySpell(ctx)
	ctx = context.WithValue(ctx, routeTargetKey{}, r)
	s.targetMovementExecuting = true
	defer func() { s.targetMovementExecuting = false }()
	movement := &s.targetMovement
	movement.strideRequest = nil
	owner := s.movementOwner
	ownedStart := !s.state.Moving && owner.token != "" && s.now().Before(owner.until)
	if movement.view.TargetGuid != r.TargetGuid || movement.view.VisitId != r.VisitId || movement.view.RangeYards != r.RangeYards || movement.view.Behind != r.Behind || movement.view.RequireLos != r.RequireLos || movement.view.MinRangeYards != r.MinRangeYards || movement.view.ClearanceYards != r.ClearanceYards || !sameClearanceTargets(movement.view.ClearanceTargetGuids, r.ClearanceTargetGuids) ||
		movement.nav.selfRevision != s.positionRevision || movement.nav.mapID != s.posMap {
		movement.nav.Reset()
	}
	movement.view = actionsv1.TargetMovementState{TargetGuid: r.TargetGuid, VisitId: r.VisitId, RangeYards: r.RangeYards, Behind: r.Behind, RequireLos: r.RequireLos, MinRangeYards: r.MinRangeYards, ClearanceYards: r.ClearanceYards, ClearanceTargetGuids: append([]uint64(nil), r.ClearanceTargetGuids...)}
	movement.writerSession, movement.writerSelf, movement.writerEpoch = s.sessionID, s.selfGUID, s.hostEncounterEpoch
	movement.until = s.now().Add(encounterLeaseDuration)
	if r.Stop {
		movement.nav.Reset()
		movement.view.Phase = "stopped"
		// A distinct STOP owns a new cleanup attempt, not a replay of the
		// uncertain trip. The common explicit-stop path still validates its
		// current physical source and restores uncertainty if it cannot stop.
		movement.view.Ready = s.explicitStopLocked(ctx)
		if !movement.view.Ready {
			movement.view.Phase = "movement_stop_unconfirmed"
		}
		return s.stateLocked(), nil
	}
	if s.bodyMoving || s.state.CastPending || s.state.Traveling || s.state.InteractionOwner != "" || s.recovery.state.Active {
		movement.view.Phase = "movement_occupied"
		return s.stateLocked(), nil
	}
	target, known := targetMovementPosition(w, r.TargetGuid, s.posMap)
	if !known {
		movement.view.Phase = "target_position_unavailable"
		s.stopLocked(ctx)
		return s.stateLocked(), nil
	}
	hazards, complete := targetClearancePositions(w, r.ClearanceTargetGuids, s.posMap)
	if !complete {
		movement.view.Phase = "clearance_target_unavailable"
		s.stopLocked(ctx)
		return s.stateLocked(), nil
	}
	constrained := r.MinRangeYards > 0 || len(hazards) > 0
	ready, los := distance(s.pos, target) <= float64(r.RangeYards) && distance(s.pos, target) >= float64(r.MinRangeYards) && targetClearanceReady(s.pos, hazards, float64(r.ClearanceYards)), true
	if r.RequireLos {
		los = s.crowdControlLineOfSightLocked(ctx, s.pos, target)
	}
	if r.Behind {
		ready = ready && targetMovementBehind(s.pos, target)
	}
	ready = ready && los
	if ready {
		movement.nav.Reset()
		movement.view.Phase = "in_position"
		if !s.stopLocked(ctx) {
			movement.view.Phase = "movement_stop_unconfirmed"
			return s.stateLocked(), nil
		}
		// Facing is part of executing the requested position; never ATTACKSTOP.
		facing := s.pos
		facing.o = followFacing(facing, target)
		if math.Abs(math.Remainder(float64(facing.o-s.pos.o), 2*math.Pi)) > .05 && !s.movementLocked(ctx, opcode.MSGMoveSetFacing, facing, false) {
			movement.view.Phase = "facing_unconfirmed"
			return s.stateLocked(), nil
		}
		if constrained {
			fresh, err := s.snapshot(ctx, r.TargetGuid)
			current, known := targetMovementPosition(fresh, r.TargetGuid, s.posMap)
			currentHazards, complete := targetClearancePositions(fresh, r.ClearanceTargetGuids, s.posMap)
			valid := err == nil && known && complete && s.matchesCurrentEncounterVisitLocked(fresh) && r.VisitId == s.encounterVisit.revision &&
				safeSelfCombat(fresh, s.selfGUID) == "" && distance(current, target) <= .05 && distance(s.pos, current) >= float64(r.MinRangeYards) && distance(s.pos, current) <= float64(r.RangeYards) && targetClearanceReady(s.pos, currentHazards, float64(r.ClearanceYards))
			if !valid {
				movement.view.Phase = "range_band_observation_changed"
				return s.stateLocked(), nil
			}
		}
		movement.view.Ready = true
		return s.stateLocked(), nil
	}
	// A target beyond one ordinary route is first reached by the same verified
	// long legs as a plain approach, however far it is. Band, rear and
	// clearance geometry are solved once one route reaches the target.
	// The probe measures the same plain goal a transit leg is routed to.
	var transit *approachTransit
	plainGoal := targetMovementGoal(s.pos, target, float64(r.RangeYards), false, los)
	far, probeTimedOut := s.approachTransitLocked(ctx, r, plainGoal)
	if probeTimedOut {
		// An unfinished search measured no geometry; never report it as a
		// route refusal or treat the target as within one route.
		movement.nav.Reset()
		movement.view.Phase = "follow_navigation_timeout"
		s.stopLocked(ctx)
		return s.stateLocked(), nil
	}
	if far {
		// The requested clearances still bind every transit leg.
		transit = &approachTransit{hazards: hazards, clearance: float64(r.ClearanceYards)}
		ctx = context.WithValue(ctx, approachTransitKey{}, transit)
		constrained = false
	}
	if (transit != nil) != movement.transitActive {
		// A transit leg is never a solved band/flank route, and vice versa.
		movement.nav.Reset()
		movement.transitActive = transit != nil
	}
	goal := targetMovementGoal(s.pos, target, float64(r.RangeYards), r.Behind && transit == nil, los)
	regions, regionGUIDs := s.routeClearanceSet(ctx, w)
	clearanceBlocked := false
	// Which creatures' clearances refused the routes tried, as facts for Lua.
	// The goal is inside one only when every refused goal was.
	goalInside, blocking := true, map[uint64]bool{}
	plan := func(from, to position) []position {
		path, err := s.mapNavigationPath(ctx, s.navDataDir, s.posMap, from, to)
		if err != nil {
			return nil
		}
		path, err = routeAroundCreatures(ctx, s.navDataDir, s.posMap, path, regions, true)
		if err != nil {
			if errors.Is(err, buddynav.ErrGroundClearance) {
				clearanceBlocked = true
				var block *buddynav.ClearanceBlock
				if errors.As(err, &block) {
					goalInside = goalInside && block.GoalInside
					for _, i := range block.Regions {
						blocking[regionGUIDs[i]] = true
					}
				} else {
					goalInside = false
				}
			}
			return nil
		}
		return path
	}
	reportClearance := func() {
		movement.view.ClearanceBlock = "route_through_clearance"
		if goalInside {
			movement.view.ClearanceBlock = "goal_inside_clearance"
		}
		movement.view.ClearanceBlockingGuids = make([]uint64, 0, len(blocking))
		for _, guid := range regionGUIDs {
			if blocking[guid] {
				movement.view.ClearanceBlockingGuids = append(movement.view.ClearanceBlockingGuids, guid)
				delete(blocking, guid)
			}
		}
	}
	if constrained {
		remaining := append([]position{s.pos}, movement.nav.path[min(movement.nav.index, len(movement.nav.path)):]...)
		valid := len(remaining) > 1 && movement.nav.selfRevision == s.positionRevision && movement.nav.mapID == s.posMap && distance(movement.nav.expected, s.pos) <= .05 && distance(movement.constraintTarget, target) <= .05 &&
			targetBandPathValid(remaining, s.pos, target, float64(r.MinRangeYards), float64(r.RangeYards), hazards, float64(r.ClearanceYards)) &&
			(!r.RequireLos || s.crowdControlLineOfSightLocked(ctx, remaining[len(remaining)-1], target))
		if !valid {
			path := s.targetBandPathLocked(ctx, target, float64(r.MinRangeYards), float64(r.RangeYards), r.RequireLos, hazards, float64(r.ClearanceYards), plan)
			if len(path) < 2 {
				if prefix := s.approachPrefixLocked(target, plainGoal, hazards, float64(r.ClearanceYards), plan); prefix != nil {
					ctx, transit, goal = s.startApproachPrefixLocked(ctx, prefix, hazards, float64(r.ClearanceYards))
					constrained = false
					goto move
				}
				movement.nav.Reset()
				movement.view.Phase = "range_band_route_unavailable"
				s.stopLocked(ctx)
				return s.stateLocked(), nil
			}
			goal = path[len(path)-1]
			movement.nav = followNavigation{path: path, target: goal, expected: s.pos, selfRevision: s.positionRevision, mapID: s.posMap, arrival: goal, arrivalStop: .25, arrivalKnown: true}
			movement.constraintTarget = target
		} else {
			goal = movement.nav.target
		}
	}
	// Solve the caller's geometric constraints using the existing physical
	// route/LoS primitives. This chooses no target, spell or cast timing.
	if !constrained && transit == nil && (r.Behind || r.RequireLos && !los || len(regions) > 0) {
		path := movement.nav.path
		valid := len(path) > 0 && movement.nav.selfRevision == s.positionRevision && movement.nav.mapID == s.posMap &&
			distance(movement.constraintTarget, target) <= 1.5 &&
			(!r.Behind || targetMovementBehind(path[len(path)-1], target))
		if valid {
			goal = movement.nav.target
		} else {
			if r.Behind {
				path = sapFlankPath(s.pos, target, plan)
			} else if len(regions) > 0 && los {
				path = plan(s.pos, goal)
				if len(path) == 0 {
					// The nearest melee point can be inside a different pack.
					// Try the other ordinary reachable positions in the same band.
					path = s.targetBandPathLocked(ctx, target, 0, float64(r.RangeYards), r.RequireLos, nil, 0, plan)
				}
			} else {
				path = s.rangedPositionPathLocked(ctx, float64(r.RangeYards), target, plan)
			}
			if len(path) > 0 {
				goal = path[len(path)-1]
				movement.nav = followNavigation{path: path, target: goal, expected: s.pos, selfRevision: s.positionRevision, mapID: s.posMap,
					arrival: goal, arrivalStop: .25, arrivalKnown: true}
				movement.constraintTarget = target
			} else if prefix := s.approachPrefixLocked(target, plainGoal, hazards, float64(r.ClearanceYards), plan); r.Behind && prefix != nil {
				// Every flank point lies beyond one route: close in first.
				ctx, transit, goal = s.startApproachPrefixLocked(ctx, prefix, hazards, float64(r.ClearanceYards))
			} else if r.Behind {
				// Never cut through the body when the requested rear route
				// cannot be proved. A ranged LoS request can still advance
				// along its ordinary verified route and re-observe LoS.
				movement.nav.Reset()
				movement.view.Phase = "positioning_route_unavailable"
				if clearanceBlocked {
					movement.view.Phase = "rear_route_blocked_by_creature_clearance"
					reportClearance()
				}
				s.stopLocked(ctx)
				return s.stateLocked(), nil
			} else if clearanceBlocked {
				movement.nav.Reset()
				movement.view.Phase = "creature_clearance_route_unavailable"
				reportClearance()
				s.stopLocked(ctx)
				return s.stateLocked(), nil
			}
		}
	}
move:
	if constrained {
		fresh, err := s.snapshot(ctx, r.TargetGuid)
		freshTarget, known := targetMovementPosition(fresh, r.TargetGuid, s.posMap)
		freshHazards, complete := targetClearancePositions(fresh, r.ClearanceTargetGuids, s.posMap)
		unchanged := err == nil && known && complete && s.matchesCurrentEncounterVisitLocked(fresh) && fresh.Self.PositionRevision == w.Self.PositionRevision && distance(freshTarget, target) <= .05
		if unchanged {
			for i := range hazards {
				if distance(hazards[i], freshHazards[i]) > .05 {
					unchanged = false
					break
				}
			}
		}
		if !unchanged {
			movement.nav.Reset()
			movement.view.Phase = "range_band_observation_changed"
			s.stopLocked(ctx)
			return s.stateLocked(), nil
		}
	}
	if constrained {
		prior, _ := ctx.Value(movementPrewriteGuardKey{}).(movementPrewriteGuard)
		boundStart := s.pos
		boundSpeed := observedRunSpeed(s.lastWorld.GetSelf())
		ctx = context.WithValue(ctx, movementPrewriteGuardKey{}, movementPrewriteGuard(func(call context.Context, current *worldv1.SnapshotResponse) (*worldv1.SnapshotResponse, bool) {
			if prior != nil {
				var allowed bool
				current, allowed = prior(call, current)
				if !allowed {
					return current, false
				}
			}
			fresh, err := s.snapshot(call, r.TargetGuid)
			freshTarget, known := targetMovementPosition(fresh, r.TargetGuid, s.posMap)
			freshHazards, complete := targetClearancePositions(fresh, r.ClearanceTargetGuids, s.posMap)
			valid := err == nil && known && complete && s.matchesCurrentEncounterVisitLocked(fresh) && r.VisitId == s.encounterVisit.revision &&
				safeSelfCombat(fresh, s.selfGUID) == "" && s.admitsPolicyEncounterLocked(call, fresh) && boundSpeed > 0 && observedRunSpeed(fresh.GetSelf()) == boundSpeed && distance(s.pos, boundStart) <= .05 && distance(freshTarget, target) <= .05
			if valid {
				for i := range hazards {
					if distance(hazards[i], freshHazards[i]) > .05 {
						valid = false
						break
					}
				}
			}
			if valid {
				route := append([]position{s.pos}, s.followNav.path[min(s.followNav.index, len(s.followNav.path)):]...)
				valid = targetBandPathValid(route, s.pos, freshTarget, float64(r.MinRangeYards), float64(r.RangeYards), freshHazards, float64(r.ClearanceYards))
			}
			if !valid {
				s.state.Reason = "range_band_observation_changed_before_write"
				return fresh, false
			}
			return fresh, true
		}))
	}
	if transit != nil && len(r.ClearanceTargetGuids) != 0 {
		// Re-observe the requested hazards before every transit write; a
		// hazard that moved onto the remaining leg stops it.
		prior, _ := ctx.Value(movementPrewriteGuardKey{}).(movementPrewriteGuard)
		ctx = context.WithValue(ctx, movementPrewriteGuardKey{}, movementPrewriteGuard(func(call context.Context, current *worldv1.SnapshotResponse) (*worldv1.SnapshotResponse, bool) {
			if prior != nil {
				var allowed bool
				current, allowed = prior(call, current)
				if !allowed {
					return current, false
				}
			}
			fresh, err := s.snapshot(call, r.TargetGuid)
			freshHazards, complete := targetClearancePositions(fresh, r.ClearanceTargetGuids, s.posMap)
			route := append([]position{s.pos}, s.followNav.path[min(s.followNav.index, len(s.followNav.path)):]...)
			if err != nil || !complete || !(&approachTransit{hazards: freshHazards, clearance: transit.clearance}).clear(route) {
				s.state.Reason = "transit_clearance_changed_before_write"
				return fresh, false
			}
			return fresh, true
		}))
	}
	// Use the same complete navmesh route and speed-limited movement transport
	// as travel, with a separate cache so formation cannot corrupt this route.
	// A finite owner suppresses the normal follow ticks. Finish the first
	// ground stride inside this authenticated dispatch, before a stationary
	// spell or another Lua observation is needed to request the next step.
	var stride ownedTargetStride
	if ownedStart {
		movement.strideRequest = r
		defer func() {
			if movement.strideRequest == r {
				movement.strideRequest = nil
			}
		}()
		stride = ownedTargetStride{request: r, owner: owner, target: target, rawRevision: s.positionRevision,
			epoch: s.hostEncounterEpoch, writerUntil: s.hostEncounterUntil, wasProtected: s.targetProtection.blocks(r.TargetGuid, s.now())}
		ctx = stride.bind(s, ctx)
	}
	previous := s.followNav
	s.followNav = movement.nav
	ok := s.followFormationStepLocked(ctx, goal, .25)
	movement.nav = s.followNav
	if movement.nav.legVisit != 0 {
		movement.constraintTarget = movement.nav.legAnchor
	}
	s.followNav = previous
	s.targetMovementExecuting = false
	movement.view.Phase = "approaching"
	if !ok {
		movement.view.Phase = s.state.Reason
	}
	if transit != nil && movement.view.Phase == "transit_route_changed" {
		// One route reached the goal: the next dispatch at this body
		// revision uses the constrained solver instead of probing again.
		movement.transitProbe.transit = false
	}
	if stride.ctx != nil {
		if err := s.finishOwnedTargetStrideLocked(&stride); err != nil {
			return nil, err
		}
	}
	movement.openRevision = 0
	if s.state.Moving && !s.state.MotionUnconfirmed && !s.bodyMoving {
		movement.openRevision = s.posRevision
	}
	return s.stateLocked(), nil
}

// targetStrideExpiry ends a Lua approach's forward input that no later Lua call
// continued. It stays inside the ground stride horizon so the STOP and any
// server knockback order in the meantime use a measured position.
const targetStrideExpiry = 400 * time.Millisecond

// expireOpenTargetStrideLocked is the native expiry of one Lua approach START or
// heartbeat. It never authors a new route step: it writes the STOP that Lua's
// next decision would otherwise owe, at the point reached on the same verified
// segment. A newer write by any controller leaves the motion to that owner.
func (s *Service) expireOpenTargetStrideLocked(ctx context.Context) {
	m := &s.targetMovement
	if m.openRevision == 0 {
		return
	}
	if m.openRevision != s.posRevision || !s.state.Moving || s.state.MotionUnconfirmed || s.bodyMoving || !s.posKnown {
		m.openRevision = 0
		return
	}
	elapsed := s.now().Sub(s.posAt)
	if elapsed < targetStrideExpiry {
		return
	}
	open := m.openRevision
	m.openRevision = 0
	p := s.pos
	speed := observedRunSpeed(s.lastWorld.GetSelf())
	if speed > 0 && elapsed <= movementinfo.GroundStrideHorizon {
		travel := speed * elapsed.Seconds()
		if q, _, _, ok := followStride(s.pos, m.nav.path, m.nav.index, travel, 2); ok && math.Abs(float64(q.z-s.pos.z)) <= 2 && distance(s.pos, q) <= travel+.01 {
			p = q
			ctx = context.WithValue(ctx, navigationSpeedProofKey{}, &navigationSpeedProof{from: s.pos, speed: speed, elapsed: elapsed.Seconds()})
		}
	}
	s.state.Moving = false
	if !s.movementLocked(ctx, opcode.MSGMoveStop, p, false) && !s.state.MotionUnconfirmed {
		// Nothing was dispatched: the forward input still owes this STOP. Keep
		// the exact pose so the next tick retries it (a late STOP past the
		// stride horizon writes the last measured position, like other controllers).
		s.state.Moving = true
		if s.posRevision == open {
			m.openRevision = open
		}
		return
	}
	m.view.Phase = "stride_expired_awaiting_movement_decision"
	s.state.Reason = "target_stride_native_expiry"
}

func targetMovementBehind(self, target position) bool {
	dx, dy := float64(self.x-target.x), float64(self.y-target.y)
	return dx*math.Cos(float64(target.o))+dy*math.Sin(float64(target.o)) < 0
}

func targetMovementGoal(self, target position, radius float64, behind, los bool) position {
	// Leave room inside the requested range for the next observation. When LoS
	// is blocked, follow the complete route towards the unit until LoS opens.
	standoff := math.Max(0, radius-.75)
	if !los && !behind {
		standoff = 0
	}
	dx, dy := float64(self.x-target.x), float64(self.y-target.y)
	length := math.Hypot(dx, dy)
	if behind {
		dx, dy, length = -math.Cos(float64(target.o)), -math.Sin(float64(target.o)), 1
	}
	goal := target
	if length > 0 {
		goal.x += float32(dx / length * standoff)
		goal.y += float32(dy / length * standoff)
	}
	return goal
}

func targetMovementPosition(w *worldv1.SnapshotResponse, guid uint64, mapID uint32) (position, bool) {
	for _, p := range append([]*worldv1.PlayerState{w.GetSelf(), w.GetOwner()}, w.GetNearbyPlayers()...) {
		if p.GetGuid() == guid && p.GetPresent() && p.GetMapKnown() && p.GetMapId() == mapID && p.GetPositionKnown() {
			pos := playerPosition(p)
			return pos, finite(pos)
		}
	}
	for _, c := range append([]*worldv1.CorpseState{w.GetOwnCorpse()}, w.GetPlayerCorpses()...) {
		if c.GetGuid() == guid && !c.GetOwnerObservedAliveAfterCreation() && c.GetPresent() && c.GetMapKnown() && c.GetMapId() == mapID && c.GetPositionKnown() {
			pos := position{c.X, c.Y, c.Z, c.Orientation}
			return pos, finite(pos)
		}
	}
	for _, c := range append([]*worldv1.CreatureState{w.GetRequestedCreature(), w.GetOwnerTarget()}, w.GetNearbyCreatures()...) {
		if c.GetGuid() != guid || !c.GetPresent() || !c.GetMapKnown() || c.GetMapId() != mapID || !c.GetPositionKnown() {
			continue
		}
		pos, known, _ := creaturePosition(c)
		return pos, known
	}
	return position{}, false
}

// approachTransitKey carries an approach whose target lies beyond one
// ordinary navigation route. It travels by verified long legs toward the
// observed target while keeping the request's own clearances.
type approachTransitKey struct{}

type approachTransit struct {
	hazards   []position
	clearance float64
	// prefix marks an ordinary route that stops approachTransitYards short
	// of the target, used when every constrained point lies beyond one route.
	prefix bool
}

// approachPrefixLocked returns the part of the plain route that keeps at least
// approachTransitYards from the target and clear of every requested hazard,
// or nil when it would make no progress.
func (s *Service) approachPrefixLocked(target, plainGoal position, hazards []position, clearance float64, plan func(from, to position) []position) []position {
	if distance(s.pos, target) <= approachTransitYards {
		return nil
	}
	path := plan(s.pos, plainGoal)
	last := 0
	for i, p := range path {
		if distance(p, target) < approachTransitYards {
			break
		}
		last = i
	}
	if last == 0 || distance(path[last], s.pos) < 1 {
		return nil
	}
	prefix := append([]position(nil), path[:last+1]...)
	if !(&approachTransit{hazards: hazards, clearance: clearance}).clear(prefix) {
		return nil
	}
	return prefix
}

func (s *Service) startApproachPrefixLocked(ctx context.Context, prefix, hazards []position, clearance float64) (context.Context, *approachTransit, position) {
	transit := &approachTransit{hazards: hazards, clearance: clearance, prefix: true}
	end := prefix[len(prefix)-1]
	m := &s.targetMovement
	m.nav = followNavigation{path: prefix, target: end, expected: s.pos, selfRevision: s.positionRevision, mapID: s.posMap,
		arrival: end, arrivalStop: .25, arrivalKnown: true}
	m.transitActive = true
	return context.WithValue(ctx, approachTransitKey{}, transit), transit, end
}

// clear reports whether every segment of a leg keeps the requested distance
// from every requested hazard.
func (t *approachTransit) clear(path []position) bool {
	if t == nil || len(t.hazards) == 0 || t.clearance <= 0 {
		return true
	}
	for i := 1; i < len(path); i++ {
		for _, h := range t.hazards {
			if segmentDistance(path[i-1], path[i], h) < t.clearance {
				return false
			}
		}
	}
	return true
}

// approachTransitYards is the straight-line distance beyond which a target may
// be out of reach of one ordinary route. Closer targets never pay the probe.
const approachTransitYards = 60

// A route-length verdict is reused only for the same body revision and goal,
// so a repeated dispatch without movement does not search again.
const approachTransitProbeInterval = 2 * time.Second

type approachTransitProbe struct {
	target   uint64
	visit    uint64
	revision uint64
	from     position
	to       position
	at       time.Time
	transit  bool
}

// Plain approaches already continue by legs inside the follow step; only a
// band, rear or clearance request needs this separate probe.
func (s *Service) approachTransitLocked(ctx context.Context, r *actionsv1.ApproachTargetRequest, goal position) (far, timedOut bool) {
	if s.planLegPath == nil || !r.Behind && r.MinRangeYards == 0 && len(r.ClearanceTargetGuids) == 0 ||
		distance(s.pos, goal) <= approachTransitYards {
		return false, false
	}
	p, now := &s.targetMovement.transitProbe, s.now()
	if p.target == r.TargetGuid && p.visit == r.VisitId && p.revision == s.positionRevision && now.Sub(p.at) < approachTransitProbeInterval &&
		distance(p.from, s.pos) <= .05 && distance(p.to, goal) <= .05 {
		return p.transit, false
	}
	probeCtx, cancel := context.WithTimeout(ctx, s.followPlanBudget(false))
	defer cancel()
	_, err := s.mapNavigationPath(probeCtx, s.navDataDir, s.posMap, s.pos, goal)
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || probeCtx.Err() != nil && !followRouteLengthExceeded(err) {
		return false, true
	}
	*p = approachTransitProbe{target: r.TargetGuid, visit: r.VisitId, revision: s.positionRevision, from: s.pos, to: goal, at: now, transit: followRouteLengthExceeded(err)}
	return p.transit, false
}

// errTransitEnded means one ordinary route now reaches a transit approach's
// goal. The band, rear or clearance solver plans it on the next dispatch.
var errTransitEnded = errors.New("one route now reaches the target; constrained approach replans")
