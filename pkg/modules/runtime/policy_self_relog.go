package modrt

import (
	"context"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/agent-wow/agent-wow/pkg/behavior"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Self relog is the last rung of the never-stop recovery ladder: Lua decides
// that its body cannot be righted in place and asks the host to log it out
// normally and log the same character back in, in the same process. The
// runtime only admits the request and reports that admission; the host that
// owns the world connection (char play) performs the relog and reports its
// outcome to the restored policy as a SelfRelogEventKind event.
const (
	SelfRelogCapability  = "self_relog"
	SelfRelogEventKind   = "self_relog"
	SelfRelogRequested   = "relog_requested"
	SelfRelogInProgress  = "relog_in_progress"
	SelfRelogRefused     = "relog_refused"
	selfRelogReasonBytes = 256
)

// SelfRelogRequest identifies who asked for a relog and why. ActionID is the
// Lua reservation that asked; it is empty for a local RPC request.
type SelfRelogRequest struct {
	Reason        string
	SessionID     string
	CharacterGUID string
	ActionID      string
}

// SelfRelogAdmission is the immediate, factual answer to a request. Status is
// SelfRelogRequested when this request started a relog, SelfRelogInProgress
// when another relog already runs (this request is not queued or replayed),
// and SelfRelogRefused otherwise, with Error saying why.
type SelfRelogAdmission struct {
	RelogID string
	Status  string
	Error   string
}

// SelfRelogHandler admits a relog. It must not block on the relog itself: the
// relog ends this manager, including the policy dispatch that is calling it.
type SelfRelogHandler func(SelfRelogRequest) SelfRelogAdmission

// SelfRelogRPCRequest is the input of the local session.relog method, which
// the relog-capable char play host serves beside the Lua capability.
type SelfRelogRPCRequest struct {
	Reason string `json:"reason"`
}

// SetSelfRelogHandler makes the self_relog capability available to the
// policy of this session. Without a handler the capability is refused.
func (m *Manager) SetSelfRelogHandler(handler SelfRelogHandler) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.selfRelog = handler
}

// ValidSelfRelogReason reports whether reason is a usable log reason.
func ValidSelfRelogReason(reason string) bool {
	return strings.TrimSpace(reason) != "" && len(reason) <= selfRelogReasonBytes && utf8.ValidString(reason)
}

// resolveSelfRelog admits {capability="self_relog", sessionId, selfGuid,
// reason}. The receipt is the admission only: relog_requested settles this
// reservation, and the relog's real outcome arrives as a self_relog event.
// That receipt is queued in the old VM just before it is torn down, so a
// restored policy sees this press only as requestActionId in the event.
func (p *SessionPolicy) resolveSelfRelog(action map[string]any) (PolicyDispatch, error) {
	sid, _ := action["sessionId"].(string)
	self, _ := action["selfGuid"].(string)
	reason, _ := action["reason"].(string)
	if vm := p.vm.Status(); vm.Closed || sid != vm.SessionID || self != p.body || !ValidSelfRelogReason(reason) {
		return PolicyDispatch{}, status.Error(codes.InvalidArgument, "current session, current body and a non-empty reason of at most 256 bytes required")
	}
	m := p.manager
	m.mu.Lock()
	handler := m.selfRelog
	m.mu.Unlock()
	if handler == nil {
		return PolicyDispatch{}, status.Error(codes.FailedPrecondition, "self relog is not available on this host")
	}
	return PolicyDispatch{Module: "session", Send: func(ctx context.Context) (behavior.ActionOutcome, map[string]any) {
		origin := modsession.WriteOriginFromContext(ctx)
		admission := handler(SelfRelogRequest{Reason: reason, SessionID: sid, CharacterGUID: self, ActionID: origin.ActionID})
		payload := map[string]any{"capability": SelfRelogCapability, "reason": reason, "phase": admission.Status, "relogId": admission.RelogID}
		if admission.Error != "" {
			payload["error"] = admission.Error
		}
		if admission.Status == SelfRelogRequested {
			// Settled as a request. Whether the relog completed is reported
			// separately, after logout and re-entry, never guessed here.
			return behavior.ActionSettledUnverified, payload
		}
		return behavior.ActionNotDispatched, payload
	}}, nil
}

// PolicyCapture is the attached policy's source and last committed checkpoint.
type PolicyCapture struct {
	SessionID  string
	Source     string
	Options    behavior.SessionOptions
	Checkpoint map[string]any
	Clock      behavior.ClockReading
	// Outstanding is the action ledger read under the same lock as
	// Checkpoint: every unretired reservation with its committed outcome,
	// including UNKNOWNs. A relog reports these; it never reserves or sends
	// them again.
	Outstanding []behavior.ActionReceipt
}

// CapturePolicy reads the attached policy's current source (including any
// same-session reload) and its last committed checkpoint, without running Lua.
// ok is false when no policy is attached.
func (m *Manager) CapturePolicy(ctx context.Context) (capture PolicyCapture, ok bool, err error) {
	m.mu.Lock()
	host := m.policy
	m.mu.Unlock()
	if host == nil {
		return PolicyCapture{}, false, nil
	}
	host.advance.Lock()
	defer host.advance.Unlock()
	capture, err = host.captureLocked(ctx)
	return capture, err == nil, err
}

// BeginPolicyRelog closes ingress on the outgoing policy before draining
// acknowledged events. A command either precedes the fence and is committed
// to the captured VM state, or receives an explicit refusal. No Decide,
// reservation or send is needed to apply the events. A nil resume function
// means no policy was attached. Call resume only if logout fails in place.
func (m *Manager) BeginPolicyRelog(ctx context.Context) (PolicyCapture, func(), error) {
	m.mu.Lock()
	host := m.policy
	m.mu.Unlock()
	if host == nil {
		return PolicyCapture{}, nil, nil
	}
	host.advance.Lock()
	defer host.advance.Unlock()
	if host.relogFenced {
		return PolicyCapture{}, nil, behavior.ErrFenced
	}
	// SessionPolicy.Enqueue already serializes all event admissions here.
	// Never hold that lock across a Lua callback or wait for a sender.
	setFence := func(fenced bool) {
		m.policySpells.mu.Lock()
		host.relogFenced = fenced
		m.policySpells.mu.Unlock()
	}
	setFence(true)
	if err := host.vm.Drain(ctx); err != nil {
		setFence(false)
		return PolicyCapture{}, nil, err
	}
	capture, err := host.captureLocked(ctx)
	if err != nil {
		setFence(false)
		return PolicyCapture{}, nil, err
	}
	return capture, sync.OnceFunc(func() {
		host.advance.Lock()
		defer host.advance.Unlock()
		setFence(false)
	}), nil
}

func (host *SessionPolicy) captureLocked(ctx context.Context) (PolicyCapture, error) {
	state, err := host.vm.State(ctx)
	if err != nil {
		return PolicyCapture{}, err
	}
	options := host.vm.Options()
	options.Restore = nil
	return PolicyCapture{SessionID: state.Status.SessionID, Source: host.source, Options: options, Checkpoint: state.Checkpoint, Clock: state.Clock,
		Outstanding: state.Pending}, nil
}

// SetPolicyStartEvent holds one event for the next policy this manager
// attaches, replacing any earlier one. It is queued before that policy's
// first decision.
func (m *Manager) SetPolicyStartEvent(kind string, value map[string]any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.policyStartEvents = []behavior.Event{{Kind: kind, Value: value}}
}

// EnqueuePolicyEvent delivers a host event to the attached policy.
func (m *Manager) EnqueuePolicyEvent(kind string, value map[string]any) error {
	m.mu.Lock()
	host := m.policy
	m.mu.Unlock()
	if host == nil {
		return status.Error(codes.NotFound, "no session policy is attached")
	}
	_, err := host.Enqueue(behavior.Event{Kind: kind, Value: value})
	return err
}
