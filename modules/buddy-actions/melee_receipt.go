package buddyactions

import (
	"context"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

const meleeReceiptLimit = 3 * time.Second

type meleeAttempt struct {
	startScope *modv1.TransportScope
	view       actionsv1.MeleeOperation
	token      string
	until      time.Time
}

// A policy swing outlives its START receipt. Keep the separate STOP under its
// original custody even if the target later dies.
type encounterMeleeSwing struct {
	target, visit    uint64
	stopIssued       bool
	controlStopUntil time.Time
	otherVictim      uint64
}

func (s *Service) observeOwnMeleeActivityLocked(target uint64) {
	swing := &s.encounterSwing
	swing.controlStopUntil = time.Time{}
	if swing.target != 0 && target != 0 && target != swing.target {
		swing.otherVictim = target
	}
}

func (s *Service) unacknowledgedWrittenSwingLocked() bool {
	swing, op := s.encounterSwing, s.meleeOp
	return swing.target != 0 && op != nil && op.view.Enabled && op.view.TransportWritten && op.view.Phase == "outcome_unconfirmed_no_retry" &&
		op.view.SelfGuid == s.selfGUID && op.view.VisitId == swing.visit && op.view.TargetGuid == swing.target &&
		s.state.AutoAttackRequested && s.autoTarget == swing.target && s.meleeAcknowledgedVisit == 0 &&
		!s.state.AutoAttacking && s.state.AutoAttackTargetGuid == 0 && !s.state.AutoAttackUnconfirmed &&
		!s.autoStopping && !swing.stopIssued && swing.otherVictim == 0
}

// withdrawableStartLocked is the START a withdrawal STOP may name: an
// unacknowledged written START, or a START whose single write returned an
// uncertain transport result. Whether that START reached the realm is
// unknown; a STOP is a distinct new press, not a replay, so Go does not
// refuse it for that uncertainty. The STOP's own outcome is reported as
// observed, and the withdrawal keeps the START's original receipt.
func (s *Service) withdrawableStartLocked() bool {
	if s.unacknowledgedWrittenSwingLocked() {
		return true
	}
	swing, op := s.encounterSwing, s.meleeOp
	return swing.target != 0 && op != nil && op.view.Enabled && !op.view.TransportWritten &&
		(op.view.Phase == "transport_unconfirmed_no_retry" || op.view.Phase == "outcome_unconfirmed_no_retry") &&
		op.view.SelfGuid == s.selfGUID && op.view.VisitId == swing.visit && op.view.TargetGuid == swing.target &&
		s.state.AutoAttackRequested && s.autoTarget == swing.target && s.meleeAcknowledgedVisit == 0 &&
		!s.state.AutoAttacking && s.state.AutoAttackTargetGuid == 0 &&
		!s.autoStopping && !swing.stopIssued && swing.otherVictim == 0
}

// A body can still see the owner's portal while an attack prevents movement.
// A fresh exact corpse proves the original victim cannot keep fighting. It
// never establishes a successful START or resolves a different pending STOP.
func (s *Service) reconcileEncounterSwingLocked(ctx context.Context) {
	swing := s.encounterSwing
	if s.closed || swing.target == 0 && !s.state.AutoAttackUnconfirmed {
		return
	}
	unacknowledged := s.unacknowledgedWrittenSwingLocked()
	now := s.now()
	if !s.state.AutoAttackUnconfirmed && !unacknowledged && !s.legacyPortalIntentLocked(now) && !now.Before(s.followGoal.until) && s.followPortal.witness == 0 {
		return
	}
	w, err := s.readWorldSnapshot(ctx, swing.target)
	if err != nil || !s.matchesCurrentEncounterVisitLocked(w) {
		return
	}
	if s.retireMeleeOnDeathLocked(w) || swing.visit != w.VisitRevision {
		return
	}
	s.observeDungeonPortalLocked(w, s.now())
	if !unacknowledged {
		return
	}
	self, c := w.Self, w.GetRequestedCreature()
	if swing.target>>48 == 0 {
		// A player victim is an ordinary observed row, never the exact creature lookup.
		p := observedHealingPlayer(w, swing.target)
		if !self.AliveKnown || !self.Alive || !self.HealthKnown || self.Health == 0 || !self.UnitFlagsKnown || self.UnitFlags&0x80000 != 0 ||
			p.GetGuid() != swing.target || !p.GetPresent() || !p.GetMapKnown() || p.GetMapId() != self.MapId ||
			!p.GetAliveKnown() || p.GetAlive() || !p.GetHealthKnown() || p.GetMaxHealth() == 0 || p.GetHealth() != 0 {
			return
		}
		s.encounterSwing = encounterMeleeSwing{}
		s.clearAutoAttackLocked()
		return
	}
	if !self.AliveKnown || !self.Alive || !self.HealthKnown || self.Health == 0 || !self.UnitFlagsKnown || self.UnitFlags&0x80000 != 0 ||
		c.GetGuid() != swing.target || !c.GetPresent() || !c.GetMapKnown() || c.GetMapId() != self.MapId ||
		!c.GetAliveKnown() || c.GetAlive() || !c.GetHealthKnown() || c.GetMaxHealth() == 0 || c.GetHealth() != 0 {
		return
	}
	s.encounterSwing = encounterMeleeSwing{}
	s.clearAutoAttackLocked()
}

// Death stops the realm's own melee swing. It cannot acknowledge a particular
// outbound START or STOP. Use World reads made under the Actions lock so a
// later attack cannot be retired by an older, in-flight observation.
func (s *Service) retireMeleeOnDeathLocked(w *worldv1.SnapshotResponse) bool {
	p := w.GetSelf()
	if !p.GetAliveKnown() || p.GetAlive() || !p.GetHealthKnown() || p.GetMaxHealth() == 0 || p.GetHealth() > p.GetMaxHealth() ||
		p.GetHealth() != 0 && p.GetPlayerFlags()&ghostFlag == 0 || !s.matchesCurrentEncounterVisitLocked(w) {
		return false
	}
	s.endMeleeOperationLocked()
	clear(s.openMeleeWithdrawals)
	s.encounterSwing = encounterMeleeSwing{}
	s.clearAutoAttackLocked()
	return true
}

func (s *Service) stopEncounterMeleeLocked(ctx context.Context) {
	swing := &s.encounterSwing
	if swing.target == 0 || swing.stopIssued || !s.encounterVisit.bound || swing.visit != s.encounterVisit.revision || ctx.Err() != nil {
		return
	}
	swing.stopIssued = true
	s.endMeleeOperationLocked()
	s.autoStopping = true
	s.state.AutoAttackRequested = false
	s.state.AutoAttackUnconfirmed = true
	s.state.Reason = "encounter_melee_stop_waiting_for_server"
	if !s.sendLocked(ctx, opcode.CMSGAttackstop, nil) {
		s.state.Reason = "encounter_melee_stop_unconfirmed"
	}
}

func (s *Service) reserveMeleeOperationLocked(token string, target uint64, enabled bool) *meleeAttempt {
	op := &meleeAttempt{
		view: actionsv1.MeleeOperation{
			SelfGuid: s.selfGUID, TargetGuid: target, Enabled: enabled,
			Phase: "waiting_server", VisitId: s.encounterVisit.revision,
		},
		token: token, until: s.now().Add(meleeReceiptLimit),
	}
	s.meleeOp = op
	return op
}

func (s *Service) pendingMeleeOperationLocked() *meleeAttempt {
	op := s.meleeOp
	if op != nil && (op.view.Phase == "waiting_server" || op.view.Phase == "transport_unconfirmed_no_retry") {
		return op
	}
	return nil
}

func (s *Service) endMeleeOperationLocked() {
	if op := s.pendingMeleeOperationLocked(); op != nil {
		op.view.Phase = "outcome_unconfirmed_no_retry"
	}
}

func (s *Service) expireMeleeOperationLocked() {
	if op := s.pendingMeleeOperationLocked(); op != nil && !s.now().Before(op.until) {
		s.endMeleeOperationLocked()
	}
}

func (s *Service) meleeWorldBoundaryLocked(code uint32, p []byte) {
	switch code {
	case opcode.SMSGTransferPending:
		if len(p) == 4 || len(p) == 12 {
			s.endMeleeOperationLocked()
			s.meleeAcknowledgedVisit = 0
		}
	case opcode.SMSGLoginVerifyWorld, opcode.SMSGNewWorld:
		if validEncounterWorldEntry(p) {
			s.endMeleeOperationLocked()
			s.meleeAcknowledgedVisit = 0
			s.clearPreviousVisitMeleeLocked()
		}
	}
}

func (s *Service) clearPreviousVisitMeleeLocked() {
	clear(s.openMeleeWithdrawals)
	op := s.meleeOp
	if s.encounterSwing.target != 0 && s.encounterSwing.visit == s.encounterVisit.revision {
		s.encounterSwing = encounterMeleeSwing{}
	} else if op == nil || op.view.VisitId != s.encounterVisit.revision || s.autoTarget != op.view.TargetGuid ||
		(s.state.AutoAttackTargetGuid != 0 && s.state.AutoAttackTargetGuid != op.view.TargetGuid) {
		return
	}
	// A validated new entry retires only the old visit's typed attack state.
	// Its historical receipt remains unverified unless previously confirmed.
	s.clearAutoAttackLocked()
}

func (s *Service) clearAutoAttackLocked() {
	s.meleeAcknowledgedVisit = 0
	s.autoTarget, s.autoStopping = 0, false
	s.state.AutoAttacking = false
	s.state.AutoAttackTargetGuid = 0
	s.state.AutoAttackRequested = false
	s.state.AutoAttackUnconfirmed = false
}

// Fear and confusion clear the server's melee bit with a victimless STOP,
// then take control of the mover. Neither packet acknowledges a typed write.
func (s *Service) settleControlMeleeStopLocked() {
	swing := s.encounterSwing
	if s.closed || !s.now().Before(swing.controlStopUntil) ||
		swing.target != s.autoTarget || swing.visit != s.encounterVisit.revision ||
		swing.stopIssued || s.autoStopping || s.state.AutoAttackUnconfirmed || !s.acknowledgedSwingActiveLocked() {
		return
	}
	s.encounterSwing = encounterMeleeSwing{}
	s.clearAutoAttackLocked()
}

// START and STOP carry no request ID. Bind the server observation to the one
// outstanding operation, its visit, direction and complete GUID pair.
// The caller has already checked the complete frame and the attacker GUID.
func (s *Service) acceptOwnMeleeAttackLocked(target uint64, enabled bool) bool {
	if handled, accept := s.observeMeleeWithdrawalLocked(target, enabled); handled {
		return accept
	}
	if enabled {
		s.observeOwnMeleeActivityLocked(target)
	}
	swing := s.encounterSwing
	if swing.target != 0 {
		if !enabled && swing.otherVictim != 0 {
			if target == swing.otherVictim {
				s.encounterSwing.otherVictim = 0
			}
			// The realm can reject a request for A with STOP(A) while its
			// confirmed own attack on B continues.
			return false
		}
		if target != swing.target || !s.encounterVisit.bound || swing.visit != s.encounterVisit.revision || enabled && swing.stopIssued {
			return false
		}
		if op := s.pendingMeleeOperationLocked(); !enabled && op != nil && op.view.Enabled {
			// A STOP proves the swing is no longer active but cannot prove an
			// earlier START ever landed.
			s.endMeleeOperationLocked()
		}
	}
	op := s.pendingMeleeOperationLocked()
	if op != nil {
		if target == 0 || target != op.view.TargetGuid || enabled != op.view.Enabled {
			return false
		}
		if s.closed || s.selfGUID == 0 || s.selfGUID != op.view.SelfGuid || !s.encounterVisit.bound ||
			op.view.VisitId == 0 || s.encounterVisit.revision != op.view.VisitId {
			s.endMeleeOperationLocked()
			return false
		}
		if enabled {
			op.view.Phase = "confirmed_attack_start"
			// A confirmed, subsequently requested distinct attack establishes
			// a newer realm swing. Keep the original withdrawal receipts.
			clear(s.openMeleeWithdrawals)
		} else {
			op.view.Phase = "confirmed_attack_stop"
		}
	}
	if !enabled && swing.target != 0 {
		s.encounterSwing = encounterMeleeSwing{}
	}
	s.meleeAcknowledgedVisit = 0
	if enabled && !s.closed && s.encounterVisit.bound {
		s.meleeAcknowledgedVisit = s.encounterVisit.revision
		s.encounterSwing.otherVictim = 0
	}
	return true
}

func (op *meleeAttempt) reportPolicyMeleeEffect(ctx context.Context) {
	if op.token == "" {
		return // An external caller has no policy callback to report to.
	}
	switch op.view.Phase {
	case "confirmed_attack_start", "confirmed_attack_stop", "outcome_unconfirmed_no_retry":
		if modcb.ReportPolicyMeleeEffect(ctx, op.token, &op.view) {
			op.token = ""
		}
	}
}
