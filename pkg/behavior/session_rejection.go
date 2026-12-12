package behavior

import "errors"

// RejectAction records an unentered proposal for a normal not_dispatched
// receipt. It consumes the one-use decision but grants NO native write
// reservation. New ingress may fence dispatch without making the fact that
// this proposal was never sent unrecordable. Already admitted/UNKNOWN actions,
// other sessions, replacement epochs and newer action proposals stay fenced.
func (s *Session) RejectAction(decision Decision) (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0, ErrSessionClosed
	}
	if s.swapping || s.fault != nil || decision.owner != s || decision.epoch != s.epoch || decision.serial == 0 || decision.serial != s.serial || decision.serial <= s.consumedSerial {
		return 0, ErrFenced
	}
	// A rejection never writes a packet, so neither retained UNKNOWN history nor
	// a full in-flight dispatch bound may stop Lua from learning that its
	// proposal was not sent. Only unretired rejection records are bounded; each
	// retires when its own not_dispatched receipt is applied.
	rejected := 0
	for _, operation := range s.pending {
		if operation.rejected && operation.applied == ActionReserved {
			rejected++
			if rejected >= maxPendingActions {
				return 0, ErrActionCapacity
			}
		}
	}
	if s.nextAction == ^uint64(0) {
		return 0, errors.New("behavior action sequence exhausted")
	}
	s.nextAction++
	s.admissible = 0
	s.consumedSerial = decision.serial
	s.pending[s.nextAction] = pendingAction{applied: ActionReserved, queued: ActionReserved, rejected: true}
	return s.nextAction, nil
}

// AdmitSubstitute issues the one-use ticket for an action the host took from
// an attached policy in place of this decision's own output. The decision
// must be this session's most recent one, and if it proposed an action of its
// own, that proposal must already have been closed with RejectAction, so Lua
// is told its proposal was not sent before anything else is reserved. The
// returned decision carries output as its action-bearing output; the caller
// reserves and dispatches it exactly as it would a Lua proposal.
func (s *Session) AdmitSubstitute(decision Decision, output map[string]any) (Decision, error) {
	if action, ok := output["action"].(map[string]any); !ok || len(action) == 0 {
		return Decision{}, errors.New("substitute output needs an action object")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return Decision{}, ErrSessionClosed
	}
	if s.swapping || s.fault != nil || decision.issuer != s || decision.issued != s.epoch || decision.count != s.decides ||
		decision.serial != 0 && decision.serial != s.consumedSerial {
		return Decision{}, ErrFenced
	}
	if s.serial == ^uint64(0) {
		return Decision{}, errors.New("behavior decision sequence exhausted")
	}
	s.serial++
	s.admissible = s.serial
	decision.Output = output
	decision.owner, decision.epoch, decision.serial = s, s.epoch, s.serial
	return decision, nil
}
