package behavior

import (
	"context"
	"errors"
	"fmt"
	"strconv"
)

// Reload compiles a candidate in isolation and compare-and-swaps the policy at
// the next decision boundary. Ingress is available throughout compilation,
// import and catch-up. Rejection retains the active revision, committed state and
// unapplied queue. A rejected candidate that reached the fence still retires
// previously issued decision tickets.
//
// A bundle is qualified by its hooks, import and event replay. The first real
// decision runs only on actual input. A failed active callback fences its VM;
// a subsequent reload can recover from the last committed export. A faulted
// session may publish a valid replay prefix at a safe event boundary; remaining
// ingress stays queued, and reservation remains fenced until it is consumed.
func (s *Session) Reload(ctx context.Context, source, expectedRevision string) (string, error) {
	return s.reload(ctx, source, expectedRevision, nil)
}

// RecoverWatchdog uses the existing transactional replacement for an active
// decide child-watchdog fault, with exactly the already accepted source. A
// failed candidate is a new closed fault, not permission to retry that error on
// every observation. The original watchdog health record remains inspectable.
// current, when nonnil, acquires the host's lifecycle lock and returns its
// release; that lock covers only publication, never candidate Lua execution.
func (s *Session) RecoverWatchdog(ctx context.Context, source, expectedRevision string, current func() (release func(), err error)) (string, error) {
	if !s.RecoverableWatchdog() {
		return s.Status().Revision, ErrSessionFault
	}
	return s.RecoverDecision(ctx, source, expectedRevision, current)
}

// RecoverDecision rolls back any uncommitted decide transaction using exactly
// its accepted source. It does not replay the failed input, drop an ingress
// event, retire an UNKNOWN action or reopen an explicitly closed session.
func (s *Session) RecoverDecision(ctx context.Context, source, expectedRevision string, current func() (release func(), err error)) (string, error) {
	return s.recoverCommitted(ctx, source, expectedRevision, current, "decision recovery", func() bool { return s.decisionFault })
}

// RecoverEventBudget replaces a VM whose on_event (or its checkpoint export)
// exhausted the execution budget, using exactly the accepted source. The
// failed event was never committed: the candidate imports the last committed
// checkpoint and replays the retained queue from that event, so it is applied
// once, never skipped. Reservations, including UNKNOWN actions, stay in the Go
// ledger and are neither retired nor replayed. If the event overruns again the
// candidate is discarded and the session stays fenced with a new closed fault.
// This call is never repeated for that failure; the host may offer the latched
// session RecoverBudgetLatch later, at a rate it bounds.
func (s *Session) RecoverEventBudget(ctx context.Context, source, expectedRevision string, current func() (release func(), err error)) (string, error) {
	return s.recoverCommitted(ctx, source, expectedRevision, current, "event budget recovery", func() bool { return s.eventBudget })
}

// BudgetLatched reports a fenced session whose automatic recovery was itself
// stopped by the execution budget. That budget is wall time, so a starved
// machine fails the single recovery attempt exactly as a truly slow callback
// does, and the two cannot be told apart at that moment.
func (s *Session) BudgetLatched() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closed && s.fault != nil && !s.decisionFault && !s.decideWatchdog && !s.eventBudget && errors.Is(s.fault, ErrExecutionBudget)
}

// RecoverBudgetLatch is the operator's same-source reload for a BudgetLatched
// session, offered to the host so it can be attempted again later at a rate
// the host bounds. It is the same transaction: the committed checkpoint, the
// retained queue replayed from its first event, nothing skipped, and no
// reservation retired or replayed. A failed attempt changes no custody and
// leaves the session latched.
func (s *Session) RecoverBudgetLatch(ctx context.Context, source, expectedRevision string, current func() (release func(), err error)) (string, error) {
	rev := s.Status().Revision
	if !s.BudgetLatched() {
		return rev, ErrSessionFault
	}
	if sourceRevision(source) != rev || expectedRevision != rev {
		return rev, ErrRevisionConflict
	}
	return s.reloadGuarded(ctx, source, expectedRevision, nil, current)
}

func (s *Session) recoverCommitted(ctx context.Context, source, expectedRevision string, current func() (release func(), err error), label string, kind func() bool) (string, error) {
	s.mu.Lock()
	eligible := !s.closed && s.fault != nil && kind()
	old := s.vm
	rev := s.rev
	s.mu.Unlock()
	if !eligible {
		return rev, ErrSessionFault
	}
	if sourceRevision(source) != rev || expectedRevision != rev {
		return rev, ErrRevisionConflict
	}
	revision, err := s.reloadGuarded(ctx, source, expectedRevision, nil, current)
	if err != nil {
		s.mu.Lock()
		// A concurrent explicit replacement may have already recovered it.
		// Never fault that successor because this candidate failed.
		if !s.closed && s.vm == old && kind() {
			s.fault = fmt.Errorf("%s: %w", label, err)
			s.decisionFault = false
			s.decideWatchdog = false
			s.eventBudget = false
			s.admissible = 0
		}
		s.mu.Unlock()
	}
	return revision, err
}

func (s *Session) reload(ctx context.Context, source, expectedRevision string, afterFence func()) (string, error) {
	return s.reloadGuarded(ctx, source, expectedRevision, afterFence, nil)
}

func (s *Session) reloadGuarded(ctx context.Context, source, expectedRevision string, afterFence func(), current func() (release func(), err error)) (string, error) {
	s.mu.Lock()
	rev, epoch := s.rev, s.epoch
	if s.closed {
		s.mu.Unlock()
		return rev, ErrSessionClosed
	}
	if rev != expectedRevision || s.swapping || s.staging {
		s.mu.Unlock()
		return rev, ErrRevisionConflict
	}
	s.staging = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.staging = false
		s.mu.Unlock()
	}()

	candidate, err := newSessionVMWithValues(ctx, source, s.options.ExecutionLimit, s.options.ValueBytes, s.options.SourceBytes)
	if err != nil {
		return s.Status().Revision, err
	}
	committed := false
	defer func() {
		if !committed {
			candidate.close()
		}
	}()
	version := candidate.compiled.revision

	if err := s.enter(ctx); err != nil {
		return s.Status().Revision, err
	}
	defer s.leave()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return s.rev, ErrSessionClosed
	}
	if s.rev != rev || s.epoch != epoch {
		s.mu.Unlock()
		return s.rev, ErrRevisionConflict
	}
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return rev, err
	}
	if s.epoch == ^uint64(0) {
		s.mu.Unlock()
		return rev, errors.New("behavior writer epoch exhausted")
	}
	recovering := s.fault != nil
	s.epoch++
	s.swapping = true
	s.admissible = 0

	// The exported object is detached and belongs to the committed old VM.
	// Calling the old export hook here could mutate the policy before rollback.
	input := map[string]any{
		"session_id":               s.id,
		"cursor":                   strconv.FormatUint(s.cursor, 10),
		"version":                  s.state["version"],
		"data":                     s.state["data"],
		"pending":                  s.pendingFrameLocked(),
		"pending_total":            strconv.Itoa(len(s.pending)),
		"pending_active":           strconv.Itoa(s.activePendingLocked()),
		"pending_capacity":         strconv.Itoa(maxPendingActions),
		"pending_recovery_reserve": strconv.Itoa(recoveryReservedActions),
	}
	input["pending_truncated"] = len(s.pending) > len(input["pending"].([]any))
	fitPendingFrame(input, s.options.ValueBytes)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.swapping = false
		s.mu.Unlock()
	}()

	window, cancel := context.WithTimeout(ctx, sessionCatchupLimit())
	defer cancel()
	if !recovering {
		ctx = window
	}
	// A dead VM cannot drain a legal backlog. Fault recovery may publish a
	// successfully exported prefix and retain the rest for normal bounded
	// drains. The caller deadline and each callback watchdog remain strict.
	// Healthy reloads retain their original all-or-nothing catch-up deadline.
	if afterFence != nil {
		afterFence()
	}
	if err := candidate.importState(ctx, input); err != nil {
		return rev, fmt.Errorf("import candidate policy: %w", err)
	}
	state, err := candidate.exportState(ctx)
	if err != nil {
		return rev, fmt.Errorf("export candidate policy: %w", err)
	}

	// Retain the queue until publication succeeds. Each iteration takes one
	// bounded prefix without holding the ingress mutex while running Lua.
	for consumed := 0; ; {
		s.mu.Lock()
		if err := ctx.Err(); err != nil {
			s.mu.Unlock()
			return rev, fmt.Errorf("candidate catch-up: %w", err)
		}
		var release func()
		if (consumed == len(s.queue) || recovering && consumed > 0 && window.Err() != nil) && current != nil {
			// Candidate work may outlive its host's ownership. Validate only
			// factual lifecycle/identity here; never hold ingress while taking
			// host locks, or run a game method from this admission check.
			s.mu.Unlock()
			var err error
			release, err = current()
			s.mu.Lock()
			if err == nil {
				err = ctx.Err()
			}
			if err != nil {
				s.mu.Unlock()
				if release != nil {
					release()
				}
				return rev, err
			}
		}
		if consumed == len(s.queue) || recovering && consumed > 0 && window.Err() != nil {
			old := s.vm
			s.vm, s.state, s.rev, s.fault = candidate, state, version, nil
			s.decisionFault = false
			s.decideWatchdog = false
			s.eventBudget = false
			lastSessionChunk.Store(candidate.compiled)
			s.latest = nil // the replacement has not made a decision yet
			s.commitEvents(consumed)
			s.swapping = false
			committed = true
			s.mu.Unlock()
			if release != nil {
				release()
			}
			old.close()
			return version, nil
		}
		batch := append([]queuedEvent(nil), s.queue[consumed:]...)
		s.mu.Unlock()
		if release != nil {
			release()
		}
		for _, row := range batch {
			if recovering && consumed > 0 && window.Err() != nil {
				break
			}
			if err := ctx.Err(); err != nil {
				return rev, fmt.Errorf("candidate catch-up: %w", err)
			}
			state, err = applyEvent(ctx, candidate, row)
			if err != nil {
				return rev, fmt.Errorf("replay candidate policy: %w", err)
			}
			consumed++
		}
	}
}
