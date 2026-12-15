package buddyactions

import (
	"context"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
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
	return s.unacknowledgedWrittenStartLocked(s.meleeOp)
}

func (s *Service) unacknowledgedWrittenStartLocked(op *meleeAttempt) bool {
	swing := s.encounterSwing
	return swing.target != 0 && op != nil && op.view.Enabled && op.view.TransportWritten && op.view.Phase == "outcome_unconfirmed_no_retry" &&
		op.view.SelfGuid == s.selfGUID && op.view.VisitId == swing.visit && op.view.TargetGuid == swing.target &&
		s.state.AutoAttackRequested && s.autoTarget == swing.target && s.meleeAcknowledgedVisit == 0 &&
		!s.state.AutoAttacking && s.state.AutoAttackTargetGuid == 0 && !s.state.AutoAttackUnconfirmed &&
		!s.autoStopping && !swing.stopIssued && swing.otherVictim == 0
}

// withdrawableStartLocked is the START a withdrawal STOP may name: the
// current swing's START, unacknowledged after a written request, or whose
// single write returned an uncertain transport result. Whether that START
// reached the realm is unknown; a STOP is a distinct new press, not a
// replay, so Go does not refuse it for that uncertainty. The STOP's own
// outcome is reported as observed, and the START keeps its own receipt.
func (s *Service) withdrawableStartLocked(op *meleeAttempt) bool {
	if s.unacknowledgedWrittenStartLocked(op) {
		return true
	}
	swing := s.encounterSwing
	return swing.target != 0 && op != nil && op.view.Enabled && !op.view.TransportWritten &&
		(op.view.Phase == "transport_unconfirmed_no_retry" || op.view.Phase == "outcome_unconfirmed_no_retry") &&
		op.view.SelfGuid == s.selfGUID && op.view.VisitId == swing.visit && op.view.TargetGuid == swing.target &&
		s.state.AutoAttackRequested && s.autoTarget == swing.target && s.meleeAcknowledgedVisit == 0 &&
		!s.state.AutoAttacking && s.state.AutoAttackTargetGuid == 0 &&
		!s.autoStopping && !swing.stopIssued && swing.otherVictim == 0
}

// newestMeleeStartLocked returns the newest START press when it carries this
// revision. Only that START owns the current swing; naming an older START
// never withdraws a newer one on the same creature.
func (s *Service) newestMeleeStartLocked(revision uint64) *meleeAttempt {
	for i := len(s.meleePresses) - 1; i >= 0; i-- {
		if op := s.meleePresses[i]; op.view.Enabled {
			if revision != 0 && op.view.OperationRevision == revision {
				return op
			}
			return nil
		}
	}
	return nil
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
	s.meleePresses = append(s.meleePresses, op)
	s.pruneMeleePressesLocked()
	return op
}

// meleePressLimit bounds retained receipts. A press still waiting for the
// server, or whose settled outcome the policy has not yet received, is never
// pruned.
const meleePressLimit = 64

func (s *Service) pruneMeleePressesLocked() {
	if len(s.meleePresses) <= meleePressLimit {
		return
	}
	kept := s.meleePresses[:0]
	excess := len(s.meleePresses) - meleePressLimit
	for _, op := range s.meleePresses {
		if excess > 0 && op != s.meleeOp && !op.pending() && op.token == "" {
			excess--
			continue
		}
		kept = append(kept, op)
	}
	clear(s.meleePresses[len(kept):])
	s.meleePresses = kept
}

func (op *meleeAttempt) pending() bool {
	return op.view.Phase == "waiting_server" || op.view.Phase == "transport_unconfirmed_no_retry"
}

func (s *Service) meleePressStateLocked(out *actionsv1.State) {
	start := max(0, len(s.meleePresses)-meleePressLimit)
	out.MeleePressesTruncated = start != 0
	for _, op := range s.meleePresses[start:] {
		out.MeleePresses = append(out.MeleePresses, proto.Clone(&op.view).(*actionsv1.MeleeOperation))
	}
	out.MeleePressAmbiguousResults = s.meleePressAmbiguousResults
}

// pendingMeleeOperationLocked is the newest press while it awaits the
// server: an observation for other actions and for Lua. It never refuses a
// new melee press.
func (s *Service) pendingMeleeOperationLocked() *meleeAttempt {
	if op := s.meleeOp; op != nil && op.pending() {
		return op
	}
	return nil
}

func (s *Service) pendingMeleePressesLocked() []*meleeAttempt {
	var out []*meleeAttempt
	for _, op := range s.meleePresses {
		if op.pending() {
			out = append(out, op)
		}
	}
	return out
}

// endMeleeOperationLocked settles every press still awaiting the server as
// unconfirmed. It never claims a press reached the realm.
func (s *Service) endMeleeOperationLocked() {
	for _, op := range s.pendingMeleePressesLocked() {
		op.view.Phase = "outcome_unconfirmed_no_retry"
	}
}

func (s *Service) expireMeleeOperationLocked() {
	now := s.now()
	for _, op := range s.pendingMeleePressesLocked() {
		if !now.Before(op.until) {
			op.view.Phase = "outcome_unconfirmed_no_retry"
		}
	}
}

// The policy callback carries exactly one melee receipt per delivery, so
// report the oldest settled press still holding its token. Later settled
// presses keep theirs and are reported on the following deliveries.
func (s *Service) nextReportableMeleePressLocked() *meleeAttempt {
	for _, op := range s.meleePresses {
		if op.token != "" && op.reportable() {
			return op
		}
	}
	return nil
}

func (s *Service) reportMeleePressesLocked(ctx context.Context) {
	if op := s.nextReportableMeleePressLocked(); op != nil {
		op.reportPolicyMeleeEffect(ctx)
	}
}

func (op *meleeAttempt) reportable() bool {
	switch op.view.Phase {
	case "confirmed_attack_start", "confirmed_attack_stop", "outcome_unconfirmed_no_retry":
		return true
	}
	return false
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

// START and STOP carry no request ID. A server result confirms a press only
// when exactly one open press has its direction, target and visit; with more
// than one, every such press is marked ambiguous and none is confirmed.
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
		if !enabled {
			// A STOP proves the held swing on this victim is no longer active
			// but cannot prove that any earlier START for it ever landed.
			for _, op := range s.pendingMeleePressesLocked() {
				if op.view.Enabled && op.view.TargetGuid == target {
					op.view.Phase = "outcome_unconfirmed_no_retry"
				}
			}
		}
	}
	pending := s.pendingMeleePressesLocked()
	var matches []*meleeAttempt
	open := false
	for _, op := range pending {
		if !op.pending() {
			continue
		}
		open = true
		if target == 0 || target != op.view.TargetGuid || enabled != op.view.Enabled {
			continue
		}
		if s.closed || s.selfGUID == 0 || s.selfGUID != op.view.SelfGuid || !s.encounterVisit.bound ||
			op.view.VisitId == 0 || s.encounterVisit.revision != op.view.VisitId {
			op.view.Phase = "outcome_unconfirmed_no_retry"
			continue
		}
		matches = append(matches, op)
	}
	if open && len(matches) == 0 {
		return false
	}
	if len(matches) > 1 {
		for _, op := range matches {
			op.view.CorrelationAmbiguous = true
		}
		s.meleePressAmbiguousResults++
	} else if len(matches) == 1 && !matches[0].view.CorrelationAmbiguous {
		if enabled {
			matches[0].view.Phase = "confirmed_attack_start"
			// A confirmed, subsequently requested distinct attack establishes
			// a newer realm swing. Keep the original withdrawal receipts.
			clear(s.openMeleeWithdrawals)
		} else {
			matches[0].view.Phase = "confirmed_attack_stop"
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
