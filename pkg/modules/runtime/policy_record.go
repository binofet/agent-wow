package modrt

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/agent-wow/agent-wow/pkg/behavior"
	moddisc "github.com/agent-wow/agent-wow/pkg/modules/discovery"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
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
	carried     []string // context feeds not read this tick; their sequence is the last delivery

	// Set once per tick by prepareTick.
	canonical *policyrecord.Observation
	tMs       int64
	// Set by consultNetwork when a network was asked for this tick's action.
	net *networkAnswer
}

type policyRecording struct {
	mu              sync.Mutex
	opts            policyrecord.Options
	recorder        *policyrecord.Recorder
	body            string
	encoder         *policyrecord.Encounter
	episode         string
	revision        string
	tick            uint64
	startMs         int64
	issued          map[string]policyrecord.Last // action id -> tick and button
	last            *policyrecord.Last
	command         *policyrecord.Order
	hostCalls       []string // methods other callers invoked since the previous row
	ownFrame        string   // the body's last written movement packet seen
	ownFacing       *float64
	alive           *bool
	feed            combatFeed
	visit, previous uint64
	previousMs      int64
	// ownReport reads the body's last written movement packet. It is fixed
	// for the session and captured once, outside the tick's locks.
	ownReport func() *modv1.WorldPacket
}

const hostCallParamBytes = 4 << 10

// recordHostCall notes a module call made by something other than the
// recorded policy (a Python host or a tool on the JSON-RPC port). Those calls
// act on the body without passing through the policy's decision, so the rows
// around them must say so. The module manifest says which methods only read
// or query; every other call is kept, including one with no declared effect.
func (m *Manager) recordHostCall(method, effect string, params []byte, callErr error) {
	if effect == moddisc.EffectRead || effect == moddisc.EffectQuery {
		return
	}
	m.mu.Lock()
	host := m.policy
	m.mu.Unlock()
	if host == nil || host.recording == nil || host.recording.recorder.Stopped() {
		return
	}
	r := host.recording
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.episode == "" {
		return
	}
	call := policyrecord.HostCall{T: "host", Tick: r.tick, Source: "host:jsonrpc", Method: method}
	if len(params) <= hostCallParamBytes && json.Valid(params) {
		call.Params = append(json.RawMessage(nil), params...)
	}
	if callErr != nil {
		call.Error = callErr.Error()
		if len(call.Error) > 512 {
			call.Error = call.Error[:512]
		}
	}
	r.recorder.Write(call)
	for _, seen := range r.hostCalls {
		if seen == method {
			return
		}
	}
	if len(r.hostCalls) < 32 {
		r.hostCalls = append(r.hostCalls, method)
	}
}

// recordAdvisory keeps the second, between-tick decision the movement-points
// pass makes while a dispatch is in flight. Its output can only carry standing
// geometry, never an action.
func (p *SessionPolicy) recordAdvisory(decision behavior.Decision) {
	r := p.recording
	if r == nil || r.recorder.Stopped() {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.episode == "" {
		return
	}
	record := map[string]any{"t": "advisory", "tick": r.tick, "kind": "movement_points", "clock": decision.Clock}
	standing := []string{}
	for key := range decision.Output {
		standing = append(standing, key)
	}
	sort.Strings(standing)
	record["keys"] = standing
	if r.opts.Raw {
		if encoded, err := json.Marshal(decision.Output); err == nil {
			record["output"] = json.RawMessage(encoded)
		}
	}
	r.recorder.Write(record)
}

// ownKeys reads the body's own last written movement packet: the exact
// movement keys it is holding, as a human client's packets would show them.
func (p *SessionPolicy) ownKeys(r *policyRecording, frame *modv1.WorldPacket) *policyrecord.Keys {
	self, _ := strconv.ParseUint(p.body, 10, 64)
	if frame == nil {
		return nil
	}
	info, ok := movementinfo.OwnFrame(frame.GetPayload(), self)
	if !ok {
		return nil
	}
	keys := &policyrecord.Keys{}
	if info.Flags&0x1 != 0 {
		keys.Fwd = 1
	} else if info.Flags&0x2 != 0 {
		keys.Fwd = -1
	}
	if info.Flags&0x4 != 0 {
		keys.Strafe = -1
	} else if info.Flags&0x8 != 0 {
		keys.Strafe = 1
	}
	facing := float64(info.Orientation)
	if r.ownFacing != nil {
		keys.Turn = math.Round(math.Remainder(facing-*r.ownFacing, 2*math.Pi)*1000) / 1000
	}
	identity := strconv.FormatUint(uint64(frame.GetOpcode()), 10) + ":" + string(frame.GetPayload())
	keys.Jump = frame.GetOpcode() == opcode.MSGMoveJump && identity != r.ownFrame
	r.ownFacing, r.ownFrame = &facing, identity
	return keys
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
	p.manager.mu.Lock()
	report := p.manager.session.OwnMovementReport
	p.manager.mu.Unlock()
	recording := &policyRecording{opts: opts, recorder: recorder, body: p.body, ownReport: report}
	recording.feed.self, _ = strconv.ParseUint(p.body, 10, 64)
	p.manager.mu.Lock()
	p.manager.combatFeed = &recording.feed
	p.manager.mu.Unlock()
	p.recording = recording
	p.vm.SetIngressObserver(recording.ingress)
	p.manager.logger.Info("policy record enabled", "root", opts.Root, "body", p.body, "raw", opts.Raw)
}

func (p *SessionPolicy) stopRecording() {
	if p.recording != nil {
		p.vm.SetIngressObserver(nil)
		r := p.recording
		p.manager.mu.Lock()
		if p.manager.combatFeed == &r.feed {
			p.manager.combatFeed = nil
		}
		p.manager.mu.Unlock()
		r.mu.Lock()
		r.flushCombat(true)
		r.mu.Unlock()
		r.recorder.Close("policy_closed")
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
	r.flushCombat(false)
	r.visit, r.previous, r.previousMs, r.alive = visit, 0, 0, nil
	unix := time.Now().UnixMilli()
	r.episode, r.revision, r.encoder = episode, "", policyrecord.NewEncounter(policyrecord.DefaultUnitSlots)
	r.startMs, r.issued, r.last = clock.MonotonicMs, map[string]policyrecord.Last{}, nil
	if !r.recorder.Begin(policyrecord.Header{Episode: episode + "-" + strconv.FormatInt(unix, 10), BodyGUID: p.body, SessionID: sessionID,
		VisitID: strconv.FormatUint(visit, 10), Game: policyrecord.GameWotLK, TickMs: int(policyObservationInterval / time.Millisecond),
		StartedUnixMs: unix, Source: "lua:" + status.Revision, Producer: "agent-wow/modrt", UnitSlots: policyrecord.DefaultUnitSlots}) {
		// A full queue must never append a new visit to the previous episode.
		// Ingress and decisions stay suspended until Begin succeeds on a later tick.
		r.episode, r.encoder = "", nil
	}
}

// prepareTick builds the tick's canonical observation once, so a network
// asked for this tick's action and the row written for it see the same one.
// It returns nil when nothing is being recorded. Callers hold advance.
func (p *SessionPolicy) prepareTick(tick *policyTick, decision behavior.Decision) *policyrecord.Observation {
	r := p.recording
	if r == nil || tick == nil || tick.observation == nil || r.recorder.Stopped() {
		return nil
	}
	if tick.canonical != nil {
		return tick.canonical
	}
	status := p.vm.Status()
	source := p.source // guarded by advance, held by every caller
	// No manager lock here: the caller holds advance, and the report function
	// was captured when recording started.
	var frame *modv1.WorldPacket
	if r.ownReport != nil {
		frame = r.ownReport()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.episode == "" {
		return nil
	}
	if status.Revision != r.revision {
		r.revision = status.Revision
		r.recorder.PolicySource(status.Revision, source)
	}
	r.tick = tick.cycle
	tMs := decision.Clock.MonotonicMs - r.startMs
	observation, slots := r.encoder.Observe(tick.cycle, tMs, tick.observation)
	for _, slot := range slots {
		r.recorder.Write(slot)
	}
	r.flushCombat(false)
	observation.Last = r.last
	// The keys held as the tick starts. The keys a decision leads to are the
	// next row's: act.move.keys of tick t is obs.self.keys of tick t+1.
	observation.Self.Keys = p.ownKeys(r, frame)
	// The body's own death and revival, for the result summary.
	if alive := observation.Self.Alive; alive != nil {
		if r.alive != nil && *r.alive != *alive {
			kind := "death"
			if *alive {
				kind = "revive"
			}
			r.recorder.Write(policyrecord.Signal{T: "signal", Tick: tick.cycle, Kind: kind, Slot: new(int)})
		}
		r.alive = alive
	}
	if r.command != nil {
		if observation.Orders == nil {
			observation.Orders = &policyrecord.Orders{}
		}
		observation.Orders.Command = r.command
	}
	tick.canonical, tick.tMs = observation, tMs
	return observation
}

// recordTick writes one tick's row. rejection is set when the action was never
// written; actionID is empty when the decision carried no action.
func (p *SessionPolicy) recordTick(ctx context.Context, decision behavior.Decision, actionID string, rejection map[string]any) {
	r := p.recording
	tick, _ := ctx.Value(policyTickKey{}).(*policyTick)
	observation := p.prepareTick(tick, decision)
	if observation == nil {
		return
	}
	status := p.vm.Status()
	tMs := tick.tMs
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.episode == "" {
		return
	}
	action, _ := decision.Output["action"].(map[string]any)
	canonical, spellSlots := r.encoder.Action(tick.cycle, action, observation.Self.Pos)
	for _, slot := range spellSlots {
		r.recorder.Write(slot)
	}
	// Movement the decision asks for beside its one action.
	for _, standing := range [][2]string{{"followFormation", "follow_formation"}, {"portalCatchup", "portal_catchup"}, {"movementPoints", "movement_points"}} {
		if _, ok := decision.Output[standing[0]].(map[string]any); ok {
			canonical.Move.Standing = append(canonical.Move.Standing, standing[1])
		}
	}
	if canonical.Move.Intent != nil && canonical.Move.Intent.Kind == "keep" && len(canonical.Move.Standing) != 0 && canonical.Move.Standing[0] != "movement_points" {
		canonical.Move.Intent = &policyrecord.Intent{Kind: "follow"}
	}
	row := &policyrecord.Row{T: "row", Tick: tick.cycle, TMs: tMs, UnixMs: decision.Clock.UnixMs, Source: "lua:" + status.Revision,
		Obs: observation, Act: canonical, ActionID: actionID, Seqs: tick.sequences, Carried: tick.carried, Clock: decision.Clock, HostCalls: r.hostCalls}
	r.hostCalls = nil
	if tick.net != nil && tick.net.used {
		// A network chose this tick's action; Lua's own is kept as a shadow.
		row.Source, row.Dropped = tick.net.source, tick.net.dropped
	}
	defer p.recordShadow(r, tick, observation, "lua:"+status.Revision)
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
	row.Interval = r.interval(row.Tick, row.TMs)
	if r.recorder.Write(row) {
		r.previous, r.previousMs = row.Tick, row.TMs
	}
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
