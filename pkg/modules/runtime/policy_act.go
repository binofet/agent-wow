package modrt

import (
	"context"
	"fmt"
	"maps"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/agent-wow/agent-wow/pkg/behavior"
	"github.com/agent-wow/agent-wow/pkg/policyact"
	"github.com/agent-wow/agent-wow/pkg/policyrecord"
)

// PolicyActOptions attaches an out-of-process policy at the decision hook.
// It decides nothing itself: it carries the tick's observation out and a
// canonical action back, and the action goes through the same resolve,
// admission and send path as a Lua action.
type PolicyActOptions struct {
	Address string
	// Mode is policyact.ModeShadow (default) or policyact.ModeControl.
	Mode string
	// Deadline is how long a control tick waits for the action before it
	// uses the Lua decision. Zero uses DefaultPolicyActDeadline.
	Deadline time.Duration
}

const DefaultPolicyActDeadline = 100 * time.Millisecond

type policyActing struct {
	client   *policyact.Client
	mode     string
	deadline time.Duration
	// unawaited counts replies written outside a tick (all of shadow mode).
	unawaited atomic.Uint64
}

// networkAnswer is what a control tick learned from the network.
type networkAnswer struct {
	source  string
	status  string // answered | abstained | timeout | invalid | unmappable
	err     string
	act     *policyrecord.Action
	dropped []string
	latency time.Duration
	used    bool
	// lua is the Lua decision's own action when the network's replaced it,
	// and superseded the ledger ID under which Lua was told it was not sent.
	lua        map[string]any
	superseded string
	// reason is Lua's stated reason when it held the body for the tick.
	reason string
}

// SetPolicyAct attaches a policy socket to the policy started afterwards. It
// needs recording on: a network that sees or moves a body is always recorded.
func (m *Manager) SetPolicyAct(options PolicyActOptions) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.policyAct = &options
}

func (p *SessionPolicy) startActing(options *PolicyActOptions) {
	if options == nil || options.Address == "" {
		return
	}
	if p.recording == nil {
		p.manager.logger.Warn("policy act disabled: it requires policy recording")
		return
	}
	mode, deadline := options.Mode, options.Deadline
	if mode != policyact.ModeControl {
		mode = policyact.ModeShadow
	}
	if deadline <= 0 {
		deadline = DefaultPolicyActDeadline
	}
	r := p.recording
	acting := &policyActing{mode: mode, deadline: deadline}
	client, err := policyact.Connect(options.Address, policyact.Hello{SchemaVersion: policyrecord.SchemaVersion, Game: policyrecord.GameWotLK,
		BodyGUID: p.body, Mode: mode, TickMs: int(policyObservationInterval / time.Millisecond), DeadlineMs: int(deadline / time.Millisecond)},
		func(reply policyact.Reply) { r.unawaitedReply(mode, reply); acting.unawaited.Add(1) },
		func(format string, args ...any) { p.manager.logger.Info(fmt.Sprintf(format, args...)) })
	if err != nil {
		p.manager.logger.Warn("policy act disabled", "error", err)
		return
	}
	acting.client = client
	p.acting = acting
	p.manager.logger.Info("policy act enabled", "address", options.Address, "mode", mode, "deadlineMs", deadline.Milliseconds())
}

func (p *SessionPolicy) stopActing() {
	if p.acting != nil {
		p.acting.client.Close()
	}
}

// consultNetwork runs in control mode only, after Lua has decided and before
// anything is dispatched. When the network answers in time with an action the
// harness can carry out, that action replaces Lua's for this tick. In every
// other case the Lua decision stands untouched. Callers hold advance.
func (p *SessionPolicy) consultNetwork(ctx context.Context, decision *behavior.Decision) {
	a := p.acting
	tick, _ := ctx.Value(policyTickKey{}).(*policyTick)
	if a == nil || a.mode != policyact.ModeControl || tick == nil {
		return
	}
	observation := p.prepareTick(tick, *decision)
	if observation == nil {
		return
	}
	r := p.recording
	r.mu.Lock()
	episode := r.episode
	r.mu.Unlock()
	answer := &networkAnswer{source: a.client.Source(), status: "timeout"}
	tick.net = answer
	if answer.source == "" {
		answer.status = "disconnected"
		return
	}
	reply, ok := a.client.Ask(policyact.Obs{Episode: episode, Tick: tick.cycle, Obs: observation}, a.deadline)
	if !ok {
		return
	}
	answer.source, answer.latency, answer.act = reply.Source, reply.Latency, reply.Act.Act
	switch {
	case reply.Invalid != "":
		answer.status, answer.err = "invalid", reply.Invalid
		return
	case reply.Act.Act == nil:
		answer.status = "abstained"
		return
	}
	r.mu.Lock()
	r.encoder.Normalize(reply.Act.Act)
	lowered, dropped, err := r.encoder.Lower(*reply.Act.Act, tick.observation)
	r.mu.Unlock()
	answer.dropped = dropped
	if err != nil {
		answer.status, answer.err = "unmappable", err.Error()
		return
	}
	if hold, _ := decision.Output["attachedPolicy"].(map[string]any); hold["hold"] == true {
		// Lua keeps the body this tick: an owner's hold or stop, a dead
		// body, an operator recovery, or an action of Lua's own in progress.
		// The answer is recorded so the tick is not lost to the network's
		// history, and nothing from it is sent.
		answer.status = "held"
		answer.reason, _ = hold["reason"].(string)
		return
	}
	answer.lua, _ = decision.Output["action"].(map[string]any)
	if answer.lua != nil && !policyrecord.InActionSpace(answer.lua) {
		// Lua proposed something the attached policy cannot express, such as
		// a movement lease, a loot roll or a party message. Control covers
		// presses and movement only, so that proposal goes ahead and the
		// network's answer for this tick is recorded but not used.
		answer.status, answer.lua = "yielded", nil
		return
	}
	output := maps.Clone(decision.Output)
	if output == nil {
		output = map[string]any{}
	}
	// The request ID names Lua's own proposal. It must not travel with the
	// substitute, or the substitute's receipts would reach Lua looking like
	// results of the action Lua asked for.
	requestID := policyActionRequestID(*decision)
	delete(output, "actionRequestId")
	if lowered == nil {
		delete(output, "action")
	} else {
		output["action"] = lowered
		switch lowered["capability"] {
		case "approach_target", "stop_movement", "move_body":
			// The network is steering this tick; Lua's standing follow
			// outputs would pull the body the other way.
			delete(output, "followFormation")
			delete(output, "portalCatchup")
		}
	}
	// Lua's ledger must stay true. Its own proposal, if it made one, is
	// closed as not sent before the network's action takes a ticket of its
	// own; Lua receives that receipt and, later, the receipts of the action
	// that was sent in its place.
	if answer.lua != nil {
		id, err := p.vm.RejectAction(*decision)
		if err != nil {
			answer.status, answer.err = "fenced", err.Error()
			return
		}
		// The receipt has the shape of any other admission rejection, so a
		// policy that already reconciles those by request ID, owner and mode
		// reconciles this one the same way.
		capability, _ := answer.lua["capability"].(string)
		mode, _ := answer.lua["mode"].(string)
		owner, _ := answer.lua["owner"].(string)
		answer.superseded = strconv.FormatUint(id, 10)
		payload := map[string]any{"capability": capability, "mode": mode, "owner": owner,
			"error":          "not sent: superseded by attached policy " + answer.source,
			"admissionPhase": "superseded_by_attached_policy", "admissionRejected": true,
			"transport_written": false, "supersededBy": answer.source}
		if requestID != "" {
			payload["policy_request_id"] = requestID
		}
		p.rejectedReceipt = &behavior.ActionReceipt{SessionID: p.vm.Status().SessionID, ActionID: id, Outcome: behavior.ActionNotDispatched, NeverDispatched: true, Payload: payload}
	}
	answer.status, answer.used = "answered", true
	if lowered == nil {
		decision.Output = output
		return
	}
	admitted, err := p.vm.AdmitSubstitute(*decision, output)
	if err != nil {
		// Nothing is sent this tick; the row says so.
		delete(output, "action")
		decision.Output = output
		answer.err = "substitute not admitted: " + err.Error()
		answer.dropped = append(answer.dropped, "action")
		return
	}
	*decision = admitted
}

// recordShadow writes the action of whichever policy did not act this tick.
// In shadow mode it sends the observation and the reply is written when it
// arrives, so the tick never waits. Callers hold r.mu.
func (p *SessionPolicy) recordShadow(r *policyRecording, tick *policyTick, observation *policyrecord.Observation, lua string) {
	a := p.acting
	if a == nil {
		return
	}
	if a.mode != policyact.ModeControl {
		a.client.Send(policyact.Obs{Episode: r.episode, Tick: tick.cycle, Obs: observation})
		return
	}
	answer := tick.net
	if answer == nil {
		return
	}
	shadow := policyrecord.Shadow{T: "shadow", Tick: tick.cycle, Source: answer.source, Status: answer.status, Error: answer.err, Reason: answer.reason, Act: answer.act, Dropped: answer.dropped}
	if answer.latency > 0 {
		ms := answer.latency.Milliseconds()
		shadow.LatencyMs = &ms
	}
	if answer.used {
		canonical, slots := r.encoder.Action(tick.cycle, answer.lua, observation.Self.Pos)
		for _, slot := range slots {
			r.recorder.Write(slot)
		}
		shadow = policyrecord.Shadow{T: "shadow", Tick: tick.cycle, Source: lua, Status: "superseded", Act: &canonical, LatencyMs: shadow.LatencyMs,
			ActionID: answer.superseded, Error: answer.err}
	}
	r.recorder.Write(shadow)
}

// unawaitedReply records a reply no tick was waiting for: every reply in
// shadow mode, and a reply that missed its deadline in control mode.
func (r *policyRecording) unawaitedReply(mode string, reply policyact.Reply) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.episode == "" || r.recorder.Stopped() {
		return
	}
	shadow := policyrecord.Shadow{T: "shadow", Tick: reply.Tick, Source: reply.Source, Act: reply.Act.Act, State: reply.State, Status: "answered"}
	ms := reply.Latency.Milliseconds()
	shadow.LatencyMs = &ms
	switch {
	case reply.Invalid != "":
		shadow.Status, shadow.Error = "invalid", reply.Invalid
	case reply.Act.Act == nil:
		shadow.Status = "abstained"
	}
	if reply.Act.Act != nil && r.encoder != nil {
		r.encoder.Normalize(reply.Act.Act)
	}
	switch {
	case shadow.Status != "answered":
	case mode == policyact.ModeControl:
		shadow.Status = "late"
	}
	r.recorder.Write(shadow)
}
