package buddyactions

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/areatriggerreference"
	"github.com/agent-wow/agent-wow/pkg/buddynav"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// Normal Acore MiscHandler/QueryHandler/Player protocol. Release is one byte;
// corpse query is empty; reclaim is the actual own corpse's raw GUID. Neither
// a successful write nor corpse disappearance is evidence of being alive.
const ghostFlag = uint32(0x10)
const ghostWaterWalking = uint32(0x10000000)

func planRecoveryNavigation(ctx context.Context, root string, mapID uint32, from, corpse position, arrival float64) ([]position, error) {
	return recoveryLegWithProgress(ctx, buddynav.PlanRecoveryLegRangeContext, buddynav.PlanRecoveryLegProgressContext, root, mapID, from, corpse, arrival)
}

type recoveryLegPlanner func(context.Context, string, uint32, buddynav.Point, buddynav.Point, float64) ([]buddynav.Point, error)

// recoveryPartialMinProgress is the least straight-line gain toward the
// destination that a partial leg must prove before the ghost may walk it.
const recoveryPartialMinProgress = 5

// A complete corridor is preferred. When the bounded search cannot reach the
// destination (long outdoor graveyard-to-entrance runs), walk one verified
// partial leg that strictly approaches it. Each call replans from the actual
// new pose, so a dead end stops making progress and is reported unavailable
// instead of looping.
func recoveryLegWithProgress(ctx context.Context, complete, progress recoveryLegPlanner, root string, mapID uint32, from, corpse position, arrival float64) ([]position, error) {
	a, b := buddynav.Point{X: from.x, Y: from.y, Z: from.z}, buddynav.Point{X: corpse.x, Y: corpse.y, Z: corpse.z}
	points, err := complete(ctx, root, mapID, a, b, arrival)
	if err != nil && ctx.Err() == nil && progress != nil {
		partial, partialErr := progress(ctx, root, mapID, a, b, arrival)
		var incomplete *buddynav.PartialGuidance
		if (partialErr == nil || errors.As(partialErr, &incomplete)) && len(partial) >= 2 {
			end := partial[len(partial)-1]
			if distance(position{x: end.X, y: end.Y, z: end.Z}, corpse) <= distance(from, corpse)-recoveryPartialMinProgress {
				points, err = partial, nil
			} else {
				err = fmt.Errorf("%w; partial leg made no progress toward destination", err)
			}
		} else if partialErr != nil {
			err = fmt.Errorf("%w; partial leg: %v", err, partialErr)
		}
	}
	if err != nil {
		return nil, err
	}
	path := make([]position, len(points))
	for i, p := range points {
		path[i] = position{x: p.X, y: p.Y, z: p.Z}
	}
	return path, nil
}

type deathRecovery struct {
	state                        actionsv1.RecoveryState
	combat                       personalCombat
	delayAt, delayUntil          time.Time
	delayEpoch                   uint64
	queryPending                 bool
	lifeKnown, lastObservedAlive bool
	lifeVisit, lifePackets       uint64
	path                         []position
	index                        int
	mapID                        uint32
	revision                     uint64
	expected                     position
	pathTarget                   position
	entryOperation               *actionsv1.AreaTriggerOperation
	token                        string
	releasePositionRevision      uint64
	releaseMap                   uint32
	graveyardPoseObserved        bool
}

// Packet evidence is independent of release/resurrection policy. A hit alone
// does not advance the observed death epoch or settle any action.
type personalCombat struct {
	visit, killTarget, killRevision uint64
	source, candidate               uint64
	candidateAt                     time.Time
	melee                           incomingMelee
}

// Retain a bounded set of distinct player sources. A new hit updates only that
// player's clock. Age is an observation. Lua chooses the relevance window.
type incomingMelee [16]struct {
	source uint64
	at     time.Time
}

func (hits *incomingMelee) record(source uint64, now time.Time) {
	i := 0
	for i < len(hits)-1 && hits[i].source != 0 && hits[i].source != source {
		i++
	}
	copy(hits[1:i+1], hits[:i])
	hits[0].source, hits[0].at = source, now
}

func (hits *incomingMelee) age(source uint64, now time.Time) *uint64 {
	for i := range hits {
		if hits[i].source == 0 {
			break
		}
		if hits[i].source == source {
			if elapsed := now.Sub(hits[i].at); elapsed >= 0 {
				return proto.Uint64(uint64(elapsed.Milliseconds()))
			}
			break
		}
	}
	return nil
}

const overkillObservationWindow = 3 * time.Second

// The socket and Actions count visits separately. Compare the packet to the
// scope captured at world entry, not the local visit number or motion counter.
func (s *Service) personalCombatScopeLocked(scope *modv1.TransportScope) bool {
	return s.encounterVisit.bound && s.recovery.combat.visit == s.encounterVisit.revision &&
		samePortalCoreVisit(s.summoning.visitScope, scope) && scope.SelfGuid == s.selfGUID &&
		scope.MapId == s.encounterVisit.mapID
}

func (s *Service) observeOverkillLocked(scope *modv1.TransportScope, source uint64, damage, excess uint32) {
	r, c := &s.recovery, &s.recovery.combat
	if !s.personalCombatScopeLocked(scope) || !r.lastObservedAlive || damage == 0 {
		return
	}
	// Exact lethal and nonlethal hits both report zero. A second conflicting
	// hit before the life observation makes the attribution ambiguous.
	now := s.now()
	if !c.candidateAt.IsZero() && now.Sub(c.candidateAt) <= overkillObservationWindow {
		if source != c.candidate || excess == 0 || excess >= damage {
			c.candidate = 0
		}
		return
	}
	if excess > 0 && excess < damage {
		c.candidate, c.candidateAt = 0, now
		if source>>48 == 0 {
			c.candidate = source
		}
	}
}

func (r *deathRecovery) snapshot(now time.Time) *actionsv1.RecoveryState {
	s := proto.Clone(&r.state).(*actionsv1.RecoveryState)
	s.Enabled = true // Compatibility capability fact, never an ordinary off switch.
	s.CorpseQueryPending = r.queryPending
	if s.ReclaimDelayKnown && now.Before(r.delayUntil) {
		s.ReclaimDelayRemainingMs = uint64(r.delayUntil.Sub(now).Milliseconds())
	}
	return s
}

func (s *Service) recoveryStateLocked() *actionsv1.RecoveryState {
	now := s.now()
	out := s.recovery.snapshot(now)
	if c := &s.recovery.combat; s.encounterVisit.bound && c.visit == s.encounterVisit.revision {
		out.CombatVisitId, out.DeathOverkillSourceGuid = c.visit, c.source
		out.PersonalKillTargetGuid, out.PersonalKillRevision = c.killTarget, c.killRevision
	}
	if out.CorpseQueryKnown && out.CorpseFound && out.CorpseLocation.GetKnown() && out.CorpseLocation.GetMapKnown() && out.CorpseLocation.MapId != out.CorpseMapId {
		for _, row := range areatriggerreference.All() {
			if row.SourceMap == out.CorpseLocation.MapId && row.DestinationMap == out.CorpseMapId {
				out.CorpseEntrances = append(out.CorpseEntrances, &actionsv1.AreaTriggerVolume{TriggerId: row.ID, SourceMapId: row.SourceMap, DestinationMapId: row.DestinationMap, X: row.X, Y: row.Y, Z: row.Z, Radius: row.Radius, Length: row.Length, Width: row.Width, Height: row.Height, Orientation: row.Orientation, ReferenceOnly: true})
			}
		}
	}
	if offer := s.resurrectionOffer; offer != nil {
		age := now.Sub(offer.observedAt).Milliseconds()
		if age < 0 {
			age = 0
		}
		out.ResurrectionOffer = &actionsv1.ResurrectionOffer{CasterGuid: offer.caster, Revision: offer.revision,
			DeathEpoch: offer.epoch, AgeMs: uint64(age), ResponseAttempted: offer.consumed, ResponseWritten: offer.written,
			OutcomeUnknown: offer.unknown, ResurrectionSickness: offer.sickness}
		if offer.reclaimDelay != nil {
			out.ResurrectionOffer.ReclaimDelayMs = proto.Uint32(*offer.reclaimDelay)
		}
	}
	return out
}

func (s *Service) Recovery(ctx context.Context, request *actionsv1.ToggleRequest) (*actionsv1.State, error) {
	if request == nil {
		return nil, status.Error(codes.InvalidArgument, "recovery toggle required")
	}
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, status.Error(codes.FailedPrecondition, "session is closing")
	}
	// Compatibility input no longer owns a standing recovery enable switch.
	// Attached policy callers queue an ensure request; a direct old toggle can
	// only reconcile this body's existing physical motion, never disable Lua.
	s.recovery.state.Enabled = true
	if !request.Enabled && s.recoveryOwnsLocked() {
		s.finishRecoveryMotionLocked(ctx, "stopped", "legacy_stop_of_owned_physical_motion")
	}

	return s.stateLocked(), nil
}

func recoveryLifeSelf(w *worldv1.SnapshotResponse, self uint64) bool {
	p := w.GetSelf()
	return p != nil && p.Guid == self && p.Present && p.MapKnown && p.AliveKnown && p.HealthKnown && p.MaxHealth > 0 && p.Health <= p.MaxHealth
}

func recoverySelf(w *worldv1.SnapshotResponse, self uint64) bool {
	return recoveryLifeSelf(w, self) && w.Self.PositionKnown && finite(playerPosition(w.Self))
}
func ghostSelf(w *worldv1.SnapshotResponse, self uint64) bool {
	if !recoverySelf(w, self) {
		return false
	}
	p := w.Self
	return !p.Alive && p.PlayerFlags&ghostFlag != 0 && p.MovementFlagsKnown && p.MovementFlags&^uint32(0x1ff|ghostWaterWalking) == 0 && p.ExtraMovementFlags == 0 && p.UnitFlagsKnown && p.UnitFlags&(1|4|0x40000|0x80000|0x100000|0x400000|0x800000|0x1000000|0x2000000|0x8000000) == 0 && p.SpeedsKnown && !math.IsNaN(float64(p.RunSpeed)) && p.RunSpeed >= 7 && p.RunSpeed <= 10.51
}
func (s *Service) recoveryOwnsLocked() bool {
	return s.recovery.token != "" && s.state.InteractionOwner == "recovery" && s.interactionToken == s.recovery.token
}

// A physical owner is retired only after its STOP is known. Unknown transport
// and definite pre-write STOP refusal retain custody for fresh reconciliation.
func (s *Service) finishRecoveryMotionLocked(ctx context.Context, phase, reason string) bool {
	r := &s.recovery
	if s.recoveryOwnsLocked() {
		if !s.stopLocked(ctx) || s.state.MotionUnconfirmed {
			r.state.MovementUnconfirmed = s.state.MotionUnconfirmed
			r.state.Reason = "waiting_for_owned_stop"
			return false
		}
		s.state.InteractionOwner = ""
		s.interactionToken = ""
	}
	r.token = ""
	r.path = nil
	r.state.Active = false
	r.state.MovementUnconfirmed = false
	r.state.Phase = phase
	r.state.Reason = reason
	return true
}

// Both the locked actuator and the unlocked encounter read observe life.
// A delayed read must not reopen an older life after a newer death (or revive).
func (r *deathRecovery) newerLifeThan(w *worldv1.SnapshotResponse) bool {
	return r.lifeVisit > w.VisitRevision || (r.lifeVisit == w.VisitRevision && r.lifePackets > w.ObservedPackets)
}

// Life identity is raw observation bookkeeping, independent of recovery policy
// enablement. A new positive death retires only that death's packet reservations.
func (s *Service) observeRecoveryLifeLocked(w *worldv1.SnapshotResponse) {
	r := &s.recovery
	p := w.GetSelf()
	if p == nil || p.Guid != s.selfGUID || !p.Present || !p.AliveKnown || !p.HealthKnown || p.MaxHealth == 0 || p.Health > p.MaxHealth {
		return
	}
	if w.VisitRevision < s.encounterVisit.revision || r.newerLifeThan(w) {
		return
	}
	r.lifeVisit, r.lifePackets = w.VisitRevision, w.ObservedPackets
	c := &r.combat
	if !s.matchesCurrentEncounterVisitLocked(w) {
		*c = personalCombat{}
	} else if c.visit != w.VisitRevision {
		*c = personalCombat{visit: w.VisitRevision}
	}
	if !p.Alive && (!r.lifeKnown || r.lastObservedAlive) {
		c.melee = incomingMelee{}
		c.source = 0
		// The two packet queues can be sampled a little apart. Never carry
		// a stale hit into an unrelated death or a later life.
		if age := s.now().Sub(c.candidateAt); c.candidate != 0 && age >= 0 && age <= overkillObservationWindow {
			c.source = c.candidate
		}
		c.candidate, c.candidateAt = 0, time.Time{}
		r.state = actionsv1.RecoveryState{Enabled: true, Active: r.state.Active,
			DeathEpoch: r.state.DeathEpoch + 1, Phase: "observed_death", MovementUnconfirmed: s.state.MotionUnconfirmed,
			ReclaimDelayKnown: r.delayEpoch == r.state.DeathEpoch+1}
		r.queryPending = false
		r.entryOperation = nil
		r.path = nil
		r.releasePositionRevision, r.releaseMap = 0, 0
		r.graveyardPoseObserved = false
		if offer := s.resurrectionOffer; offer != nil && offer.epoch != r.state.DeathEpoch {
			s.resurrectionOffer = nil
		}
	}
	r.lifeKnown, r.lastObservedAlive = true, p.Alive
	if p.Alive && r.state.DeathEpoch != 0 {
		r.state.AliveObserved = true
		if p.Health > 0 && p.PlayerFlags&ghostFlag == 0 {
			s.resurrectionOffer = nil
		}
		if r.token == "" {
			r.state.Phase = "alive_observed"
			r.state.Reason = "actual_alive_receipt_shared_Lua_resource_policy"
		}
	}
	if !p.Alive && p.PlayerFlags&ghostFlag != 0 {
		r.state.GhostObserved = true
		if !r.state.ReleaseAttempted || (p.PositionRevision != r.releasePositionRevision || p.MapId != r.releaseMap) && p.MovementFlagsKnown && p.MovementFlags&0xff == 0 {
			r.graveyardPoseObserved = true
		}
	}
	if !p.Alive && ghostSelf(w, s.selfGUID) && r.entryOperation != nil && !r.state.CorpseEntryDestinationObserved {
		s.observeScopedTriggerDestinationLocked(r.entryOperation, w)
		if r.entryOperation.DestinationObserved && p.MapId == r.state.CorpseMapId {
			r.state.CorpseEntryDestinationObserved = true
			// This is a new positively witnessed map visit. The exterior query is not
			// an interior corpse position; permit one explicit fresh query, never entry replay.
			r.state.CorpseQueryKnown = false
			r.state.CorpseFound = false
			r.state.CorpseLocation = nil
			r.queryPending = false
			r.path = nil
		}
	}
	r.state.GhostMovementSupported = ghostSelf(w, s.selfGUID) && r.graveyardPoseObserved && !s.clientControlLost && !s.clientControlRestoring
	// Fresh authoritative graveyard correction settles old unknown motion; it
	// does not send or resume movement. Lua still requests any required STOP.
	if r.state.GhostMovementSupported && s.state.MotionUnconfirmed && (p.PositionRevision != s.positionRevision || p.MapId != s.posMap) && p.MovementFlagsKnown && p.MovementFlags&0xff == 0 {
		s.refreshPositionLocked(w)
	}
	r.state.MovementUnconfirmed = s.state.MotionUnconfirmed
	r.state.OwnCorpse = nil
	if c := w.OwnCorpse; c != nil {
		r.state.OwnCorpse = &actionsv1.RecoveryCorpse{Guid: c.Guid, OwnerGuid: c.OwnerGuid, Present: c.Present, FlagsKnown: c.FlagsKnown, Flags: c.Flags,
			Position: &actionsv1.ClientPosition{Known: c.PositionKnown, MapKnown: c.MapKnown, MapId: c.MapId, X: c.X, Y: c.Y, Z: c.Z, Revision: c.PositionRevision}}
	}
}

// Native maintenance only reconciles an existing physical execution. It never
// chooses release, a route, reclaim, a recovery deadline or a future retry.
func (s *Service) recoveryTickLocked(ctx context.Context) bool {
	r := &s.recovery
	if r.token == "" {
		return false
	}
	if !s.recoveryOwnsLocked() {
		r.token = ""
		r.path = nil
		r.state.Active = false
		return false
	}
	w, err := s.snapshot(ctx)
	if err != nil || !recoverySelf(w, s.selfGUID) {
		s.stopLocked(ctx)
		r.state.Reason = "waiting_for_actual_self_observation"
		return true
	}
	if s.controlRecoveryLocked(ctx) {
		r.state.Reason = "waiting_for_controllable_position_before_owned_stop"
		return true
	}
	w = s.lastWorld
	if !recoverySelf(w, s.selfGUID) {
		return true
	}
	if w.Self.Alive {
		r.state.AliveObserved = true
		r.state.Phase = "alive_observed"
		if s.controlRecoveryLocked(ctx) {
			r.state.Reason = "waiting_for_controllable_position_before_owned_stop"
			return true
		}
		w = s.lastWorld
		if !recoverySelf(w, s.selfGUID) || !w.Self.Alive {
			return true
		}
		s.refreshPositionLocked(w)
		return !s.finishRecoveryMotionLocked(ctx, "alive_observed", "actual_alive_receipt_shared_Lua_resource_policy")
	}
	// This is the existing finite interaction write lease, not a gameplay
	// deadline. No fresh Lua input means physical travel must stop.
	if !s.now().Before(s.interactionUntil) {
		s.refreshPositionLocked(w)
		s.advanceRecoveryLegLocked(ctx, w)
		return !s.finishRecoveryMotionLocked(ctx, "movement_lease_expired", "fresh_Lua_input_required")
	}
	s.advanceRecoveryLegLocked(ctx, w)
	return true
}

// Lua pressed this exact verified leg and its finite lease is still owned.
// Keep the actual walked pose current between presses so a later checkpoint
// or the lease-expiry STOP reports where the ghost is, rather than the leg's
// start. It never chooses a new leg, retries, or extends the lease.
func (s *Service) advanceRecoveryLegLocked(ctx context.Context, w *worldv1.SnapshotResponse) {
	r := &s.recovery
	if r.path == nil || !s.state.Moving || s.state.MotionUnconfirmed || !s.posKnown || !ghostSelf(w, s.selfGUID) ||
		w.Self.MapId != r.mapID || w.Self.PositionRevision != r.revision || distance(s.pos, r.expected) > .05 {
		return
	}
	if ok, _ := s.navigationStepResultLocked(ctx, r.path, &r.index, finite, float64(w.Self.RunSpeed), true); ok || !s.state.MotionUnconfirmed {
		r.expected = s.pos
	}
}

func sameRecoveryCorpse(a, b *worldv1.CorpseState) bool {
	return a != nil && b != nil && a.Guid == b.Guid && a.OwnerGuid == b.OwnerGuid && a.Present && a.MapKnown && a.MapId == b.MapId && a.PositionKnown && a.X == b.X && a.Y == b.Y && a.Z == b.Z && a.PositionRevision == b.PositionRevision && a.FlagsKnown && a.Flags == b.Flags && a.Flags&1 == 0
}

func (s *Service) recoveryPacketLocked(op uint32, payload []byte) (bool, error) {
	r := &s.recovery
	switch op {
	case opcode.MSGCorpseQuery:
		if len(payload) == 1 && payload[0] == 0 {
			if r.queryPending {
				r.state.CorpseQueryRevision++
				r.state.CorpseQueryKnown = true
				r.state.CorpseFound = false
				r.queryPending = false
			}
			return true, nil
		}
		if len(payload) != 25 || payload[0] != 1 || binary.LittleEndian.Uint32(payload[21:]) != 0 {
			return true, errors.New("invalid corpse query response")
		}
		mapID, actual := binary.LittleEndian.Uint32(payload[1:]), binary.LittleEndian.Uint32(payload[17:])
		p := position{x: math.Float32frombits(binary.LittleEndian.Uint32(payload[5:])), y: math.Float32frombits(binary.LittleEndian.Uint32(payload[9:])), z: math.Float32frombits(binary.LittleEndian.Uint32(payload[13:]))}
		if mapID > 10000 || actual > 10000 || !finite(p) {
			return true, errors.New("invalid corpse query location")
		}
		if r.queryPending {
			r.state.CorpseQueryRevision++
			r.state.CorpseQueryKnown = true
			r.state.CorpseFound = true
			r.state.CorpseMapId = actual
			r.state.CorpseLocation = &actionsv1.ClientPosition{Known: true, MapKnown: true, MapId: mapID, X: p.x, Y: p.y, Z: p.z}
			r.queryPending = false
		}
		return true, nil
	case opcode.SMSGCorpseReclaimDelay:
		if len(payload) != 4 || binary.LittleEndian.Uint32(payload) > 120000 {
			return true, errors.New("invalid corpse reclaim delay")
		}
		r.delayAt = s.now()
		r.delayEpoch = r.state.DeathEpoch
		if !r.lifeKnown || r.lastObservedAlive {
			r.delayEpoch++
		}
		r.delayUntil = s.now().Add(time.Duration(binary.LittleEndian.Uint32(payload)) * time.Millisecond)
		r.state.ReclaimDelayKnown = r.delayEpoch == r.state.DeathEpoch
		return true, nil
	case opcode.SMSGDeathReleaseLoc:
		if len(payload) != 16 {
			return true, errors.New("invalid graveyard location")
		}
		mapID := binary.LittleEndian.Uint32(payload)
		p := position{x: math.Float32frombits(binary.LittleEndian.Uint32(payload[4:])), y: math.Float32frombits(binary.LittleEndian.Uint32(payload[8:])), z: math.Float32frombits(binary.LittleEndian.Uint32(payload[12:]))}
		if !finite(p) || mapID != math.MaxUint32 && mapID > 10000 {
			return true, errors.New("invalid graveyard position")
		}
		if mapID == math.MaxUint32 {
			r.state.GraveyardLocation = nil
		} else {
			r.state.GraveyardLocation = &actionsv1.ClientPosition{Known: true, MapKnown: true, MapId: mapID, X: p.x, Y: p.y, Z: p.z}
		}
		return true, nil
	}
	return false, nil
}
