package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/agent-wow/agent-wow/pkg/behavior"
	"github.com/agent-wow/agent-wow/pkg/modules/runtime"
	"github.com/agent-wow/agent-wow/pkg/world"
)

// relogExitCode is the process status when a self relog logged the body out
// but could not bring it back in this process. No supervisor in this
// repository restarts a client on exit: dev/buddy starts and stops one
// profile, dev/companions and dev/autonomy/thrall/roster.py launch or guard
// without respawning, and dev/spectator/live/keep-view.sh restarts only a
// spectator view. A supervisor that restarts on this code must back off and
// cap its restarts, since a body that cannot re-enter here would otherwise
// loop through logins.
const relogExitCode = 75

// exitCodeError asks Execute for a specific process exit status.
type exitCodeError struct {
	code int
	err  error
}

func (e *exitCodeError) Error() string { return e.err.Error() }
func (e *exitCodeError) Unwrap() error { return e.err }

// relogRuntime is the part of the module runtime a self relog uses.
type relogRuntime interface {
	SetSelfRelogHandler(modrt.SelfRelogHandler)
	BeginPolicyRelog(context.Context) (modrt.PolicyCapture, func(), error)
	SetPolicyStartEvent(kind string, value map[string]any)
	EnqueuePolicyEvent(kind string, value map[string]any) error
}

// maxAbandonedActions bounds the abandoned rows reported in one event.
const maxAbandonedActions = 256

// abandonedActions lists the old session's reservations whose game effect a
// relog leaves uncertain: UNKNOWN, transport accepted, or still awaiting a
// result. They are reported to Lua and the log; they are never reserved or
// sent again. A proposal the host rejected before any write is not one.
func abandonedActions(rows []behavior.ActionReceipt) (out []any, total int, truncated bool) {
	out = []any{}
	for _, row := range rows {
		if row.NeverDispatched {
			continue
		}
		total++
		if len(out) == maxAbandonedActions {
			truncated = true
			continue
		}
		written := any(false)
		switch row.Outcome {
		case behavior.ActionTransportAccepted:
			written = true
		case behavior.ActionUnknown:
			written = "unknown"
		}
		entry := map[string]any{"actionId": strconv.FormatUint(row.ActionID, 10), "outcome": string(row.Outcome), "transport_written": written}
		if capability, ok := row.Action["capability"].(string); ok {
			entry["capability"] = capability
		}
		for _, key := range []string{"targetGuid", "target"} {
			if target, ok := row.Action[key]; ok && target != nil {
				entry["target"] = target
				break
			}
		}
		out = append(out, entry)
	}
	return out, total, truncated
}

// relogBody is one world session and the module runtime that serves it.
type relogBody struct {
	session playSession
	runtime relogRuntime
}

type relogHooks struct {
	// enter dials the world server again and enters as the same character
	// GUID with a new module runtime. reauth asks for a fresh realm and saved
	// session through the same path the command used at startup.
	enter func(ctx context.Context, reauth bool) (relogBody, error)
	// attach starts the captured policy on a new runtime. restore imports its
	// checkpoint; without it the policy starts from its own initial state.
	attach func(ctx context.Context, runtime relogRuntime, capture modrt.PolicyCapture, restore bool) error
}

// relogRecord is the factual history of one relog.
type relogRecord struct {
	ID                string   `json:"relogId"`
	Reason            string   `json:"reason"`
	RequestedBy       string   `json:"requestedBy"`
	RequestActionID   string   `json:"requestActionId,omitempty"`
	PreviousSessionID string   `json:"previousSessionId,omitempty"`
	Phase             string   `json:"phase"`
	Phases            []string `json:"phases"`
	Outcome           string   `json:"outcome,omitempty"` // completed or failed; empty while running
	Error             string   `json:"error,omitempty"`
	LogoutConfirmed   bool     `json:"logoutConfirmed"`
	StateRestored     bool     `json:"stateRestored"`
	RequestedUnixMs   int64    `json:"requestedUnixMs"`
	FinishedUnixMs    int64    `json:"finishedUnixMs,omitempty"`

	previousClock map[string]any
	// The old session's uncertain actions, read with the checkpoint.
	abandoned          []any
	abandonedTotal     int
	abandonedTruncated bool
	actionsRetained    bool // the relog failed in place: the same session keeps its ledger
	relogCount         uint64
	owned              bool // the relog, not the watcher, decides what a session end means
}

// relogSession is the playSession served by char play. It owns the current
// world session and replaces it in place when the body relogs, so the same
// RPC listener keeps serving. An explicit logout, cancellation or Close is
// authoritative: it is never turned into a relog, and it ends a running one.
type relogSession struct {
	logger         *slog.Logger
	hooks          relogHooks
	logoutTimeout  time.Duration
	entryAttempts  int
	entryBackoff   time.Duration
	attachAttempts int

	lifetime context.Context
	cancel   context.CancelFunc

	mu        sync.Mutex
	body      relogBody // session is nil between a confirmed logout and re-entry
	lastState world.State
	inFlight  *relogRecord
	last      *relogRecord
	relogDone chan struct{} // closed when the in-flight relog goroutine returns
	stopped   bool          // explicit logout or Close
	closing   bool          // Close, rather than a logout
	sequence  uint64
	completed uint64 // relogs this process has completed
	done      chan struct{}
	finished  bool
	err       error
}

func newRelogSession(first relogBody, hooks relogHooks, logger *slog.Logger) *relogSession {
	lifetime, cancel := context.WithCancel(context.Background())
	c := &relogSession{logger: logger, hooks: hooks, logoutTimeout: 31 * time.Second, entryAttempts: 6, entryBackoff: 2 * time.Second, attachAttempts: 5,
		lifetime: lifetime, cancel: cancel, body: first, lastState: first.session.Snapshot(), done: make(chan struct{})}
	first.runtime.SetSelfRelogHandler(c.handlerFor(first.runtime))
	go c.watch(first.session)
	return c
}

func (c *relogSession) handlerFor(runtime relogRuntime) modrt.SelfRelogHandler {
	return func(request modrt.SelfRelogRequest) modrt.SelfRelogAdmission {
		return c.request(runtime, request, "lua")
	}
}

// request admits exactly one relog at a time. A request while one runs is
// answered relog_in_progress and is not queued or replayed.
func (c *relogSession) request(runtime relogRuntime, request modrt.SelfRelogRequest, by string) modrt.SelfRelogAdmission {
	if !modrt.ValidSelfRelogReason(request.Reason) {
		return modrt.SelfRelogAdmission{Status: modrt.SelfRelogRefused, Error: "a non-empty reason of at most 256 bytes is required"}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.inFlight != nil {
		return modrt.SelfRelogAdmission{RelogID: c.inFlight.ID, Status: modrt.SelfRelogInProgress}
	}
	if c.stopped || c.finished {
		return modrt.SelfRelogAdmission{Status: modrt.SelfRelogRefused, Error: "an explicit logout or shutdown owns this session"}
	}
	if c.body.session == nil || c.body.runtime != runtime {
		return modrt.SelfRelogAdmission{Status: modrt.SelfRelogRefused, Error: "the requesting session is no longer current"}
	}
	c.sequence++
	now := time.Now()
	// relogCount in this record's events: completed relogs, this one included once it completes.
	record := &relogRecord{ID: fmt.Sprintf("relog-%d-%d", now.UnixMilli(), c.sequence), Reason: request.Reason, RequestedBy: by,
		RequestActionID: request.ActionID, PreviousSessionID: request.SessionID, RequestedUnixMs: now.UnixMilli()}
	record.relogCount = c.completed
	c.inFlight, c.relogDone = record, make(chan struct{})
	c.phaseLocked(record, "requested", nil)
	go c.run(record, c.body, c.relogDone)
	return modrt.SelfRelogAdmission{RelogID: record.ID, Status: modrt.SelfRelogRequested}
}

func (c *relogSession) phaseLocked(record *relogRecord, phase string, err error) {
	record.Phase = phase
	record.Phases = append(record.Phases, phase)
	attrs := []any{"event", "self_relog", "relog_id", record.ID, "phase", phase, "reason", record.Reason, "requested_by", record.RequestedBy, "relog_count", record.relogCount}
	if record.abandoned != nil && !record.actionsRetained {
		// The journal keeps every uncertain action the relog leaves behind.
		abandoned, _ := json.Marshal(record.abandoned)
		attrs = append(attrs, "abandoned", string(abandoned), "abandoned_total", record.abandonedTotal, "abandoned_truncated", record.abandonedTruncated)
	}
	if err != nil {
		record.Error = err.Error()
		c.logger.Error("self relog", append(attrs, "error", err.Error())...)
		return
	}
	c.logger.Info("self relog", attrs...)
}

func (c *relogSession) phase(record *relogRecord, phase string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.phaseLocked(record, phase, err)
}

// endLocked retires the in-flight record with its outcome.
func (c *relogSession) endLocked(record *relogRecord, outcome string) {
	record.Outcome, record.FinishedUnixMs, record.owned = outcome, time.Now().UnixMilli(), false
	c.inFlight, c.last = nil, record
}

// event is what Lua reads after a relog, failed or completed.
func (record *relogRecord) event() map[string]any {
	value := map[string]any{"relogId": record.ID, "reason": record.Reason, "outcome": record.Outcome, "phase": record.Phase,
		"phases": stringsToAny(record.Phases), "logoutConfirmed": record.LogoutConfirmed, "stateRestored": record.StateRestored,
		"requestedBy": record.RequestedBy, "requestedUnixMs": record.RequestedUnixMs}
	for key, field := range map[string]string{"error": record.Error, "requestActionId": record.RequestActionID,
		"previousSessionId": record.PreviousSessionID} {
		if field != "" {
			value[key] = field
		}
	}
	if record.previousClock != nil {
		value["previousClock"] = record.previousClock
	}
	value["relogCount"] = record.relogCount
	if record.actionsRetained {
		value["actionsRetained"] = true
	} else if record.abandoned != nil {
		value["abandonedActions"], value["abandonedActionsTotal"], value["abandonedActionsTruncated"] = record.abandoned, record.abandonedTotal, record.abandonedTruncated
	}
	return value
}

func stringsToAny(values []string) []any {
	out := make([]any, len(values))
	for i, value := range values {
		out[i] = value
	}
	return out
}

func (c *relogSession) run(record *relogRecord, old relogBody, finished chan struct{}) {
	defer close(finished)
	capture, resume, err := func() (modrt.PolicyCapture, func(), error) {
		ctx, cancel := context.WithTimeout(c.lifetime, 5*time.Second)
		defer cancel()
		return old.runtime.BeginPolicyRelog(ctx)
	}()
	if err != nil {
		c.failInPlace(record, old, "capture", err)
		return
	}
	hasPolicy := resume != nil
	// A normal logout: the server must confirm it with SMSG_LOGOUT_COMPLETE,
	// so the next login loads the character from the database instead of
	// reusing the in-world Player (and its movement state).
	c.mu.Lock()
	if hasPolicy {
		record.previousClock = map[string]any{"monotonicMs": capture.Clock.MonotonicMs, "unixMs": capture.Clock.UnixMs}
		if record.PreviousSessionID == "" {
			record.PreviousSessionID = capture.SessionID
		}
		record.abandoned, record.abandonedTotal, record.abandonedTruncated = abandonedActions(capture.Outstanding)
	}
	if c.stopped {
		c.phaseLocked(record, "failed:logout:explicit stop", errors.New("an explicit logout or shutdown arrived first"))
		c.endLocked(record, "failed")
		c.mu.Unlock()
		return
	}
	record.owned = true
	c.mu.Unlock()
	logout, cancel := context.WithTimeout(context.Background(), c.logoutTimeout)
	err = old.session.Logout(logout)
	cancel()
	ended := sessionEnded(old.session)
	c.mu.Lock()
	if c.stopped {
		// The explicit logout shared or replaced this one and owns the end.
		c.phaseLocked(record, "failed:logout:explicit stop", errors.New("an explicit logout or shutdown arrived during the relog"))
		c.endLocked(record, "failed")
		if ended && c.body.session == old.session {
			c.finishLocked(old.session.Err())
		}
		c.mu.Unlock()
		return
	}
	if err != nil && !ended {
		// Refused or abandoned: the server kept the character in the world
		// and this session keeps running. Lua hears about it and decides.
		record.owned = false
		c.mu.Unlock()
		if resume != nil {
			resume()
		}
		c.failInPlace(record, old, "logout", err)
		return
	}
	record.LogoutConfirmed = err == nil
	c.lastState = old.session.Snapshot()
	c.body = relogBody{}
	if err == nil {
		c.phaseLocked(record, "logout_confirmed", nil)
	} else {
		// The session ended without the server's confirmation. Staying out
		// would be a stop, so re-enter and report that logout was unconfirmed.
		c.phaseLocked(record, "logout_unconfirmed", err)
	}
	c.mu.Unlock()

	next, err := c.reenter(record)
	if err != nil {
		return // reenter has finished or ended the record
	}
	if hasPolicy {
		if err := c.restore(record, next, capture); err != nil {
			c.mu.Lock()
			stopped := c.stopped
			if stopped {
				c.phaseLocked(record, "failed:policy_restore:explicit stop", errors.New("an explicit logout or shutdown arrived during policy restore"))
				c.endLocked(record, "failed")
			} else {
				record.owned = true // this logout ends in the relog exit code, not a clean exit
			}
			c.mu.Unlock()
			if stopped {
				return
			}
			// In the world with no policy is a stop. Log out normally and
			// leave the restart to the supervisor, which reloads the file.
			ctx, cancel := context.WithTimeout(context.Background(), c.logoutTimeout)
			_ = next.session.Logout(ctx)
			cancel()
			c.exitFailed(record, "policy_restore", err)
			return
		}
	}
	c.mu.Lock()
	c.completed++
	record.relogCount = c.completed
	if hasPolicy {
		c.phaseLocked(record, "policy_restored", nil)
	}
	c.endLocked(record, "completed")
	c.mu.Unlock()
}

func sessionEnded(session playSession) bool {
	select {
	case <-session.Done():
		return true
	default:
		return false
	}
}

// failInPlace reports a relog that never left the current session. The
// session and its policy keep running; the policy receives the failure.
func (c *relogSession) failInPlace(record *relogRecord, body relogBody, phase string, cause error) {
	c.mu.Lock()
	c.phaseLocked(record, "failed:"+phase+":"+cause.Error(), cause)
	c.endLocked(record, "failed")
	record.actionsRetained = true // the same session and ledger continue
	event := record.event()
	session := c.body.session
	c.mu.Unlock()
	if err := body.runtime.EnqueuePolicyEvent(modrt.SelfRelogEventKind, event); err != nil {
		c.logger.Warn("self relog failure not delivered to the policy", "relog_id", record.ID, "error", err)
	}
	// A session that ended while the relog still owned it has no watcher left.
	if session == body.session && sessionEnded(body.session) {
		c.mu.Lock()
		c.finishLocked(body.session.Err())
		c.mu.Unlock()
	}
}

// reenter dials and enters again with bounded retries. The first retry
// re-reads the realm and saved session; an explicit stop ends the attempts.
func (c *relogSession) reenter(record *relogRecord) (relogBody, error) {
	delay := c.entryBackoff
	for attempt := 0; ; attempt++ {
		if c.stoppedDuringRelog(record) {
			return relogBody{}, errors.New("stopped")
		}
		next, err := c.hooks.enter(c.lifetime, attempt > 0)
		if err == nil {
			c.mu.Lock()
			if c.stopped {
				c.phaseLocked(record, "failed:reenter:explicit stop", errors.New("an explicit logout or shutdown arrived during re-entry"))
				c.endLocked(record, "failed")
				closing := c.closing
				c.mu.Unlock()
				if closing {
					_ = next.session.Close()
				} else {
					ctx, cancel := context.WithTimeout(context.Background(), c.logoutTimeout)
					_ = next.session.Logout(ctx)
					cancel()
				}
				c.mu.Lock()
				c.finishLocked(next.session.Err())
				c.mu.Unlock()
				return relogBody{}, errors.New("stopped")
			}
			c.body, c.lastState = next, next.session.Snapshot()
			c.phaseLocked(record, "reentered", nil)
			c.mu.Unlock()
			next.runtime.SetSelfRelogHandler(c.handlerFor(next.runtime))
			go c.watch(next.session)
			return next, nil
		}
		c.logger.Warn("self relog re-entry attempt failed", "relog_id", record.ID, "attempt", attempt+1, "error", err)
		if attempt+1 >= c.entryAttempts {
			if c.stoppedDuringRelog(record) {
				return relogBody{}, errors.New("stopped")
			}
			c.exitFailed(record, "reenter", err)
			return relogBody{}, err
		}
		select {
		case <-c.lifetime.Done():
		case <-time.After(delay):
		}
		delay = min(2*delay, 30*time.Second)
	}
}

// stoppedDuringRelog ends the record and the session when an explicit stop
// arrived while no world session was current.
func (c *relogSession) stoppedDuringRelog(record *relogRecord) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.stopped {
		return false
	}
	c.phaseLocked(record, "failed:reenter:explicit stop", errors.New("an explicit logout or shutdown arrived before re-entry"))
	c.endLocked(record, "failed")
	c.finishLocked(nil)
	return true
}

// restore attaches the captured source with its checkpoint. If the policy
// refuses its own checkpoint, it starts fresh rather than staying absent.
func (c *relogSession) restore(record *relogRecord, next relogBody, capture modrt.PolicyCapture) error {
	var last error
	restore := true
	for attempt := 0; attempt < c.attachAttempts; attempt++ {
		c.mu.Lock()
		if c.stopped {
			c.mu.Unlock()
			return errors.New("stopped")
		}
		event := record.event()
		c.mu.Unlock()
		event["outcome"], event["phase"], event["stateRestored"] = "completed", "policy_restored", restore
		event["policyCommandsCommitted"] = restore
		event["relogCount"] = record.relogCount + 1
		event["phases"] = append(event["phases"].([]any), "policy_restored")
		// Queued before the first decision of the restored policy.
		next.runtime.SetPolicyStartEvent(modrt.SelfRelogEventKind, event)
		err := c.hooks.attach(c.lifetime, next.runtime, capture, restore)
		if err == nil {
			c.mu.Lock()
			record.StateRestored = restore
			c.mu.Unlock()
			return nil
		}
		last = err
		c.logger.Warn("self relog policy attach failed", "relog_id", record.ID, "attempt", attempt+1, "restore_state", restore, "error", err)
		if restore && errors.Is(err, behavior.ErrRestoreRefused) {
			restore = false
			continue
		}
		select {
		case <-c.lifetime.Done():
			return c.lifetime.Err()
		case <-time.After(time.Second):
		}
	}
	return last
}

// exitFailed ends the process with relogExitCode after an irrecoverable
// re-entry failure, so an external restart of the same profile takes over.
func (c *relogSession) exitFailed(record *relogRecord, phase string, cause error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.phaseLocked(record, "failed:"+phase+":"+cause.Error(), cause)
	c.endLocked(record, "failed")
	c.logger.Error("self relog could not return this body to the world; exiting for an external restart of the same profile",
		"event", "self_relog_exit", "relog_id", record.ID, "exit_code", relogExitCode)
	c.finishLocked(&exitCodeError{code: relogExitCode, err: fmt.Errorf("self relog %s failed at %s: %w", record.ID, phase, cause)})
}

func (c *relogSession) watch(session playSession) {
	<-session.Done()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.body.session != session || c.inFlight != nil && c.inFlight.owned {
		return // replaced, or a running relog decides what this end means
	}
	c.finishLocked(session.Err())
}

func (c *relogSession) finishLocked(err error) {
	if c.finished {
		return
	}
	c.finished, c.err = true, err
	c.cancel()
	close(c.done)
}

func (c *relogSession) Done() <-chan struct{} { return c.done }

func (c *relogSession) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *relogSession) Snapshot() world.State {
	c.mu.Lock()
	session, state := c.body.session, c.lastState
	c.mu.Unlock()
	if session != nil {
		return session.Snapshot()
	}
	if state.Status == world.InWorld {
		state.Status = world.EnteringWorld
	}
	return state
}

// Logout is the explicit human logout (RPC session.logout or a signal). It
// always wins: a running relog stops and no new relog is admitted.
func (c *relogSession) Logout(ctx context.Context) error {
	c.mu.Lock()
	c.stopped = true
	session := c.body.session
	if session == nil {
		c.cancel() // abandon re-entry; the relog goroutine finishes the session
	}
	c.mu.Unlock()
	if session == nil {
		select {
		case <-c.done:
			return c.Err()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return session.Logout(ctx)
}

func (c *relogSession) Close() error {
	c.mu.Lock()
	c.stopped, c.closing = true, true
	c.cancel()
	session, running := c.body.session, c.relogDone
	if c.inFlight == nil {
		running = nil
	}
	c.mu.Unlock()
	var err error
	if session != nil {
		err = session.Close()
	}
	if running != nil {
		<-running
	}
	c.mu.Lock()
	if later := c.body.session; later != nil && later != session {
		c.mu.Unlock()
		err = errors.Join(err, later.Close())
		c.mu.Lock()
	}
	if session != nil {
		c.finishLocked(session.Err())
	} else {
		c.finishLocked(nil)
	}
	c.mu.Unlock()
	return err
}

// InvokeJSON serves session.relog and session.relog_status here and passes
// every other method to the current world session.
func (c *relogSession) InvokeJSON(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
	switch method {
	case "session.relog":
		var request modrt.SelfRelogRPCRequest
		decoder := json.NewDecoder(bytes.NewReader(params))
		decoder.DisallowUnknownFields()
		if len(bytes.TrimSpace(params)) == 0 || decoder.Decode(&request) != nil || decoder.Decode(new(any)) != io.EOF {
			return nil, &modrt.CallError{Code: -32602, Module: "session", Method: "relog", Err: errors.New("params must be {\"reason\": string}")}
		}
		c.mu.Lock()
		runtime := c.body.runtime
		guid := strconv.FormatUint(c.lastState.Character.GUID, 10)
		c.mu.Unlock()
		admission := c.request(runtime, modrt.SelfRelogRequest{Reason: request.Reason, CharacterGUID: guid}, "rpc")
		return json.Marshal(map[string]string{"relogId": admission.RelogID, "status": admission.Status, "error": admission.Error})
	case "session.relog_status":
		c.mu.Lock()
		defer c.mu.Unlock()
		return json.Marshal(map[string]any{"inFlight": c.inFlight, "last": c.last})
	}
	c.mu.Lock()
	session := c.body.session
	c.mu.Unlock()
	if session == nil {
		return nil, errors.New("self relog in progress: the world session is re-entering")
	}
	return session.InvokeJSON(ctx, method, params)
}
