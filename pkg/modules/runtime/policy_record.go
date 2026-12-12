package modrt

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/agent-wow/agent-wow/pkg/behavior"
	"github.com/agent-wow/agent-wow/pkg/policyrecord"
)

// Passive recording of the policy tick (docs/policy-interface.md): the
// observation the harness built, the action the policy returned and each
// outcome report. It never changes, delays or refuses a decision or a press;
// every call here only queues a record and a full queue drops it.

type policyTickKey struct{}

// policyTick carries one observation cycle from observeAndStep to step.
type policyTick struct {
	cycle       uint64
	sessionID   string
	visit       uint64
	observation map[string]any // primary encounter observation
	sequences   map[string]any
}

type policyRecording struct {
	mu       sync.Mutex
	opts     policyrecord.Options
	recorder *policyrecord.Recorder
	body     string
	encoder  *policyrecord.Encounter
	episode  string
	revision string
	tick     uint64
	startMs  int64
	issued   map[string]policyrecord.Last // action id -> tick and button
	last     *policyrecord.Last
	command  *policyrecord.Order
}

// SetPolicyRecord enables recording for the policy started afterwards. It is
// off unless called with a root directory.
func (m *Manager) SetPolicyRecord(options policyrecord.Options) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.policyRecord = &options
}

func (p *SessionPolicy) startRecording(options *policyrecord.Options) {
	if options == nil || options.Root == "" {
		return
	}
	opts := *options
	opts.Logf = func(format string, args ...any) { p.manager.logger.Warn(fmt.Sprintf(format, args...)) }
	recorder, err := policyrecord.Open(opts, p.body)
	if err != nil {
		p.manager.logger.Warn("policy record disabled", "error", err)
		return
	}
	recording := &policyRecording{opts: opts, recorder: recorder, body: p.body}
	p.recording = recording
	p.vm.SetIngressObserver(recording.ingress)
	p.manager.logger.Info("policy record enabled", "root", opts.Root, "body", p.body, "raw", opts.Raw)
}

func (p *SessionPolicy) stopRecording() {
	if p.recording != nil {
		p.vm.SetIngressObserver(nil)
		p.recording.recorder.Close("policy_closed")
	}
}

// ingress runs under the session's ingress lock, in sequence order.
func (r *policyRecording) ingress(kind string, sequence uint64, body []byte, receipt *behavior.ActionReceipt) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.episode == "" {
		return
	}
	if receipt != nil {
		id := strconv.FormatUint(receipt.ActionID, 10)
		payload := make(map[string]any, len(receipt.Payload))
		for key, value := range receipt.Payload {
			payload[key] = value
		}
		outcome := policyrecord.Outcome{T: "outcome", Tick: r.tick, ActionID: id, Status: policyrecord.CanonicalStatus(string(receipt.Outcome)),
			Reason: policyrecord.OutcomeReason(payload), RawOutcome: string(receipt.Outcome), Seq: strconv.FormatUint(sequence, 10), Payload: payload}
		r.recorder.Write(outcome)
		r.settle(outcome)
		return
	}
	if kind == "command" {
		var event struct {
			Value any `json:"value"`
		}
		if json.Unmarshal(body, &event) == nil {
			r.command = &policyrecord.Order{Seq: strconv.FormatUint(sequence, 10), Value: event.Value}
		}
	}
	if r.opts.Raw {
		r.recorder.Write(policyrecord.RawEvent{Kind: kind, Seq: sequence, Body: body})
	}
}

// settle requires mu. The newest report about the newest issued action wins.
func (r *policyRecording) settle(outcome policyrecord.Outcome) {
	issued, ok := r.issued[outcome.ActionID]
	if !ok || outcome.Status == "" || r.last != nil && r.last.Tick > issued.Tick {
		return
	}
	issued.Status = outcome.Status
	if outcome.Reason != nil {
		issued.Reason = outcome.Reason
	}
	r.last = &issued
	if outcome.Status != "sent" {
		delete(r.issued, outcome.ActionID)
	}
}

// beginTick starts a new episode when the session, body or visit changed. It
// runs before the tick's observations are queued, so their raw events belong
// to the episode whose first row they produce.
func (p *SessionPolicy) beginTick(sessionID string, visit uint64) {
	r := p.recording
	if r == nil || r.recorder.Stopped() {
		return
	}
	status := p.vm.Status()
	clock, _ := p.vm.Clock()
	r.mu.Lock()
	defer r.mu.Unlock()
	episode := p.body + "-" + sessionID + "-" + strconv.FormatUint(visit, 10)
	if episode == r.episode {
		return
	}
	unix := time.Now().UnixMilli()
	r.episode, r.revision, r.encoder = episode, "", policyrecord.NewEncounter(policyrecord.DefaultUnitSlots)
	r.startMs, r.issued, r.last = clock.MonotonicMs, map[string]policyrecord.Last{}, nil
	r.recorder.Begin(policyrecord.Header{Episode: episode + "-" + strconv.FormatInt(unix, 10), BodyGUID: p.body, SessionID: sessionID,
		VisitID: strconv.FormatUint(visit, 10), Game: policyrecord.GameWotLK, TickMs: int(policyObservationInterval / time.Millisecond),
		StartedUnixMs: unix, Source: "lua:" + status.Revision, Producer: "agent-wow/modrt", UnitSlots: policyrecord.DefaultUnitSlots})
}

// recordTick writes one tick's row. rejection is set when the action was never
// written; actionID is empty when the decision carried no action.
func (p *SessionPolicy) recordTick(ctx context.Context, decision behavior.Decision, actionID string, rejection map[string]any) {
	r := p.recording
	tick, _ := ctx.Value(policyTickKey{}).(*policyTick)
	if r == nil || tick == nil || tick.observation == nil || r.recorder.Stopped() {
		return
	}
	status := p.vm.Status()
	source := p.source // guarded by advance, held by every caller
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.episode == "" {
		return
	}
	if status.Revision != r.revision {
		r.revision = status.Revision
		r.recorder.PolicySource(status.Revision, source)
	}
	r.tick = tick.cycle
	tMs := decision.Clock.MonotonicMs - r.startMs
	observation, slots := r.encoder.Observe(tick.cycle, tMs, tick.observation)
	observation.Last = r.last
	if r.command != nil {
		if observation.Orders == nil {
			observation.Orders = &policyrecord.Orders{}
		}
		observation.Orders.Command = r.command
	}
	action, _ := decision.Output["action"].(map[string]any)
	canonical, spellSlots := r.encoder.Action(tick.cycle, action, observation.Self.Pos)
	for _, slot := range append(slots, spellSlots...) {
		r.recorder.Write(slot)
	}
	row := &policyrecord.Row{T: "row", Tick: tick.cycle, TMs: tMs, UnixMs: decision.Clock.UnixMs, Source: "lua:" + status.Revision,
		Obs: observation, Act: canonical, ActionID: actionID, Seqs: tick.sequences, Clock: decision.Clock}
	if state, ok := decision.Output["internalState"]; ok {
		if encoded, err := json.Marshal(state); err == nil && len(encoded) <= policyrecord.MaxStateBytes {
			row.State = encoded
		}
	}
	if r.opts.Raw {
		row.Output, _ = json.Marshal(decision.Output)
	}
	if rejection != nil && actionID == "" {
		// No ledger ID exists for an action refused without a receipt.
		row.ActionID = "t" + strconv.FormatUint(tick.cycle, 10)
	}
	button := canonical.Button.Kind
	if capability, _ := action["capability"].(string); capability != "" {
		button = capability
	}
	if row.ActionID != "" {
		r.issued[row.ActionID] = policyrecord.Last{Tick: tick.cycle, ActionID: row.ActionID, Button: button}
		if len(r.issued) > 4096 {
			r.issued = map[string]policyrecord.Last{row.ActionID: r.issued[row.ActionID]}
		}
	}
	r.recorder.Write(row)
	if rejection != nil && actionID == "" {
		outcome := policyrecord.Outcome{T: "outcome", Tick: tick.cycle, ActionID: row.ActionID, Status: "not_sent",
			Reason: policyrecord.OutcomeReason(rejection), RawOutcome: "rejected_without_receipt", Payload: rejection}
		r.recorder.Write(outcome)
		r.settle(outcome)
	}
}

// recordRejected notes an action that reached no Send.
func (p *SessionPolicy) recordRejected(ctx context.Context, decision behavior.Decision, action map[string]any, receipt *behavior.ActionReceipt, phase string, cause error) {
	if p.recording == nil {
		return
	}
	if receipt != nil {
		p.recordTick(ctx, decision, strconv.FormatUint(receipt.ActionID, 10), nil)
		return
	}
	capability, _ := action["capability"].(string)
	message := ""
	if cause != nil {
		message = cause.Error()
		if len(message) > 2048 {
			message = message[:2048]
		}
	}
	p.recordTick(ctx, decision, "", map[string]any{"capability": capability, "admissionPhase": phase, "error": message})
}
