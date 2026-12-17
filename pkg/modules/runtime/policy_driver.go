package modrt

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/agent-wow/agent-wow/pkg/behavior"
	moddisc "github.com/agent-wow/agent-wow/pkg/modules/discovery"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var policyPhase = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

const policyObservationInterval = 250 * time.Millisecond

// policyDecisionReadLimit bounds the decision feed's read; context feeds keep
// one interval and fall back to an unavailable record.
const policyDecisionReadLimit = 4 * policyObservationInterval

type policyFeed struct {
	phase, method string
}

// StartObservedPolicy connects reflected read feeds to a single Lua writer.
// The final feed supplies the decision phase. Earlier feeds update context.
func (m *Manager) StartObservedPolicy(ctx context.Context, source, binding string, contextBindings ...string) error {
	return m.StartObservedPolicyWithOptions(ctx, source, binding, behavior.SessionOptions{}, contextBindings...)
}

// StartObservedPolicyWithOptions uses the same configured callback budget for
// initialization, observation decisions, and replacement policies.
func (m *Manager) StartObservedPolicyWithOptions(ctx context.Context, source, binding string, options behavior.SessionOptions, contextBindings ...string) error {
	catalog, _, err := m.observedSession()
	if err != nil {
		return err
	}
	var feeds []policyFeed
	phases := make(map[string]bool)
	for _, entry := range append(append([]string(nil), contextBindings...), binding) {
		phase, method, ok := strings.Cut(entry, "=")
		if !ok || !policyPhase.MatchString(phase) || phases[phase] {
			return fmt.Errorf("policy observation must use a unique phase=module.alias binding")
		}
		phases[phase] = true
		feed, err := catalog.Catalog.ForMethod(method)
		if err != nil {
			return err
		}
		if feed.Methods[0].Effect != moddisc.EffectRead {
			return fmt.Errorf("policy observation %q must be a reflected read", method)
		}
		feeds = append(feeds, policyFeed{phase: phase, method: method})
	}
	// Only the decision feed must be available to attach. Optional factual
	// contexts are invalidated explicitly by the running pump if unavailable.
	if _, err := m.readPolicyObservation(ctx, catalog.SessionID, feeds[len(feeds)-1].method); err != nil {
		return err
	}
	// Inventory is an optional factual context for the shared encounter policy.
	// Older/absent modules remain usable; new manifests advertise this read.
	if feeds[len(feeds)-1].method == encounterObservationMethod && !phases["inventory"] {
		if facts, err := catalog.Catalog.ForMethod("buddy-inventory.state"); err == nil && facts.Methods[0].Effect == moddisc.EffectRead {
			feeds = append([]policyFeed{{phase: "inventory", method: "buddy-inventory.state"}}, feeds...)
		}
	}
	if feeds[len(feeds)-1].method == encounterObservationMethod && !phases["corpse_loot"] {
		if facts, err := catalog.Catalog.ForMethod("buddy-loot.observe_corpses"); err == nil && facts.Methods[0].Effect == moddisc.EffectRead {
			feeds = append([]policyFeed{{phase: "corpse_loot", method: "buddy-loot.observe_corpses"}}, feeds...)
		}
	}
	if feeds[len(feeds)-1].method == encounterObservationMethod && !phases["loot_roll"] {
		if facts, err := catalog.Catalog.ForMethod("buddy-inventory.rolls"); err == nil && facts.Methods[0].Effect == moddisc.EffectRead {
			feeds = append([]policyFeed{{phase: "loot_roll", method: "buddy-inventory.rolls"}}, feeds...)
		}
	}
	host, err := m.StartPolicyWithOptions(ctx, source, options)
	if err != nil {
		return err
	}
	go host.runObservation(ctx, catalog.SessionID, feeds)
	return nil
}

func (p *SessionPolicy) runObservation(parent context.Context, sid string, feeds []policyFeed) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	stop := context.AfterFunc(p.lifetime, cancel)
	defer stop()
	if feeds[len(feeds)-1].method == encounterObservationMethod {
		// A canceled observation loop will never publish another current
		// decision. Use the host context to release while Actions still lives.
		defer p.manager.renewPolicyEncounterLease(context.Background(), 0)
	}

	// Observe at most once per interval. The module's data stays live between
	// decisions, and delayed RPCs never overlap ticks or advance twice.
	ticker := time.NewTicker(policyObservationInterval)
	defer ticker.Stop()
	var inFlight chan error
	defer func() {
		cancel()
		if inFlight != nil {
			<-inFlight
		}
	}()
	var lastProblem string
	phase := feeds[len(feeds)-1].phase
	for ctx.Err() == nil {
		var err error
		completed := false
		if inFlight != nil {
			select {
			case err = <-inFlight:
				inFlight = nil
				completed = true
			default:
				// The current read/decision prefix owns this tick. Entered sends
				// are separate and do not hold this slot after admission.
			}
		}
		// A policy that asked to decide less often skips the cycle until its
		// interval has passed or something wakes it (policy_wake.go).
		if inFlight == nil && !p.idleSkip(phase, time.Now()) {
			p.wakeSeen.Store(p.manager.policyWakes.Load())
			inFlight = make(chan error, 1)
			result := inFlight
			go func() {
				var advisory error
				if feeds[len(feeds)-1].method == encounterObservationMethod && p.dispatchAwaiting.Load() > 0 && p.movementPointsAvailable() {
					bounded, cancel := context.WithTimeout(ctx, policyObservationInterval)
					advisory = p.stepMovementPointsObservation(bounded, sid)
					cancel()
				}
				result <- errors.Join(advisory, p.observeAndStep(ctx, sid, feeds, true))
			}()
		}
		if completed && err != nil && ctx.Err() == nil {
			if message := err.Error(); message != lastProblem {
				p.manager.logger.Warn("Lua observation step failed", "phase", phase, "error", message)
				lastProblem = message
			}
		} else if completed && lastProblem != "" {
			p.manager.logger.Info("Lua observation resumed", "phase", phase)
			lastProblem = ""
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (p *SessionPolicy) stepObservation(ctx context.Context, sid string, feeds []policyFeed) error {
	return p.observeAndStep(ctx, sid, feeds, false)
}

type policyObservationReadKey struct{}

type policyFeedHealth struct {
	Phase     string `json:"phase"`
	Method    string `json:"method"`
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
	// NotDue marks a context feed the policy asked for less often and that
	// was therefore not read on this cycle; Available then describes nothing.
	NotDue bool `json:"notDue,omitempty"`
}

// Progress of the actual observation pump, distinct from the last successful
// Lua decision. A required-feed failure must not masquerade as healthy idle.
type policyObservationHealth struct {
	SessionID     string                `json:"sessionId"`
	CharacterGUID string                `json:"characterGuid"`
	Cycle         string                `json:"cycle"`
	Phase         string                `json:"phase"`
	Clock         behavior.ClockReading `json:"clock"`
	Feeds         []policyFeedHealth    `json:"feeds"`
	FeedRates     map[string]any        `json:"feedRates,omitempty"`
	Error         string                `json:"error,omitempty"`
}

func (p *SessionPolicy) observeAndStep(ctx context.Context, sid string, feeds []policyFeed, asynchronous bool) (stepError error) {
	health := policyObservationHealth{SessionID: sid, CharacterGUID: p.body, Cycle: strconv.FormatUint(p.observationCycle.Add(1), 10), Phase: "observing", Feeds: []policyFeedHealth{}}
	health.Clock, _ = p.vm.Clock()
	p.observationHealth.Store(&health)
	// Every publication is detached; state reads never wait for an RPC or see
	// a partly updated array. Error remains an owned failed cycle, not success.
	finished := health
	defer func() {
		finished.Clock, _ = p.vm.Clock()
		finished.Phase = "decision_committed"
		if stepError != nil {
			finished.Phase = "awaiting_observation_or_recovery"
			finished.Error = stepError.Error()
		}
		p.observationHealth.Store(&finished)
	}()
	// A fenced policy applies nothing. Reading and queueing observations for
	// it only fills the queue that operator events and its own recovery need.
	// Offer the recovery it is due, and observe again once it is running.
	if p.vm.Status().Fault != "" {
		p.advance.Lock()
		err := p.recoverDecisionLocked(ctx)
		p.advance.Unlock()
		if fault := p.vm.Status().Fault; fault != "" {
			return errors.Join(err, behavior.ErrSessionFault, errors.New(fault))
		}
	}
	observations := make([]map[string]any, len(feeds))
	events := make([]behavior.Event, len(feeds))
	type readResult struct {
		index    int
		observed map[string]any
		event    behavior.Event
		err      error
	}
	results := make(chan readResult, len(feeds))
	// The decision feed is always read. A context feed is read when the
	// policy's declared interval has passed, on the first tick of a VM, and,
	// for the roll feed, whenever a roll press still awaits its receipt.
	now, running := time.Now(), p.vm.Status()
	due := make([]bool, len(feeds))
	reads := 0
	for i, feed := range feeds {
		due[i] = i == len(feeds)-1 || p.feedRates.due(feed.phase, running.Revision, running.Epoch, now) ||
			feed.method == inventoryModule+".rolls" && p.manager.rollCustody(sid)
		if due[i] {
			reads++
		}
	}
	for i, feed := range feeds {
		if !due[i] {
			continue
		}
		go func(i int, feed policyFeed) {
			// A context read gets one observation interval, not a chain of
			// thirty-second waits ahead of current combat. Capture on return,
			// before batching/backpressure, and never re-date cached facts.
			// The decision read gets a few intervals: on a starved host a
			// late answer is kept, which is cheaper than discarding the whole
			// cycle and reading it again. Its clock is read by CaptureEvent
			// below, after the answer arrived, never at the read's start, so
			// Lua sees the answer's true age.
			// The next cycle waits for this one, so reads never overlap.
			limit := policyObservationInterval
			if i == len(feeds)-1 {
				limit = policyDecisionReadLimit
			}
			read, cancel := context.WithTimeout(context.WithValue(ctx, policyObservationReadKey{}, true), limit)
			defer cancel()
			observed, err := p.manager.readPolicyObservation(read, sid, feed.method)
			if err != nil && i < len(feeds)-1 && ctx.Err() == nil {
				observed = map[string]any{"sessionId": sid, "selfGuid": p.body, "available": false,
					"unavailableReason": err.Error(), "observationMethod": feed.method}
				err = nil
			}
			var event behavior.Event
			if err == nil {
				// Lua gets only what the policy declared it reads, before the
				// observation is detached and converted; the host keeps it whole.
				delivered := p.feedRates.fieldsFor(feed.phase).filtered(observed)
				event, err = p.vm.CaptureEvent(behavior.Event{Kind: feed.phase + "_observation", Value: delivered})
			}
			results <- readResult{index: i, observed: observed, event: event, err: err}
		}(i, feed)
	}
	var readError error
	for ; reads > 0; reads-- {
		r := <-results
		observations[r.index], events[r.index] = r.observed, r.event
		readError = errors.Join(readError, r.err)
	}
	for i, feed := range feeds {
		if !due[i] {
			finished.Feeds = append(finished.Feeds, policyFeedHealth{Phase: feed.phase, Method: feed.method, NotDue: true})
			continue
		}
		available := observations[i] != nil && observations[i]["available"] != false
		reason, _ := observations[i]["unavailableReason"].(string)
		finished.Feeds = append(finished.Feeds, policyFeedHealth{Phase: feed.phase, Method: feed.method, Available: available, Reason: reason})
	}
	if readError != nil {
		return readError
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	primary := feeds[len(feeds)-1]
	phase := primary.phase
	var visit uint64
	if primary.method == encounterObservationMethod {
		observed := observations[len(observations)-1]
		if observed["selfGuid"] != p.body {
			return errors.New("encounter observation did not identify the current body")
		}
		encoded, _ := observed["visitId"].(string)
		var err error
		visit, err = strconv.ParseUint(encoded, 10, 64)
		if err != nil || visit == 0 || strconv.FormatUint(visit, 10) != encoded {
			return errors.New("encounter observation did not identify the current visit")
		}
	}
	if primary.method == encounterObservationMethod {
		p.beginTick(sid, visit)
	}
	sequences := make(map[string]any, len(feeds))
	read, carried := make(map[string]bool, len(feeds)), []string(nil)
	for i, feed := range feeds {
		if !due[i] {
			// Lua still holds the last delivery; name it so its own
			// "is my copy the current one" checks keep their meaning.
			if last := p.feedRates.carried(feed.phase); last != "" {
				sequences[feed.phase] = last
			}
			carried = append(carried, feed.phase)
			continue
		}
		sequence, err := p.enqueueCapturedObservation(ctx, events[i])
		if err != nil {
			return err
		}
		sequences[feed.phase] = strconv.FormatUint(sequence, 10)
		read[feed.phase] = true
		p.feedRates.delivered(feed.phase, sequences[feed.phase].(string), now)
	}
	rates := p.feedRates.view(feeds, read, now)
	finished.FeedRates = rates
	if primary.method == encounterObservationMethod {
		party, _ := observations[len(observations)-1]["party"].(map[string]any)
		group, _ := party["group"].(map[string]any)
		groupGUID, _ := instanceEntryUint64(group["groupGuid"], false)
		ctx = context.WithValue(ctx, policyEncounterVisitKey{}, policyEncounterObservation{visit: visit, sequence: sequences[phase].(string), group: groupGUID})
	}
	if p.recording != nil && primary.method == encounterObservationMethod {
		ctx = context.WithValue(ctx, policyTickKey{}, &policyTick{cycle: p.observationCycle.Load(), sessionID: sid, visit: visit,
			observation: observations[len(observations)-1], sequences: sequences, carried: carried})
	}
	input := map[string]any{"kind": phase, "observationSequence": sequences[phase], "observationSequences": sequences}
	if len(feeds) > 1 || len(rates) > 0 {
		// Each context feed's interval, whether it was read for this frame and
		// its age, plus anything about the last declaration that was adjusted.
		input["observationFeeds"] = rates
	}
	output, _, err := p.step(ctx, input, nil, asynchronous)
	if err == nil && output != nil {
		p.feedRates.declare(output, feeds)
	}
	return err
}

func (p *SessionPolicy) enqueueObservation(ctx context.Context, phase string, observed map[string]any) (uint64, error) {
	event := behavior.Event{Kind: phase + "_observation", Value: observed}
	return p.enqueueCapturedObservation(ctx, event)
}

func (p *SessionPolicy) enqueueCapturedObservation(ctx context.Context, event behavior.Event) (uint64, error) {
	event, err := p.vm.CaptureEvent(event)
	if err != nil {
		return 0, err
	}
	sequence, err := p.Enqueue(event)
	if errors.Is(err, behavior.ErrEventBackpressure) {
		// Apply buffered events before retrying the unwritten observation.
		// This does not re-run an action or skip an earlier receipt.
		p.advance.Lock()
		drainErr := p.recoverDecisionLocked(ctx)
		if drainErr == nil {
			drainErr = p.vm.Drain(ctx)
		}
		p.advance.Unlock()
		if drainErr != nil {
			return 0, drainErr
		}
		sequence, err = p.Enqueue(event)
	}
	return sequence, err
}

func (m *Manager) readPolicyObservation(ctx context.Context, sid, method string) (map[string]any, error) {
	readStarted := m.unsettledMovementClock()
	answer, types, err := m.invokeMessage(ctx, method, nil, true)
	if err != nil {
		return nil, err
	}
	if method == encounterObservationMethod {
		m.settleUnknownMovement(sid, answer, readStarted)
	}
	if method == inventoryModule+".rolls" {
		if err := m.reconcileRollReceipts(sid, answer); err != nil {
			return nil, err
		}
	}
	// The same map the protojson text would decode to, without the text.
	observed, err := observationValue(answer.ProtoReflect(), types)
	if err != nil {
		name, alias, _ := strings.Cut(method, ".")
		return nil, &CallError{Code: -32000, Module: name, Method: alias, Err: status.Error(codes.Internal, err.Error())}
	}
	if observed["sessionId"] != sid {
		return nil, fmt.Errorf("policy observation %q did not identify the current session", method)
	}
	if method == encounterObservationMethod {
		if observed["hostRequested"] != true {
			return nil, fmt.Errorf("policy observation %q requires the session encounter lease", method)
		}
		observed["hostTargetRangeBandSupported"] = m.targetRangeBandSupported()
		if _, publishesTemplates := observed["creatureTemplates"].(map[string]any); publishesTemplates && m.session.SendScopedPacket != nil {
			observed["hostCreatureTemplateQuerySupported"] = true
		}
	} else if owned, present := observed["hostOwned"]; present && owned != true {
		return nil, fmt.Errorf("policy observation %q reports the native writer still owns the action", method)
	}
	return observed, nil
}
