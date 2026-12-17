package modrt

import (
	"errors"
	"strconv"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// An approach_target dispatch whose write or stride readback was uncertain
// returns UNKNOWN. Its operation then left the active registry, so no later
// fact could ever retire it: the DMW tank held 28 approach_target UNKNOWNs
// from the 21:56 fight (15 Dec) against a target long dead, which blocked a
// "no pending action" reload rule.
//
// The uncertainty is physical: did the body move, and where is it now? It is
// settled by observation, never by replaying the write. An encounter
// observation read that STARTED after the UNKNOWN was reported settles it as
// settled_unverified when either
//   - Actions reports no motion pending (its own exact readback cleared both
//     moving and motion_unconfirmed for the same visit), or
//   - the body's visit changed, so that motion no longer exists.
//
// Nothing claims the approach reached its target.
type unsettledMovement struct {
	op       *policySpell
	reported uint64
}

const maxUnsettledMovements = 256

func (m *Manager) unsettledMovementClock() uint64 {
	m.policySpells.mu.Lock()
	defer m.policySpells.mu.Unlock()
	m.unsettledSerial++
	return m.unsettledSerial
}

func (m *Manager) retainUnsettledMovement(op *policySpell) {
	if op == nil || op.capability != "approach_target" || op.movement == nil || op.origin.ActionID == "" || op.vm == nil {
		return
	}
	r := &m.policySpells
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.unsettled == nil {
		r.unsettled = make(map[string]*unsettledMovement)
	}
	if len(r.unsettled) >= maxUnsettledMovements {
		return // the ledger keeps the UNKNOWN; it simply waits for a reload or human reconciliation
	}
	m.unsettledSerial++
	r.unsettled[op.origin.ActionID] = &unsettledMovement{op: op, reported: m.unsettledSerial}
}

func (m *Manager) settleUnknownMovement(sid string, answer proto.Message, readStarted uint64) {
	out, linked := answer.(*actionsv1.EncounterObservationResponse)
	if !linked {
		raw, err := proto.Marshal(answer)
		if err != nil {
			return
		}
		out = &actionsv1.EncounterObservationResponse{}
		if proto.Unmarshal(raw, out) != nil {
			return
		}
	}
	if out.GetSessionId() != sid || out.GetReason() != "" || out.GetVisitId() == 0 || out.GetRecovery() == nil {
		return
	}
	r := &m.policySpells
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, u := range r.unsettled {
		op := u.op
		if op.origin.SessionID != sid || out.GetSelfGuid() != op.movement.self || u.reported >= readStarted {
			continue
		}
		var settledBy string
		switch {
		case out.GetVisitId() != op.encounterVisit:
			settledBy = "visit_replaced"
		case !out.GetRecovery().GetMotionPending():
			settledBy = "motion_settled"
		default:
			continue
		}
		action, _ := strconv.ParseUint(id, 10, 64)
		delete(r.unsettled, id)
		if !holdsUnknown(op.vm, action) {
			// Retired another way, or its session was replaced: a receipt
			// would be invalid and block every later one.
			continue
		}
		r.pending = append(r.pending, &behavior.ActionReceipt{SessionID: op.origin.SessionID, ActionID: action, Outcome: behavior.ActionSettledUnverified,
			// targetGuid is spelled as Lua's approach_target action spells it, so
			// a policy can match the receipt to its own press; the snake_case
			// keys keep the meaning of the original UNKNOWN receipt's keys.
			Payload: map[string]any{"capability": op.capability, "phase": "unknown_motion_settled_by_observation",
				"targetGuid": strconv.FormatUint(op.target, 10), "settledBy": settledBy, "transport_outcome_unknown": true,
				"observedVisitId": strconv.FormatUint(out.GetVisitId(), 10), "replayed": false}})
		if err := r.flush(op.vm); err != nil && !errors.Is(err, behavior.ErrEventBackpressure) {
			m.logger.Warn("could not enqueue settled movement receipt", "error", err)
		}
	}
}

func holdsUnknown(vm *behavior.Session, id uint64) bool {
	for _, row := range vm.Outstanding() {
		if row.ActionID == id {
			return row.Outcome == behavior.ActionUnknown && !row.NeverDispatched
		}
	}
	return false
}
