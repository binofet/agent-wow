package behavior

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// sessionCatchupLimit is the cumulative scheduling window for one catch-up
// pass. It is adjustable only so a test can make the yield happen at once;
// it is atomic because a session's own goroutines read it.
const defaultSessionCatchupLimit = 500 * time.Millisecond

var catchupLimitNanos atomic.Int64

func sessionCatchupLimit() time.Duration {
	if limit := catchupLimitNanos.Load(); limit > 0 {
		return time.Duration(limit)
	}
	return defaultSessionCatchupLimit
}

// SetCatchupLimitForTesting replaces the catch-up scheduling window and
// returns a function that restores the previous one. Tests use it to make a
// catch-up yield certain instead of depending on how fast the machine is.
func SetCatchupLimitForTesting(limit time.Duration) (restore func()) {
	previous := catchupLimitNanos.Swap(int64(limit))
	return func() { catchupLimitNanos.Store(previous) }
}

// SessionExecutionEnv widens the limit a session gets when its caller names
// none. The limit is wall-clock, so on a machine that is starved of CPU (a
// shared CI runner) correct Lua can lose the 50 ms default. Unset or empty,
// nothing changes; an explicit SessionOptions.ExecutionLimit always wins.
const SessionExecutionEnv = "AGENT_WOW_LUA_SESSION_DEFAULT_EXECUTION_MS"

func defaultSessionExecutionLimit() (time.Duration, error) {
	raw := os.Getenv(SessionExecutionEnv)
	if raw == "" {
		return DefaultSessionExecutionLimit, nil
	}
	ms, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || ms <= 0 || ms > int64(time.Hour/time.Millisecond) {
		return 0, errors.New(SessionExecutionEnv + " must be a positive number of milliseconds")
	}
	return time.Duration(ms) * time.Millisecond, nil
}

const (
	// DefaultSessionExecutionLimit bounds one persistent Lua callback. Sessions
	// compose combat, healing, and mana policies and have a separate budget from
	// the stateless evaluator. Caller deadlines may impose a shorter limit.
	DefaultSessionExecutionLimit = 50 * time.Millisecond
	DefaultSessionValueBytes     = 8 * 1024 * 1024
)

// SessionLoadLimit bounds running a session policy chunk's top level when it
// is loaded or reloaded, if the execution limit is shorter. That run builds
// the bundle's tables and functions once; it is not a decision. Under the
// per-callback limit a large bundle (1.1-1.7 MB) failed to load on a host
// at load 125, and the client exited. A chunk that never returns still
// fails, and the caller's context still cancels it. A variable only so a
// test can shorten it.
var SessionLoadLimit = 5 * time.Second

// SessionOptions configures the persistent VM. A zero execution limit uses the
// default. The limit applies to Lua execution, excluding host data conversion.
type SessionOptions struct {
	ExecutionLimit time.Duration
	ValueBytes     int // observation, checkpoint and decision JSON budget; zero uses the default
	SourceBytes    int // Lua source bytes; zero uses DefaultSourceBytes
	// Restore, when set, is a checkpoint exported by an earlier session of the
	// same body (a self relog). It is imported once, when the session is
	// built, and is never carried into later reloads.
	Restore *SessionRestore
}

// SessionRestore carries a committed checkpoint envelope ({version, data})
// from a session that has ended into a new session for the same body. The
// new session has no reservations: the earlier session's pending actions
// belonged to a world connection that no longer exists.
type SessionRestore struct {
	Checkpoint    map[string]any
	FromSessionID string
}

var (
	ErrSessionClosed = errors.New("behavior session closed")
	ErrSessionFault  = errors.New("behavior session policy faulted")
	ErrFenced        = errors.New("behavior writer fenced")
	// ErrRestoreRefused: the policy's import_state rejected a restored checkpoint.
	ErrRestoreRefused = errors.New("policy refused restored checkpoint")
)

// SessionStatus identifies the current revision and the state of the Go-owned
// queue and action ledger. Fault fences action reservation until a valid reload.
type SessionStatus struct {
	SessionID string
	Revision  string
	Epoch     uint64
	Cursor    uint64
	Buffered  int
	Pending   int
	// PendingActive counts reserved and accepted operations; UNKNOWN rows are
	// retained history and do not count. Ordinary actions may use
	// PendingCapacity-PendingRecoveryReserve of them; recovery rungs the rest.
	PendingActive          int
	PendingCapacity        int
	PendingRecoveryReserve int
	Swapping               bool
	Closed                 bool
	Fault                  string
	LastExecutionFault     *SessionExecutionFault
}

// SessionExecutionFault retains the latest callback/validation error after recovery.
// Its cursor is the last committed event, not a claim about the failed input.
type SessionExecutionFault struct {
	Revision   string       `json:"revision"`
	Generation string       `json:"generation"`
	Cursor     string       `json:"cursor"`
	Clock      ClockReading `json:"clock"`
	Error      string       `json:"error"`
}

// Decision contains a detached Lua object and a one-use admission ticket
// scoped to the Session and its current writer epoch.
type Decision struct {
	Output map[string]any
	// Clock is the reading this decision's frame received.
	Clock  ClockReading
	owner  *Session
	epoch  uint64
	serial uint64
	// issuer, issued and count identify the decision even when it proposed
	// no action and so holds no ticket.
	issuer *Session
	issued uint64
	count  uint64
}

// Session owns a persistent Lua policy for one connected character. It is
// independent of the legacy per-evaluation Runtime, whose contract is unchanged.
// A Session is not a transport and never submits an action by itself.
type Session struct {
	id                 string
	options            SessionOptions
	step               chan struct{} // VM execution, replacement, and close
	mu                 sync.Mutex    // ingress, status, and action reservation
	vm                 *sessionVM
	state              map[string]any    // detached last successfully exported state
	latest             *DecisionSnapshot // immutable last committed decision, guarded by mu
	rev                string
	epoch              uint64
	cursor             uint64
	tail               uint64
	swapping           bool
	staging            bool
	closed             bool
	fault              error
	decisionFault      bool // failed decision transaction; never replay its input
	decideWatchdog     bool // retained classification for the original narrow watchdog API
	eventBudget        bool // on_event/export callback watchdog; its retained event stays queued
	lastExecutionFault *SessionExecutionFault

	queue          []queuedEvent
	queueBytes     int
	pending        map[uint64]pendingAction
	nextAction     uint64
	serial         uint64
	admissible     uint64
	decides        uint64
	consumedSerial uint64
	clockStart     time.Time
	clockNow       func() time.Time
	ingress        atomic.Pointer[IngressObserver]
}

// IngressObserver sees every admitted event in sequence order: its kind, its
// sequence, the exact JSON body queued for the policy, and its receipt if any.
// It is called with the session's ingress lock held and must not block or
// call back into the Session. It cannot alter or refuse the event.
type IngressObserver func(kind string, sequence uint64, body []byte, receipt *ActionReceipt)

// SetIngressObserver installs or (with nil) removes the passive observer.
func (s *Session) SetIngressObserver(observer IngressObserver) {
	if observer == nil {
		s.ingress.Store(nil)
		return
	}
	s.ingress.Store(&observer)
}

// NewSession loads a Lua bundle with decide, on_event, export_state and
// import_state functions. export_state returns {version, data}; the session
// checkpoints this detached envelope after each committed policy call.
func NewSession(ctx context.Context, sessionID, source string) (*Session, error) {
	return NewSessionWithOptions(ctx, sessionID, source, SessionOptions{})
}

// NewSessionWithOptions starts a session with the supplied callback budget.
// Reloads retain these options for every replacement VM.
func NewSessionWithOptions(ctx context.Context, sessionID, source string, options SessionOptions) (*Session, error) {
	sourceBytes, err := SourceLimit(options.SourceBytes)
	if err != nil {
		return nil, err
	}
	options.SourceBytes = sourceBytes
	if options.ValueBytes < 0 {
		return nil, errors.New("session value byte limit must not be negative")
	}
	if options.ValueBytes == 0 {
		options.ValueBytes = DefaultSessionValueBytes
	}
	if options.ExecutionLimit < 0 {
		return nil, errors.New("session execution limit must not be negative")
	}
	if options.ExecutionLimit == 0 {
		limit, err := defaultSessionExecutionLimit()
		if err != nil {
			return nil, err
		}
		options.ExecutionLimit = limit
	}
	if sessionID == "" || len(sessionID) > 128 || !utf8.ValidString(sessionID) {
		return nil, errors.New("behavior session needs a bounded session id")
	}
	vm, err := newSessionVMWithValues(ctx, source, options.ExecutionLimit, options.ValueBytes, options.SourceBytes)
	if err != nil {
		return nil, err
	}
	if restore := options.Restore; restore != nil {
		options.Restore = nil // imported once; reloads use their own checkpoint
		input := map[string]any{
			"session_id":        sessionID,
			"cursor":            "0",
			"version":           restore.Checkpoint["version"],
			"data":              restore.Checkpoint["data"],
			"pending":           []any{},
			"pending_total":     "0",
			"pending_truncated": false,
			"restored_from":     restore.FromSessionID,
		}
		if err := vm.importState(ctx, input); err != nil {
			vm.close()
			return nil, fmt.Errorf("%w: %w", ErrRestoreRefused, err)
		}
	}
	state, err := vm.exportState(ctx)
	if err != nil {
		vm.close()
		return nil, fmt.Errorf("initial policy export: %w", err)
	}
	lastSessionChunk.Store(vm.compiled)
	clockStart, clockNow := newSessionClock()
	return &Session{
		id: sessionID, options: options, step: make(chan struct{}, 1), vm: vm, state: state, rev: vm.compiled.revision, epoch: 1,
		pending: make(map[uint64]pendingAction), clockStart: clockStart, clockNow: clockNow,
	}, nil
}

func sourceRevision(source string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(source)))
}

func (s *Session) enter(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case s.step <- struct{}{}:
		if err := ctx.Err(); err != nil {
			s.leave()
			return err
		}
		return nil
	}
}

func (s *Session) leave() { <-s.step }

func (s *Session) Status() SessionStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.statusLocked()
}

// HasExport reports a Lua function present in the accepted policy's returned
// table at load time. It runs no Lua and does not consume observations or
// receipts. The immutable facts remain readable after the VM is closed.
func (s *Session) HasExport(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.vm != nil && s.vm.exports[name]
}

// Inspect ties the revision and pending receipts to the same observation.
func (s *Session) Inspect() (SessionStatus, []ActionReceipt) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.statusLocked(), s.outstandingLocked()
}

func (s *Session) statusLocked() SessionStatus {
	out := SessionStatus{
		SessionID: s.id, Revision: s.rev, Epoch: s.epoch, Cursor: s.cursor, Buffered: len(s.queue),
		Pending: len(s.pending), Swapping: s.swapping, Closed: s.closed,
		PendingActive: s.activePendingLocked(), PendingCapacity: maxPendingActions, PendingRecoveryReserve: recoveryReservedActions,
	}
	if s.fault != nil {
		out.Fault = s.fault.Error()
	}
	if s.lastExecutionFault != nil {
		copy := *s.lastExecutionFault
		out.LastExecutionFault = &copy
	}
	return out
}

// RecoverableWatchdog reports only a failed decide callback's own watchdog.
// This keeps the original narrow classification; RecoverableDecision describes
// the larger decision-transaction rollback contract. Event faults stay fenced
// here; RecoverableEventBudget describes the separate event watchdog path.
func (s *Session) RecoverableWatchdog() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closed && s.fault != nil && s.decideWatchdog
}

// RecoverableDecision includes ordinary decision errors and failed decision
// exports. No game action has been admitted; the committed checkpoint and
// event/receipt prefix can be restored before deciding on a new observation.
// Event callbacks remain distinct: their retained input must not be skipped.
func (s *Session) RecoverableDecision() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closed && s.fault != nil && s.decisionFault
}

// RecoverableEventBudget reports an event callback that exhausted its own
// execution budget. Genuine Lua errors stay fenced. The failed event was never
// committed and remains first in the queue; recovery replays it, never skips it.
func (s *Session) RecoverableEventBudget() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closed && s.fault != nil && s.eventBudget
}

// Outstanding provides the committed lifecycle status of each unretired
// reservation, in action ID order. Buffered receipts remain ordered events.
func (s *Session) Outstanding() []ActionReceipt {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.outstandingLocked()
}

func (s *Session) outstandingLocked() []ActionReceipt {
	out := make([]ActionReceipt, 0, len(s.pending))
	for id, operation := range s.pending {
		out = append(out, ActionReceipt{SessionID: s.id, ActionID: id, Outcome: operation.applied, NeverDispatched: operation.rejected, Action: cloneSessionObject(operation.action)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ActionID < out[j].ActionID })
	return out
}

// activePendingLocked counts the actions whose result is still coming:
// reserved or accepted, and unretired rejection records. A retained UNKNOWN
// stays in the ledger for later correlation but holds no live dispatch, so a
// long-running session's quiet-ledger rules read this count, not
// pending_total, which never returns to zero once an UNKNOWN exists.
func (s *Session) activePendingLocked() int {
	active := 0
	for _, operation := range s.pending {
		if operation.applied != ActionUnknown {
			active++
		}
	}
	return active
}

// pendingFrameLocked uses decimal strings so Lua never rounds uint64 IDs.
func (s *Session) pendingFrameLocked() []any {
	rows := s.outstandingLocked()
	// The executable frame keeps the existing bounded projection. The full
	// ledger remains available through Outstanding/State, including older
	// UNKNOWNs; reaching this display bound never refuses another press.
	if len(rows) > maxPendingActions {
		active, history := make([]ActionReceipt, 0), make([]ActionReceipt, 0)
		for _, row := range rows {
			if row.Outcome == ActionUnknown {
				history = append(history, row)
			} else {
				active = append(active, row)
			}
		}
		active = active[max(0, len(active)-maxPendingActions):]
		remaining := maxPendingActions - len(active)
		// Keep active custody even when old UNKNOWN history fills the frame.
		// History goes first so the existing byte-budget fitter trims it first.
		rows = append(history[max(0, len(history)-remaining):], active...)
	}
	state := make([]any, 0, len(rows))
	for _, r := range rows {
		row := map[string]any{
			"action_id": strconv.FormatUint(r.ActionID, 10), "outcome": string(r.Outcome),
		}
		if action := s.pending[r.ActionID].action; len(action) > 0 {
			row["action"] = cloneSessionObject(action)
		}
		state = append(state, row)
	}
	return state
}

// Decide runs on the current persistent VM after consuming a bounded prefix of
// ingress. An output action object is a proposal. The host must validate it and
// reserve immediately before accepting one dispatch. Lua should advance
// effect-dependent state from receipts rather than from proposing an action.
func (s *Session) Decide(ctx context.Context, input map[string]any) (Decision, error) {
	frame := map[string]any{"session_id": s.id, "cursor": "18446744073709551615", "input": objectOrEmpty(input)}
	if err := validateSessionInput(frame, s.options.ValueBytes); err != nil {
		return Decision{}, fmt.Errorf("invalid behavior decision input: %w", err)
	}
	s.mu.Lock()
	swapping := s.swapping
	s.mu.Unlock()
	if swapping {
		return Decision{}, ErrFenced
	}
	if err := s.enter(ctx); err != nil {
		return Decision{}, err
	}
	defer s.leave()
	if err := s.drain(ctx); err != nil {
		return Decision{}, err
	}
	s.mu.Lock()
	frame["cursor"] = strconv.FormatUint(s.cursor, 10)
	frame["pending"] = s.pendingFrameLocked()
	frame["pending_total"] = strconv.Itoa(len(s.pending))
	frame["pending_active"] = strconv.Itoa(s.activePendingLocked())
	frame["pending_capacity"] = strconv.Itoa(maxPendingActions)
	frame["pending_recovery_reserve"] = strconv.Itoa(recoveryReservedActions)
	frame["pending_truncated"] = len(s.pending) > len(frame["pending"].([]any))
	s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Decision{}, err
	}
	clock, err := s.Clock()
	if err != nil {
		return Decision{}, err
	}
	frame["clock"] = clock.frame()
	fitPendingFrame(frame, s.options.ValueBytes)
	output, err := s.vm.decide(ctx, frame)
	if err != nil {
		return Decision{}, s.fail(err, true, errors.Is(err, ErrExecutionBudget))
	}
	var hasAction bool
	if raw, exists := output["action"]; exists {
		action, valid := raw.(map[string]any)
		if !valid || len(action) == 0 {
			return Decision{}, s.fail(errors.New("policy action must be a nonempty object"), true, false)
		}
		hasAction = true
	}
	state, err := s.vm.exportState(ctx)
	if err != nil {
		return Decision{}, s.fail(err, true, false)
	}
	latestOutput := cloneSessionObject(output)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state = state
	s.latest = &DecisionSnapshot{Revision: s.rev, Generation: strconv.FormatUint(s.epoch, 10),
		Cursor: strconv.FormatUint(s.cursor, 10), Clock: clock, Output: latestOutput}
	s.decides++
	out := Decision{Output: output, Clock: clock, issuer: s, issued: s.epoch, count: s.decides}
	if hasAction {
		if s.serial == ^uint64(0) {
			return Decision{}, errors.New("behavior decision sequence exhausted")
		}
		s.serial++
		s.admissible = s.serial
		out.owner, out.epoch, out.serial = s, s.epoch, s.serial
	}
	return out, nil
}

// Proposal identity can be larger than the old two-field pending row. Fit the
// observation projection to the existing VM frame budget, retaining the most
// recent rows and an explicit total/truncation marker. This never changes the
// Go custody ledger or dispatches a packet.
func fitPendingFrame(frame map[string]any, valueBytes int) {
	rows := frame["pending"].([]any)
	for len(rows) > 0 {
		_, err := toLua(nil, frame, &budget{nodeLimit: sessionValueNodes(valueBytes) + maxPendingActions*8, byteLimit: valueBytes + maxPendingActions*512})
		if err == nil && boundedJSONSize(frame, valueBytes+maxPendingActions*512) == nil {
			return
		}
		rows = rows[(len(rows)+1)/2:]
		frame["pending"] = rows
		frame["pending_truncated"] = true
	}
}

// ReserveAction consumes the current ticket exactly once and allocates the ID
// accepted by the receipt adapter. This is the dispatch linearization point.
// A reservation made before a reload remains outstanding even if the send or
// result arrives after handoff. The host must dispatch only once per ID and
// report a definitive unsent reservation as ActionNotDispatched.
func (s *Session) ReserveAction(decision Decision) (uint64, error) {
	return s.reserveAction(decision, false)
}

// ReserveButtonPress records a distinct current Lua press. Incoming facts or
// earlier pending presses cannot veto it. The same decision ticket remains
// one-use; this never replays an older UNKNOWN write.
func (s *Session) ReserveButtonPress(decision Decision) (uint64, error) {
	return s.reserveAction(decision, true)
}

func (s *Session) reserveAction(decision Decision, press bool) (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0, ErrSessionClosed
	}
	if s.swapping || s.fault != nil || !press && s.tail != s.cursor || decision.owner != s || decision.epoch != s.epoch ||
		decision.serial == 0 || decision.serial != s.admissible {
		return 0, ErrFenced
	}
	action, _ := decision.Output["action"].(map[string]any)
	if !press {
		// A returned UNKNOWN retains result identity, not a live dispatch slot.
		// Keep every such receipt for later correlation without letting history
		// fence a distinct current action. Reserved and accepted operations still
		// consume the unchanged in-flight bound until their result is applied.
		// Ordinary actions leave the last recoveryReservedActions slots to the
		// recovery rungs, so a full ledger cannot stop the never-stop ladder.
		limit := maxPendingActions - recoveryReservedActions
		if action["capability"] == "self_relog" {
			limit = maxPendingActions
		} else if ledgerRecoveryAction(action) {
			limit = maxPendingActions - relogReservedActions
		}
		if s.activePendingLocked() >= limit {
			return 0, ErrActionCapacity
		}
	}
	if s.nextAction == ^uint64(0) {
		return 0, errors.New("behavior action sequence exhausted")
	}
	s.nextAction++
	s.admissible = 0
	s.consumedSerial = decision.serial
	s.pending[s.nextAction] = pendingAction{applied: ActionReserved, queued: ActionReserved, action: pendingActionIdentity(action)}
	return s.nextAction, nil
}

// Drain applies the events currently buffered for the active VM. New ingress
// remains available and is processed at the next boundary. A failed callback
// leaves the unapplied suffix queued and fences the possibly modified VM.
func (s *Session) Drain(ctx context.Context) error {
	if err := s.enter(ctx); err != nil {
		return err
	}
	defer s.leave()
	s.mu.Lock()
	through := s.tail
	s.mu.Unlock()
	for {
		window, cancel := context.WithTimeout(ctx, sessionCatchupLimit())
		err := s.drainWindow(ctx, window, through, true)
		cancel()
		if !errors.Is(err, ErrFenced) {
			return err
		}
		// Drain promises the entry prefix, not an unbounded stream of ingress.
		// Decide instead returns at this scheduling boundary without a ticket.
	}
}

func (s *Session) drain(ctx context.Context) error {
	window, cancel := context.WithTimeout(ctx, sessionCatchupLimit())
	defer cancel()
	return s.drainWindow(ctx, window, 0, false)
}

// The cumulative catch-up window is a scheduling yield, not a shorter Lua
// callback deadline. Complete and checkpoint one admitted event under the
// original caller context and callback watchdog before yielding. Never expose
// a decision while the selected event prefix remains; later ingress retains
// the existing reservation fence.
func (s *Session) drainWindow(ctx, window context.Context, through uint64, bounded bool) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return ErrSessionClosed
	}
	if s.fault != nil {
		err := errors.Join(ErrSessionFault, s.fault)
		s.mu.Unlock()
		return err
	}
	s.admissible = 0
	count := len(s.queue)
	if bounded {
		count = 0
		for _, row := range s.queue {
			if row.sequence > through {
				break
			}
			count++
		}
	}
	s.mu.Unlock()
	// The committed checkpoint is exported once for the applied prefix, not
	// after every event: a tick usually drains several events, and exporting
	// the whole Lua state each time was a large share of an idle companion's
	// CPU. The cursor and checkpoint still advance together, so a reload or a
	// State reader never sees one without the other. A failed event faults
	// the VM before anything in this prefix is committed, so recovery replays
	// the whole prefix from the previous checkpoint.
	applied := 0
	var stop error
	for index := 0; index < count; index++ {
		if err := ctx.Err(); err != nil {
			stop = err
			break
		}
		if index > 0 && window.Err() != nil {
			stop = ErrFenced
			break
		}
		s.mu.Lock()
		row := s.queue[index]
		s.mu.Unlock()
		if err := s.vm.onEvent(ctx, row.body); err != nil {
			err = fmt.Errorf("event %d: %w", row.sequence, err)
			return s.failClassified(err, false, false, errors.Is(err, ErrExecutionBudget))
		}
		applied++
	}
	if applied > 0 {
		// A caller that gave up after these events still commits them, as
		// before; the export keeps its own execution budget.
		exportCtx := ctx
		if ctx.Err() != nil {
			exportCtx = context.WithoutCancel(ctx)
		}
		state, err := s.vm.exportState(exportCtx)
		if err != nil {
			return s.failClassified(err, false, false, errors.Is(err, ErrExecutionBudget))
		}
		s.mu.Lock()
		s.state = state
		s.commitEvents(applied)
		s.mu.Unlock()
	}
	if stop != nil {
		return stop
	}
	return ctx.Err()
}

func applyEvent(ctx context.Context, vm *sessionVM, row queuedEvent) (map[string]any, error) {
	if err := vm.onEvent(ctx, row.body); err != nil {
		return nil, fmt.Errorf("event %d: %w", row.sequence, err)
	}
	return vm.exportState(ctx)
}

func (s *Session) fail(err error, recoverable, watchdog bool) error {
	return s.failClassified(err, recoverable, watchdog, false)
}

func (s *Session) failClassified(err error, recoverable, watchdog, eventBudget bool) error {
	s.mu.Lock()
	s.fault = err
	s.decisionFault = recoverable
	s.decideWatchdog = watchdog
	s.eventBudget = eventBudget
	now := s.clockNow()
	s.lastExecutionFault = &SessionExecutionFault{Revision: s.rev, Generation: strconv.FormatUint(s.epoch, 10),
		Cursor: strconv.FormatUint(s.cursor, 10), Error: err.Error(),
		Clock: ClockReading{MonotonicMs: max(0, now.Sub(s.clockStart).Milliseconds()), UnixMs: now.UnixMilli()}}
	s.admissible = 0
	s.mu.Unlock()
	s.vm.close()
	return errors.Join(ErrSessionFault, err)
}

// Close fences proposals and releases the VM. Integrators should detach
// observers and reconcile outstanding effects before discarding the Session.
func (s *Session) Close() {
	s.step <- struct{}{}
	defer s.leave()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.admissible = 0
	s.mu.Unlock()
	s.vm.close()
}

// ledgerRecoveryAction names the never-stop recovery rungs that may use the
// ledger's reserved slots: a self relog, a stop, and the zero-distance
// witness press. It grants no gameplay permission; the host still resolves,
// admits and reports each one like any other action.
func ledgerRecoveryAction(action map[string]any) bool {
	switch action["capability"] {
	case "self_relog", "stop_movement":
		return true
	case "move_body":
		witness, _ := action["witnessPose"].(bool)
		return witness
	}
	return false
}
