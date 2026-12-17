package buddyactions

import (
	"context"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// AzerothCore HandleAttackStopOpcode reads no victim. Unit::AttackStop
// emits a realm STOP only if it had a victim. A successful ordered write
// withdraws our own request without supplying the missing START or STOP ACK.
func (s *Service) withdrawRequestedMeleeLocked(ctx context.Context, r *actionsv1.MeleeRequest, w *worldv1.SnapshotResponse) (*actionsv1.State, error) {
	scope := portalObservedWorldScope(w, s.selfGUID)
	s.expireMovementOwnerLocked()
	start := s.newestMeleeStartLocked(r.ExpectedStartRevision)
	if !s.withdrawableStartLocked(start) || !samePortalCoreVisit(start.startScope, scope) ||
		s.encounterSwing.target != r.TargetGuid || s.encounterSwing.visit != r.VisitId ||
		!w.Self.AliveKnown || !w.Self.Alive || !w.Self.HealthKnown || w.Self.Health == 0 ||
		s.clientControlLost || s.clientControlRestoring || s.recovery.state.Active ||
		s.state.CastPending || s.state.MotionUnconfirmed || s.state.Moving || s.state.Traveling || s.bodyMoving ||
		s.state.InteractionOwner != "" || s.movementOwner.owner != "" {
		return nil, status.Error(codes.FailedPrecondition, "exact current unacknowledged own START (written or transport-uncertain) required for withdrawal")
	}
	withdrawal := &actionsv1.MeleeWithdrawal{Start: proto.Clone(&start.view).(*actionsv1.MeleeOperation)}
	s.state.LastMeleeWithdrawal = withdrawal
	// Direct send, without transportSequence: an attack swing or stop is
	// pose-neutral, so it cannot invalidate an owed STOP (knownMotionStop). A
	// movement write must never use this path; use sendPacketLocked.
	_, err := s.session.SendPacket(modcb.ForwardPolicySpell(ctx), &modv1.SendPacketRequest{Opcode: opcode.CMSGAttackstop, TransportScope: clonePortalScope(scope)})
	if modcb.PacketWasNotDispatched(err) {
		withdrawal.Phase = "not_dispatched"
		return nil, err
	}
	if s.openMeleeWithdrawals == nil {
		s.openMeleeWithdrawals = make(map[uint64]*actionsv1.MeleeWithdrawal)
	}
	s.openMeleeWithdrawals[r.TargetGuid] = withdrawal
	if err != nil {
		withdrawal.Phase = "withdrawal_transport_unknown_no_retry"
		withdrawal.StopTransportUnknown = true
		s.state.Reason = "melee_withdrawal_transport_unconfirmed"
		s.encounterSwing.stopIssued = true
		s.autoStopping = true
		s.state.AutoAttackUnconfirmed = true
	} else {
		withdrawal.Phase = "client_withdrawal_written"
		withdrawal.StopWritten = true
		s.state.Reason = "melee_request_withdrawn"
		s.state.TransportWrites++
		// No realm swing was observed and both ordered writes returned. The
		// movement owner may proceed. Late realm evidence remains attributable.
		s.encounterSwing = encounterMeleeSwing{}
		s.clearAutoAttackLocked()
	}
	return s.stateLocked(), nil
}

// A later START for a withdrawn victim can precede its realm STOP. It cannot
// confirm another START or authorize a second cancellation.
func (s *Service) observeMeleeWithdrawalLocked(target uint64, enabled bool) (handled, accept bool) {
	w := s.openMeleeWithdrawals[target]
	if w == nil || w.Start.SelfGuid != s.selfGUID || !s.encounterVisit.bound || w.Start.VisitId != s.encounterVisit.revision {
		return false, false
	}
	other := s.autoTarget != 0 && s.autoTarget != target || s.encounterSwing.target != 0 && s.encounterSwing.target != target ||
		s.state.AutoAttackTargetGuid != 0 && s.state.AutoAttackTargetGuid != target ||
		s.encounterSwing.otherVictim != 0 && s.encounterSwing.otherVictim != target
	if enabled {
		s.observeOwnMeleeActivityLocked(target)
		if !other {
			if s.encounterSwing.target == 0 {
				// A late actual START re-establishes target-scoped custody.
				// The earlier STOP has already entered; an unrelated realm
				// STOP must not release this victim or cause another write.
				s.encounterSwing = encounterMeleeSwing{target: target, visit: w.Start.VisitId, stopIssued: true}
			}
			s.autoTarget, s.autoStopping = target, true
			s.state.AutoAttackUnconfirmed = true
		}
		return true, !other
	}
	// This is a positive observation of the named swing ending. Even on a
	// previously ambiguous write it does not establish delivery of our STOP.
	w.ServerStopObserved, w.Phase = true, "realm_stop_observed"
	delete(s.openMeleeWithdrawals, target)
	if s.encounterSwing.otherVictim == target {
		s.encounterSwing.otherVictim = 0
	}
	if !other && s.encounterSwing.target == target {
		s.encounterSwing = encounterMeleeSwing{}
	}
	return true, !other
}
