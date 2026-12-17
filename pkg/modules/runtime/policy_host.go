package modrt

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/agent-wow/agent-wow/pkg/behavior"
	"github.com/agent-wow/agent-wow/pkg/modules/session"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// policyDefaultOptions is what StartPolicy uses when its caller names no
// options. It is unexported and nothing outside this package's tests stores
// to it, so in a built client it is always nil, and nil means the zero
// SessionOptions StartPolicy has always passed: every production default.
var policyDefaultOptions atomic.Pointer[behavior.SessionOptions]

// SessionPolicy binds a Lua runtime to one character session. The host owns
// all calls to Decide and Reload. Observations and receipts may arrive during
// reload and while an admitted action is executing.
// policyFaultRecovery is what session.policy_state shows while a budget-latched
// policy is being retried, so a reader sees the cause and not only a full queue.
type policyFaultRecovery struct {
	State           string `json:"state"` // "retrying"
	FailedAttempts  int    `json:"failedAttempts"`
	NextAttemptUnix int64  `json:"nextAttemptUnixMs"`
	LastError       string `json:"lastError,omitempty"`
}

// Spacing of same-source retries for a policy latched by the execution budget.
var policyBudgetRetryFirst, policyBudgetRetryMost = time.Second, 30 * time.Second

type SessionPolicy struct {
	vm                  *behavior.Session
	budgetRetryAt       time.Time     // guarded by advance; earliest next retry of a budget-latched session
	budgetRetryDelay    time.Duration // guarded by advance
	budgetRetryAttempts int           // guarded by advance; failed retries of the current latch
	faultRecovery       atomic.Pointer[policyFaultRecovery]
	feedRates           policyFeedRates
	manager             *Manager
	body                string
	source              string // guarded by advance
	builtin             string
	lifetime            context.Context
	advance             sync.Mutex
	// Reads require advance (decisions/reloads) or policySpells.mu
	// (ordered event ingress). A transition holds both, in that order.
	relogFenced         bool
	dispatchDone        chan struct{}             // closed after all admitted sends have returned
	dispatches          int                       // guarded by advance; each reservation still sends exactly once
	dispatchAwaiting    atomic.Int32              // admitted Send calls awaiting transport completion
	completedReceipts   []*behavior.ActionReceipt // guarded by advance; transport is never repeated under backpressure
	rejectedReceipt     *behavior.ActionReceipt   // guarded by advance; retained until exact receipt admission
	movementPointsScope map[string]any            // guarded by advance; declarative clear on reload
	encounterLeaseHeld  bool                      // guarded by advance

	followFallback      atomic.Pointer[policyFollowFallback]
	gearEvaluation      atomic.Pointer[policyFollowFallback]
	gearStateCache      atomic.Pointer[gearStateCacheEntry]
	disposalEvaluation  atomic.Pointer[policyFollowFallback]
	starterSpell        atomic.Pointer[policyFollowFallback]
	tradeConsent        atomic.Pointer[policyFollowFallback]
	lastDispatch        atomic.Pointer[policyDispatchRecord]
	observationCycle    atomic.Uint64
	wakeSeen            atomic.Uint64 // the manager's wake count when the last cycle began
	observationHealth   atomic.Pointer[policyObservationHealth]
	retainedCompletions atomic.Pointer[policyRetainedCompletions]
	recording           *policyRecording // nil unless enabled; set before the first step
	acting              *policyActing    // nil unless a policy socket is attached
}

// StartPolicy binds a runtime owned by the local host. The reflected attach
// method can inspect it, but cannot start or change it.
func (m *Manager) StartPolicy(ctx context.Context, source string) (*SessionPolicy, error) {
	options := behavior.SessionOptions{}
	if set := policyDefaultOptions.Load(); set != nil {
		options = *set
	}
	return m.StartPolicyWithOptions(ctx, source, options)
}

// StartPolicyWithOptions binds a persistent VM with the configured Lua budget.
func (m *Manager) StartPolicyWithOptions(ctx context.Context, source string, options behavior.SessionOptions) (*SessionPolicy, error) {
	catalog, observer, err := m.observedSessionIdentity()
	if err != nil {
		return nil, err
	}
	if observer != nil {
		return nil, status.Error(codes.AlreadyExists, "session already has a policy observer")
	}
	vm, err := behavior.NewSessionWithOptions(ctx, catalog.SessionID, source, options)
	if err != nil {
		return nil, err
	}
	host := &SessionPolicy{vm: vm, manager: m, body: catalog.CharacterGUID, lifetime: m.ctx, source: source, builtin: source}
	host.publishFollowFallback(source, vm.Status().Revision)
	host.publishGearEvaluation(source, vm.Status().Revision)
	host.publishDisposalEvaluation(source, vm.Status().Revision)
	host.publishStarterSpell(source, vm.Status().Revision)
	host.publishTradeConsent(source, vm.Status().Revision)
	m.mu.Lock()
	if m.policyObserver != nil || m.closing || m.preparing || m.prepared || m.err != nil || m.ctx.Err() != nil ||
		filepath.Base(m.dir) != catalog.SessionID || strconv.FormatUint(m.session.Identity.CharacterGUID, 10) != host.body {
		m.mu.Unlock()
		vm.Close()
		return nil, status.Error(codes.FailedPrecondition, "session changed while starting policy")
	}
	m.policyObserver = host.observe
	m.policy = host
	record, act := m.policyRecord, m.policyAct
	starting := m.policyStartEvents
	m.policyStartEvents = nil
	// A policy attaching on a policy-less body ends the external recording; the
	// normal policy recording takes over from here.
	external := m.policyExternal
	m.policyExternal = nil
	m.mu.Unlock()
	if external != nil {
		external.close("policy_attached")
	}
	host.startRecording(record)
	host.startActing(act)
	// Host notices for this policy, such as a completed self relog, precede
	// every observation, so its first decision already sees them.
	for _, event := range starting {
		if _, err := host.Enqueue(event); err != nil {
			m.logger.Warn("policy start event not queued", "kind", event.Kind, "error", err)
		}
	}
	context.AfterFunc(m.ctx, host.close)
	return host, nil
}

func (p *SessionPolicy) close() {
	defer p.stopRecording()
	defer p.stopActing()
	// A dispatch registers under advance. Once lifetime is canceled, no
	// further Step can register after this barrier.
	p.advance.Lock()
	done := p.dispatchDone
	p.advance.Unlock()
	if done != nil {
		<-done
	}
	// A failed module cannot reconcile an unverified source reservation.
	// Keep its original pending ticket and queued result inspectable; closing
	// the VM still fences every future proposal and releases Lua resources.
	if p.preserveFailedGatherCustody() {
		p.vm.Close()
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	// Send may have returned while the ingress queue was full. Flush its
	// retained result before closing the consumer; never resend the action.
	p.advance.Lock()
	if err := errors.Join(p.flushCompletedReceipts(ctx), p.flushSpellReceipts(ctx)); err != nil {
		p.manager.logger.Warn("policy closed with retained action results", "error", err, "results", p.retainedCompletionSnapshot())
	}
	_ = p.vm.Drain(ctx)
	p.vm.Close()
	p.advance.Unlock()
}

func (p *SessionPolicy) preserveFailedGatherCustody() bool {
	if p.lifetime.Err() == nil || p.manager.Err() == nil {
		return false
	}
	state, pending := p.vm.Inspect()
	record := p.dispatchSnapshot(state)
	if record == nil || record.SessionID != state.SessionID || record.CharacterGUID != p.body ||
		record.Module != "buddy-loot" || record.TransportOutcome != behavior.ActionSettledUnverified ||
		record.Payload["capability"] != "loot_gather" || record.Payload["reconciliationRequired"] != true {
		return false
	}
	source, sourceKnown := record.Payload["source_guid"].(string)
	request, requestKnown := record.Payload["request_id"].(string)
	guid, guidErr := strconv.ParseUint(source, 10, 64)
	id, idErr := strconv.ParseUint(record.ActionID, 10, 64)
	if !sourceKnown || guidErr != nil || guid == 0 || strconv.FormatUint(guid, 10) != source ||
		!requestKnown || request == "" || len(request) > 128 || idErr != nil || id == 0 {
		return false
	}
	// Pending IDs survive a source reload. The immutable dispatch retains its
	// original revision/epoch, rather than borrowing the replacement source.
	for _, operation := range pending {
		if operation.ActionID == id && !operation.NeverDispatched {
			return true
		}
	}
	return false
}

func (p *SessionPolicy) observe(_ context.Context, sessionID, guid string) (PolicySnapshot, error) {
	s, receipts := p.vm.Inspect()
	if s.SessionID != sessionID || p.body != guid || s.Closed {
		return PolicySnapshot{}, status.Error(codes.FailedPrecondition, "policy session is unavailable")
	}
	view := PolicySnapshot{Revision: s.Revision, Generation: strconv.FormatUint(s.Epoch, 10), Cursor: strconv.FormatUint(s.Cursor, 10), Faulted: s.Fault != ""}
	for _, receipt := range receipts {
		if receipt.NeverDispatched {
			continue
		}
		view.PendingActionIDs = append(view.PendingActionIDs, strconv.FormatUint(receipt.ActionID, 10))
	}
	return view, nil
}

// PolicyDispatch is the trusted host binding for a validated Lua proposal.
// A successful transport write must be returned as ActionTransportAccepted.
// The host must queue a separately correlated effect before reporting success.
type PolicyDispatch struct {
	Module string
	Send   func(context.Context) (behavior.ActionOutcome, map[string]any)
	spell  *policySpell
}

// Step advances the policy and dispatches at most one admitted action. Resolve
// only validates and prepares the typed action. Send is the first game write.
// Mutable world observations must arrive through Enqueue in source order.
// A nil resolver uses the production known-spell adapter. It retains receipts
// during backpressure. A custom resolver's caller must requeue its receipt
// after backpressure without resending the action.
func (p *SessionPolicy) Step(ctx context.Context, input map[string]any, resolve func(map[string]any) (PolicyDispatch, error)) (map[string]any, *behavior.ActionReceipt, error) {
	return p.step(ctx, input, resolve, false)
}

// The observation pump admits in the same serialized VM, then lets transport
// finish independently. Native adapters and the Lua reservation/custody facts
// still retain each distinct action's outcome; an unfinished unrelated RPC
// must not stop fresh observations, reconciliation or a defense decision.
func (p *SessionPolicy) step(ctx context.Context, input map[string]any, resolve func(map[string]any) (PolicyDispatch, error), asynchronous bool) (map[string]any, *behavior.ActionReceipt, error) {
	p.advance.Lock()
	if p.lifetime.Err() != nil {
		p.advance.Unlock()
		return nil, nil, behavior.ErrSessionClosed
	}
	if p.relogFenced {
		p.advance.Unlock()
		return nil, nil, behavior.ErrFenced
	}
	if err := p.recoverDecisionLocked(ctx); err != nil {
		p.advance.Unlock()
		return nil, nil, err
	}
	if err := p.flushRejectedReceipt(ctx); err != nil {
		p.advance.Unlock()
		return nil, nil, err
	}
	if err := p.flushCompletedReceipts(ctx); err != nil {
		p.advance.Unlock()
		return nil, nil, err
	}
	if err := p.flushSpellReceipts(ctx); err != nil {
		p.advance.Unlock()
		return nil, nil, err
	}
	// Finish this bounded ingress prefix before selecting from the captured
	// observation set. A scheduling yield must not make the driver collect a
	// new feed set ahead of the one whose decision is still outstanding.
	if err := p.vm.Drain(ctx); err != nil {
		p.advance.Unlock()
		return nil, nil, err
	}
	decision, err := p.vm.Decide(ctx, input)
	if err != nil {
		p.advance.Unlock()
		return nil, nil, err
	}
	p.consultNetwork(ctx, &decision)
	action, ok := decision.Output["action"].(map[string]any)
	if !ok {
		p.recordTick(ctx, decision, "", nil)
		err = p.renewEncounterWriter(ctx, decision.Output, nil, PolicyDispatch{}, false)
		p.advance.Unlock()
		return decision.Output, nil, err
	}
	if resolve == nil {
		resolve = p.resolveKnownSpell
	}
	dispatch, err := resolve(action)
	if err != nil || dispatch.Module == "" || dispatch.Send == nil {
		defer p.advance.Unlock()
		output, receipt, cause := p.rejectUnenteredAction(ctx, decision, action, "resolve", errors.Join(err, errors.New("policy action cannot be dispatched")))
		p.recordRejected(ctx, decision, action, receipt, "resolve", cause)
		return output, receipt, cause
	}
	press := spellButtonPress(action)
	if !press {
		if err := p.renewEncounterWriter(ctx, decision.Output, action, dispatch, false); err != nil {
			defer p.advance.Unlock()
			output, receipt, cause := p.rejectUnenteredAction(ctx, decision, action, "encounter_admission", err)
			p.recordRejected(ctx, decision, action, receipt, "encounter_admission", cause)
			return output, receipt, cause
		}
	}
	s := p.vm.Status()
	id, err := p.reserve(decision, press)
	if err != nil {
		defer p.advance.Unlock()
		output, receipt, cause := p.rejectUnenteredAction(ctx, decision, action, "reservation", err)
		p.recordRejected(ctx, decision, action, receipt, "reservation", cause)
		return output, receipt, cause
	}
	if p.dispatchDone == nil {
		p.dispatchDone = make(chan struct{})
	}
	p.dispatches++
	p.recordTick(ctx, decision, strconv.FormatUint(id, 10), nil)
	p.advance.Unlock()
	if asynchronous {
		go func() {
			if _, err := p.send(ctx, decision, s, id, dispatch, true); err != nil && p.lifetime.Err() == nil {
				p.manager.logger.Warn("Lua action completion retained or refused", "action", id, "error", err)
			}
		}()
		return decision.Output, nil, nil
	}
	receipt, err := p.send(ctx, decision, s, id, dispatch, false)
	return decision.Output, receipt, err
}

func (p *SessionPolicy) send(ctx context.Context, decision behavior.Decision, s behavior.SessionStatus, id uint64, dispatch PolicyDispatch, retainCompletion bool) (*behavior.ActionReceipt, error) {
	defer func() {
		p.advance.Lock()
		p.dispatches--
		if p.dispatches == 0 {
			close(p.dispatchDone)
			p.dispatchDone = nil
		}
		p.advance.Unlock()
	}()
	origin := modsession.WriteOrigin{SessionID: s.SessionID, Module: dispatch.Module, Writer: "lua", PolicyRevision: s.Revision, Generation: s.Epoch, ActionID: strconv.FormatUint(id, 10)}
	dispatchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(p.lifetime, cancel)
	defer stop()
	p.dispatchAwaiting.Add(1)
	outcome, payload := dispatch.Send(modsession.WithWriteOrigin(dispatchCtx, origin))
	p.dispatchAwaiting.Add(-1)
	if requestID := policyActionRequestID(decision); requestID != "" {
		if payload == nil {
			payload = map[string]any{}
		}
		payload["policy_request_id"] = requestID
	}
	p.publishDispatch(s, id, dispatch.Module, outcome, payload)
	receipt := &behavior.ActionReceipt{SessionID: s.SessionID, ActionID: id, Outcome: outcome, Payload: payload}
	var err error
	if dispatch.spell != nil {
		err = p.recordSpellTransport(dispatch.spell, receipt)
	} else {
		_, err = p.Enqueue(behavior.Event{Kind: "action_result", Receipt: receipt})
		if retainCompletion && errors.Is(err, behavior.ErrEventBackpressure) {
			p.advance.Lock()
			p.completedReceipts = append(p.completedReceipts, receipt)
			p.publishRetainedCompletionsLocked()
			p.advance.Unlock()
		}
	}
	return receipt, err
}

// This identifies a wire command, not gameplay readiness or permission. The
// server resolves whether a press succeeds. Advisory lease/geometry delivery
// cannot become a prerequisite to pressing a spell button.
func spellButtonPress(action map[string]any) bool {
	capability, _ := action["capability"].(string)
	switch capability {
	case "cast_spell", "cancel_spell", "dismount_ground", "heal", "offense", "buff", "cleanse", "interrupt", "polymorph", "sap", "cast_self", "fear_break", "resurrect", "create_item", "pet_action":
		return true
	}
	return false
}

func (p *SessionPolicy) flushCompletedReceipts(ctx context.Context) error {
	for len(p.completedReceipts) > 0 {
		receipt := p.completedReceipts[0]
		_, err := p.Enqueue(behavior.Event{Kind: "action_result", Receipt: receipt})
		if errors.Is(err, behavior.ErrEventBackpressure) {
			if err = p.vm.Drain(ctx); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		p.completedReceipts[0] = nil
		p.completedReceipts = p.completedReceipts[1:]
		p.publishRetainedCompletionsLocked()
	}
	return nil
}

func (p *SessionPolicy) reserve(decision behavior.Decision, press bool) (uint64, error) {
	m := p.manager
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closing || m.preparing || m.prepared || m.err != nil {
		return 0, status.Error(codes.FailedPrecondition, "session is leaving the world")
	}
	if press {
		return p.vm.ReserveButtonPress(decision)
	}
	return p.vm.ReserveAction(decision)
}

// Enqueue records a game observation or a result for a reserved action.
func (p *SessionPolicy) Enqueue(event behavior.Event) (uint64, error) {
	spells := &p.manager.policySpells
	spells.mu.Lock()
	defer spells.mu.Unlock()
	// Existing reservations still own their receipts, including the
	// relog's own admission. No other event can join the captured prefix.
	if p.relogFenced && event.Receipt == nil {
		return 0, status.Error(codes.FailedPrecondition, "policy session is handing off for relog")
	}
	if err := spells.flush(p.vm); err != nil {
		return 0, err
	}
	return p.vm.Enqueue(event)
}

// Reload replaces the attached policy while the world session stays active.
func (p *SessionPolicy) Reload(ctx context.Context, source, expectedRevision string) (string, error) {
	p.advance.Lock()
	defer p.advance.Unlock()
	if p.lifetime.Err() != nil {
		return "", behavior.ErrSessionClosed
	}
	if p.relogFenced {
		return "", behavior.ErrFenced
	}
	// A faulted VM may need a replacement to consume an ingress batch.
	// Keep backpressured receipts intact for the recovered VM.
	if err := p.flushSpellReceipts(ctx); err != nil && !errors.Is(err, behavior.ErrSessionFault) {
		return "", err
	}
	revision, err := p.vm.Reload(ctx, source, expectedRevision)
	if err == nil {
		// The old source's geometry is not the new source's standing intent.
		// Failed clearing remains bounded by native absolute expiry.
		if clearErr := p.clearMovementPoints(ctx); clearErr != nil {
			p.manager.logger.Warn("Lua movement points clear failed", "error", clearErr)
		}
		p.source = source
		p.publishFollowFallback(source, revision)
		p.publishGearEvaluation(source, revision)
		p.publishDisposalEvaluation(source, revision)
		p.publishStarterSpell(source, revision)
		p.publishTradeConsent(source, revision)
	}
	return revision, err
}

// A new host step may replace a decision-fenced VM. Never rerun
// the failed input: Reload imports the last committed checkpoint, preserves the
// Go reservation ledger and replays retained events before this step decides.
// An on_event execution-budget fault takes the same same-source path, but its
// uncommitted event is still first in the queue and is replayed exactly once.
// Genuine on_event Lua errors stay fenced until an explicit reload.
func (p *SessionPolicy) recoverDecisionLocked(ctx context.Context) error {
	decision, event := p.vm.RecoverableDecision(), p.vm.RecoverableEventBudget()
	latched := !decision && !event && p.vm.BudgetLatched()
	if latched {
		// Deliberate change of an earlier decision. The one automatic recovery
		// used to be final ("no retry loop"), which left a body motionless
		// until its client was restarted whenever the machine was starved:
		// the budget is wall time, so starvation fails that attempt exactly
		// as a slow callback does. A failed attempt must keep the controller
		// running, so the same guarded reload is tried again, rarely. A
		// callback that is truly too slow costs one short attempt per
		// interval; a starved one recovers when CPU returns. The guard below
		// still refuses a stopped, replaced or logging-out policy, so a retry
		// never overrides an owner stop or pause.
		if p.budgetRetryDelay == 0 {
			p.budgetRetryDelay, p.budgetRetryAttempts = policyBudgetRetryFirst, 0
			p.budgetRetryAt = time.Now().Add(p.budgetRetryDelay)
			p.faultRecovery.Store(&policyFaultRecovery{State: "retrying", NextAttemptUnix: p.budgetRetryAt.UnixMilli()})
		}
		if time.Now().Before(p.budgetRetryAt) {
			return nil
		}
	} else if p.budgetRetryDelay != 0 {
		p.budgetRetryAt, p.budgetRetryDelay, p.budgetRetryAttempts = time.Time{}, 0, 0
		p.faultRecovery.Store(nil)
	}
	if !decision && !event && !latched {
		return nil
	}
	state := p.vm.Status()
	current := func() (func(), error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if p.lifetime.Err() != nil {
			return nil, behavior.ErrSessionClosed
		}
		m := p.manager
		m.mu.Lock()
		if !m.started || m.closing || m.preparing || m.prepared || m.err != nil || m.ctx.Err() != nil ||
			m.policy != p || filepath.Base(m.dir) != state.SessionID ||
			strconv.FormatUint(m.session.Identity.CharacterGUID, 10) != p.body {
			m.mu.Unlock()
			return nil, status.Error(codes.FailedPrecondition, "policy session ownership changed during decision recovery")
		}
		for _, inst := range m.instances {
			if !m.invocationAllowed(inst, true) {
				m.mu.Unlock()
				return nil, status.Error(codes.FailedPrecondition, "policy module unavailable during decision recovery")
			}
		}
		return m.mu.Unlock, nil
	}
	release, err := current()
	if err != nil {
		return err
	}
	release()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(p.lifetime, cancel)
	defer stop()
	// Same-source VM recovery has no host reload side effects: keep existing
	// movement-point intent, and never call a game method or clear geometry.
	if latched {
		_, err = p.vm.RecoverBudgetLatch(ctx, p.source, state.Revision, current)
		if err != nil {
			// Counted from the end of the attempt, so a slow one cannot follow itself.
			p.budgetRetryDelay = min(2*p.budgetRetryDelay, policyBudgetRetryMost)
			p.budgetRetryAt = time.Now().Add(p.budgetRetryDelay)
			p.budgetRetryAttempts++
			p.faultRecovery.Store(&policyFaultRecovery{State: "retrying", FailedAttempts: p.budgetRetryAttempts, NextAttemptUnix: p.budgetRetryAt.UnixMilli(), LastError: err.Error()})
			p.manager.logger.Warn("Lua budget-latched policy still faulted; will retry", "error", err, "fault", state.Fault, "failedAttempts", p.budgetRetryAttempts, "retryIn", p.budgetRetryDelay)
			return nil // the fenced session reports its own fault to this step
		}
		p.manager.logger.Warn("Lua budget-latched policy recovered from committed checkpoint", "fault", state.Fault, "revision", state.Revision)
		p.budgetRetryAt, p.budgetRetryDelay, p.budgetRetryAttempts = time.Time{}, 0, 0
		p.faultRecovery.Store(nil)
		return nil
	}
	if event {
		_, err = p.vm.RecoverEventBudget(ctx, p.source, state.Revision, current)
		if err != nil {
			p.manager.logger.Warn("Lua event budget recovery failed; policy stays faulted", "error", err, "fault", state.Fault)
		} else {
			p.manager.logger.Warn("Lua event budget fault recovered from committed checkpoint", "fault", state.Fault, "revision", state.Revision)
		}
		return err
	}
	_, err = p.vm.RecoverDecision(ctx, p.source, state.Revision, current)
	return err
}
