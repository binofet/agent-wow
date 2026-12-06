package buddyactions

import (
	"context"
	"time"

	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/movementflags"
)

type followObservation struct {
	target                                        position
	guid, visit, followRevision, positionRevision uint64
	worldRevision                                 uint64
	mapID                                         uint32
}

const lastSeenFormationPhase = "following_last_seen_position"

func (s *Service) rememberFollowDestinationLocked(w *worldv1.SnapshotResponse, observedForFollow bool) {
	o := w.GetOwner()
	prior := s.lastSeenFollow
	if !s.matchesCurrentEncounterVisitLocked(w) || !o.GetPresent() ||
		prior.visit == w.VisitRevision && w.ObservedPackets < prior.worldRevision {
		return
	}
	// The Lua goal binds to the exact sighting it received. A concurrent
	// native read can disprove that sighting's eligibility, but cannot move
	// the Lua-selected destination to a point the policy never received.
	if o.GetGuid() != s.ownerGUID || !o.GetAliveKnown() || !o.GetAlive() || !o.GetMapKnown() || o.MapId != w.Self.MapId || !o.GetPositionKnown() || o.GetPositionInferred() || !finite(playerPosition(o)) || !o.GetMovementFlagsKnown() || !swimFollowCompatible(o.MovementFlags, o.ExtraMovementFlags) {
		s.lastSeenFollow = followObservation{visit: w.VisitRevision, worldRevision: w.ObservedPackets}
		return
	}
	if observedForFollow {
		s.lastSeenFollow = followObservation{target: playerPosition(o), guid: o.Guid, visit: w.VisitRevision,
			followRevision: s.followRevision, positionRevision: o.PositionRevision, mapID: o.MapId, worldRevision: w.ObservedPackets}
	}
}

func (o followObservation) ownerAbsent(w *worldv1.SnapshotResponse) bool {
	p := w.GetOwner()
	return !p.GetPresent() && (p.GetGuid() == 0 || p.Guid == o.guid) && (!p.GetMapKnown() || p.MapId == o.mapID)
}

func (s *Service) lastSeenCurrentLocked(ctx context.Context, d destinationOwner, w *worldv1.SnapshotResponse) bool {
	o := s.lastSeenFollow
	if !d.lastSeen || o.guid == 0 || d.guid != o.guid || o.target != d.target || o.followRevision != s.followRevision {
		return false
	}
	current := func(view *worldv1.SnapshotResponse) bool {
		me := view.GetSelf()
		if !d.localCurrent(s, s.now()) || !s.matchesCurrentEncounterVisitLocked(view) || view.VisitRevision != o.visit || me.MapId != o.mapID ||
			!o.ownerAbsent(view) || d.formation && (!s.boundFollowFormationGoalLocked(s.followGoal, view) || s.followGoal.lastSeenRevision != o.positionRevision) ||
			d.mountedLastSeen != (me.UnitFlags&movementflags.Mounted != 0) || d.mountedLastSeen && s.swimming {
			return false
		}
		selfOK := func(f, x uint32) bool {
			return destinationSelfMode(view, f, x) || x == 0 && f == 0x1000 && s.routeProvesPriorFall(view, s.swimFollow.motion)
		}
		return safeQuestCharacterFlags(view, s.selfGUID, selfOK, s.groundTravelUnitFlags(me)) == ""
	}
	if !current(w) || !s.currentHealPartyLocked(ctx)[d.guid] {
		return false
	}
	fresh, err := s.readWorldSnapshot(ctx)
	return err == nil && current(fresh) && fresh.Self.PositionRevision == w.Self.PositionRevision
}

func (s *Service) followLastSeenLocked(ctx context.Context, w *worldv1.SnapshotResponse, now time.Time) bool {
	mounted := w.GetSelf().GetUnitFlags()&movementflags.Mounted != 0
	if w.GetOwner().GetPresent() {
		// A dry last-seen leg ends at reacquisition. An ongoing water or
		// airborne transition retains its normal physical custody.
		if s.swimFollow.owner.lastSeen && (s.swimFollow.owner.mountedLastSeen || mounted || s.swimFollow.owner.formation && !s.swimming && s.swimFollow.motion == nil) {
			s.swimFollow = swimFollowRoute{}
		}
		return false
	}
	last := s.lastSeenFollow
	goal := s.followGoal
	owned := last.positionRevision != 0 && goal.lastSeenRevision == last.positionRevision && goal.owner == last.guid &&
		goal.target.Position == last.target && s.boundFollowFormationGoalLocked(goal, w)
	if !s.state.Following && !owned || s.navDataDir == "" || last.guid == 0 {
		return false
	}
	d := destinationOwner{lastSeen: true, formation: owned, mountedLastSeen: mounted, guid: last.guid, followRevision: last.followRevision, target: last.target}
	if !s.lastSeenCurrentLocked(ctx, d, w) || !s.refreshPositionLocked(w) {
		return false
	}
	if distance(s.pos, last.target) <= 1.5 {
		s.lastStep = now
		if s.stopLocked(ctx) {
			s.state.Reason = "at_last_seen_follow_position"
		}
		return true
	}
	r := &s.swimFollow
	if r.owner != d || len(r.path) == 0 || r.revision != s.positionRevision || r.mapID != s.posMap || distance(r.expected, s.pos) > .05 {
		if r.owner == d && now.Before(r.nextPlan) {
			s.state.Reason = "last_seen_follow_replan_wait"
			return true
		}
		*r = swimFollowRoute{owner: d, target: last.target, expected: s.pos, mapID: s.posMap, revision: s.positionRevision, nextPlan: now.Add(750 * time.Millisecond)}
		planCtx, cancel := destinationPlanningContext(ctx)
		defer cancel()
		path, err := s.mapNavigationPath(planCtx, s.navDataDir, s.posMap, s.pos, last.target)
		if err == nil && !s.swimming {
			r.path, r.wet = path, make([]bool, len(path))
			s.state.NavReason = "client_ground_navmesh_last_seen"
		} else {
			if mounted || !waterMovementAllowed(w) {
				s.stopLocked(ctx)
				s.state.Reason = "last_seen_follow_route_unavailable"
				return true
			}
			next, e := s.planMixedDestination(planCtx, s.navDataDir, s.posMap, s.pos, last.target, observedRunSpeed(w.Self), s.swimming, destinationGravitySource(w, s.pos), nil)
			if e != nil {
				s.stopLocked(ctx)
				s.state.Reason = "last_seen_follow_route_unavailable"
				s.state.NavReason = navigationDiagnostic(e, s.navDataDir)
				return true
			}
			r.path, r.wet, r.drop = next.path, next.wet, next.drop
			s.state.NavReason = "client_mixed_ground_swim_last_seen"
		}
		s.state.NavAvailable = true
		if ctx.Err() != nil {
			s.state.Reason = "last_seen_destination_route_ready"
			return true
		}
	}
	s.lastStep = now
	if s.advanceDestinationLocked(ctx, r, now.Sub(s.posAt).Seconds()) {
		s.state.Reason = lastSeenFormationPhase
	}
	return true
}
