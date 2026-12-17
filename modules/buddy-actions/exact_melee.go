package buddyactions

import (
	"context"
	"encoding/binary"
	"encoding/hex"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Melee writes one ordinary swing start or stop for the exact current target
// and visit. The session callback authenticates the policy token and packet.
func (s *Service) Melee(ctx context.Context, r *actionsv1.MeleeRequest) (*actionsv1.State, error) {
	target := r.GetTargetGuid()
	if r.GetSessionId() == "" || r.GetSelfGuid() == 0 || target == 0 || r.GetVisitId() == 0 {
		return nil, status.Error(codes.InvalidArgument, "session, exact caster and target, and current visit required")
	}
	if r.ExpectedStartRevision != 0 && !r.Stop {
		return nil, status.Error(codes.InvalidArgument, "an original START revision applies only to a STOP")
	}
	if kind := target >> 48; !r.Stop && target == r.GetSelfGuid() ||
		!r.Stop && kind != 0 && (target&0xffffff == 0 || kind != 0xf130 && kind != 0xf150) {
		return nil, status.Error(codes.InvalidArgument, "melee start requires an exact creature or other player GUID")
	}
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	// The attached policy host identifies its operation with a token so the
	// outcome can be reported back on its callback. A Lua runner outside the
	// client (dev/task-runtime) calls this public RPC without one and reads the
	// outcome from the returned and later observed state instead; the realm's
	// attack replies settle the operation either way. A malformed token is
	// still refused.
	token, supplied := modcb.IncomingPolicySpell(ctx)
	var tokenBytes [32]byte
	if n, err := hex.Decode(tokenBytes[:], []byte(token)); supplied && (err != nil || n != len(tokenBytes) || hex.EncodeToString(tokenBytes[:]) != token) {
		return nil, status.Error(codes.PermissionDenied, "authenticated policy melee operation required")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.expireMeleeOperationLocked()
	// An earlier press that is pending, unconfirmed or ambiguous never refuses
	// this one (AGENTS.md, 6 Dec): each press keeps its own receipt, and the
	// server's results settle each without being guessed onto another.
	if s.closed || s.session == nil || r.SessionId != s.sessionID || r.SelfGuid != s.selfGUID {
		return nil, status.Error(codes.FailedPrecondition, "current body required")
	}
	s.expireInteractionLocked()
	var requested []uint64
	if !r.Stop {
		if !s.exactMeleeStartAdmissibleLocked(target) {
			return nil, status.Error(codes.FailedPrecondition, "current body and available melee custody required")
		}
		requested = []uint64{target}
	}
	w, err := s.snapshot(ctx, requested...)
	self := w.GetSelf()
	visit := s.encounterVisit
	if err != nil || !visit.bound || visit.revision != r.VisitId || w.GetVisitRevision() != r.VisitId ||
		self.GetGuid() != s.selfGUID || !self.GetPresent() || !self.GetMapKnown() || self.GetMapId() != visit.mapID {
		return nil, status.Error(codes.FailedPrecondition, "current own world visit is not established")
	}
	if r.Stop && r.ExpectedStartRevision == 0 && s.state.AutoAttacking && s.meleeAcknowledgedVisit == r.VisitId && s.state.AutoAttackTargetGuid != target {
		// The wire STOP names no victim: it would stop the acknowledged swing
		// on another creature, which this press did not name.
		return nil, status.Error(codes.FailedPrecondition, "STOP names a creature other than the acknowledged own swing")
	}
	if !r.Stop && !(s.exactMeleeCasterObservedLocked(w) && s.exactMeleeStartAdmissibleLocked(target) &&
		(exactOffenseTarget(w, w.RequestedCreature, target, nil) || exactOffensePlayer(w, target))) {
		return nil, status.Error(codes.FailedPrecondition, "living controllable caster and selected current attackable creature required")
	}
	// Like cast_spell (healingVisitCurrentLocked): a caller that claims no
	// host encounter (no token, no encounter visit) is an external Lua runner
	// and needs only the current visit; the attached host keeps its own check.
	external := !supplied && modcb.IncomingPolicyEncounterVisit(ctx) == 0
	if external && s.encounterVisit.revision != 0 && !s.matchesCurrentEncounterVisitLocked(w) ||
		!external && !s.admitsPolicyEncounterLocked(ctx, w) {
		return nil, status.Error(codes.FailedPrecondition, "active Lua owner for the current encounter required")
	}
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}

	if r.ExpectedStartRevision != 0 {
		return s.withdrawRequestedMeleeLocked(ctx, r, w)
	}
	// Every press, START or STOP, has its own operation revision.
	revision, err := s.nextOperationRevisionLocked()
	if err != nil {
		return nil, err
	}
	op := s.reserveMeleeOperationLocked(token, target, !r.Stop)
	op.view.OperationRevision = revision
	if !r.Stop {
		op.startScope = clonePortalScope(portalObservedWorldScope(w, s.selfGUID))
	}
	var code uint32
	var payload []byte
	// AzerothCore's AttackStop answers only when the body had a victim. With no
	// swing the realm acknowledged, a STOP has no answer to wait for: it
	// withdraws the requested attack like a withdrawal STOP once written.
	observedSwing := s.state.AutoAttacking && s.meleeAcknowledgedVisit == r.VisitId
	if r.Stop {
		code = opcode.CMSGAttackstop
		if s.encounterSwing.target == target {
			s.encounterSwing.stopIssued = true
		}
		s.autoStopping = true
		s.state.AutoAttackRequested = false
		s.state.AutoAttackUnconfirmed = true
		s.state.Reason = "exact_melee_stop_waiting_for_server"
	} else {
		code, payload = opcode.CMSGAttackswing, binary.LittleEndian.AppendUint64(nil, target)
		if s.hostEncounterKey != "" {
			s.encounterSwing = encounterMeleeSwing{target: target, visit: r.VisitId}
		}
		s.autoTarget = target
		s.state.AutoAttackRequested = true
		s.state.Reason = "exact_melee_start_waiting_for_server"
	}
	// The generic send helper may trigger defensive cleanup on error. This
	// request makes exactly one write and lets matching server evidence settle it.
	writeCtx := modcb.ForwardPolicySpell(ctx)
	if !r.Stop {
		writeCtx = modcb.WithMeleeStartRevision(writeCtx, revision)
	}
	// Direct send, without transportSequence: an attack swing or stop is
	// pose-neutral, so it cannot invalidate an owed STOP (knownMotionStop). A
	// movement write must never use this path; use sendPacketLocked.
	if _, err := s.session.SendPacket(writeCtx, &modv1.SendPacketRequest{Opcode: code, Payload: payload}); err != nil {
		op.view.Phase = "transport_unconfirmed_no_retry"
		s.state.AutoAttackUnconfirmed = true
		s.state.Reason = "exact_melee_transport_unconfirmed"
	} else {
		op.view.TransportWritten = true
		s.state.TransportWrites++
		if r.Stop && !observedSwing {
			// Late realm evidence for an earlier START still settles that
			// START's own receipt and the body's observed attack state.
			op.view.Phase = "outcome_unconfirmed_no_retry"
			s.state.Reason = "exact_melee_stop_written_no_acknowledged_swing"
			s.encounterSwing = encounterMeleeSwing{}
			s.clearAutoAttackLocked()
		}
	}
	return s.stateLocked(), nil
}

// exactMeleeStartAdmissibleLocked admits a START press. Unlike the
// availability fact reported to Lua, it does not depend on any earlier melee
// press or swing: switching or repeating an attack is the player's choice.
func (s *Service) exactMeleeStartAdmissibleLocked(target uint64) bool {
	return s.spellbookKnown && s.state.KnownAutoAttack && !s.clientControlLost && !s.clientControlRestoring &&
		!s.state.CastPending && !s.state.MotionUnconfirmed && s.state.InteractionOwner == "" &&
		!s.state.Practicing && !s.fargodeep.active && !s.recovery.state.Active &&
		!s.targetProtection.blocks(target, s.now())
}

func (s *Service) exactMeleeStartAvailableLocked(target uint64) bool {
	return s.spellbookKnown && s.state.KnownAutoAttack && !s.clientControlLost && !s.clientControlRestoring &&
		!s.state.CastPending && !s.state.MotionUnconfirmed &&
		!s.state.AutoAttackRequested && !s.state.AutoAttacking && s.autoTarget == 0 && s.state.InteractionOwner == "" &&
		!s.state.Practicing && !s.fargodeep.active && !s.recovery.state.Active &&
		!s.targetProtection.blocks(target, s.now())
}

// Attack start is not a swing or a hit. AzerothCore HandleAttackSwingOpcode
// and Unit::Attack admit a valid target regardless of range, facing, weapon,
// or motion. Lua positions/chases independently; server hit receipts determine
// whether damage actually landed.
func (s *Service) exactMeleeStartObservedLocked(w *worldv1.SnapshotResponse, target uint64) bool {
	return s.exactMeleeCasterObservedLocked(w) && s.exactMeleeStartAvailableLocked(target) &&
		(exactOffenseTarget(w, w.RequestedCreature, target, nil) || exactOffensePlayer(w, target))
}

// exactOffensePlayer finds one observed living other player on this map. Who
// to fight is Lua's decision and whether the swing is legal (faction, duel,
// sanctuary, battleground rules) is the realm's.
func exactOffensePlayer(w *worldv1.SnapshotResponse, target uint64) bool {
	if target == 0 || target>>48 != 0 || target == w.GetSelf().GetGuid() {
		return false
	}
	p := observedHealingPlayer(w, target)
	return p != nil && p.Guid == target && p.Present && p.MapKnown && p.MapId == w.Self.MapId &&
		p.AliveKnown && p.Alive && p.HealthKnown && p.Health != 0
}

func (s *Service) exactMeleeCasterObservedLocked(w *worldv1.SnapshotResponse) bool {
	self := w.GetSelf()
	return self.GetGuid() == s.selfGUID && self.GetPresent() && self.GetMapKnown() &&
		self.GetAliveKnown() && self.GetAlive() && self.GetHealthKnown() && self.GetHealth() > 0 &&
		self.GetUnitFlagsKnown() && self.GetUnitFlags()&0x08000000 == 0 // Mounted players cannot start attacks.
}
