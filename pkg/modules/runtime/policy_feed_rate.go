package modrt

import (
	"math"
	"sort"
	"strings"
	"sync"
	"time"
)

// A policy may ask for a context feed less often than every tick by returning
//
//	observe = { inventory = { everyMs = 2000 }, loot_roll = { everyMs = 1000 } }
//
// from decide. The host only obeys; how fresh a feed must be is the policy's
// decision. An interval on the decision feed is an idle interval: the host
// decides early whenever something wakes the policy (policy_wake.go). A feed
// may also name the fields it reads (policy_feed_fields.go). Two rules decide
// what is in force:
//
//   - A present observe table is the whole declaration. A context feed it does
//     not mention is read every tick, so observe = {} returns everything to
//     every tick. A decision without an observe key leaves the previous
//     declaration as it was.
//   - A declaration belongs to the policy source that made it. When the
//     policy revision changes, every feed is read every tick until the new
//     source declares otherwise. A same-source VM replacement (fault
//     recovery, reload of the same revision) keeps the declaration.
//
// With no declaration every feed is read every tick.
const policyFeedLongestInterval = 10 * time.Second

type policyFeedRate struct {
	every    time.Duration // zero: every tick
	read     time.Time     // last delivery to Lua; zero: never, or due at once
	sequence string        // sequence of that delivery
}

type policyFeedRates struct {
	mu       sync.Mutex
	epoch    uint64 // VM generation the deliveries belong to
	revision string // policy source the declaration belongs to
	rates    map[string]*policyFeedRate
	fields   map[string]policyFeedFields // per phase; see policy_feed_fields.go
	problems map[string]string           // declaration facts from the latest decision
}

func (r *policyFeedRates) rate(phase string) *policyFeedRate {
	if r.rates == nil {
		r.rates = map[string]*policyFeedRate{}
	}
	row := r.rates[phase]
	if row == nil {
		row = &policyFeedRate{}
		r.rates[phase] = row
	}
	return row
}

// due reports whether a context feed must be read on this tick. A replaced VM
// holds none of the earlier deliveries, so its first tick reads every feed.
func (r *policyFeedRates) due(phase, revision string, epoch uint64, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.revision != revision {
		// Another source never asked for these intervals.
		r.revision, r.problems, r.fields = revision, nil, nil
		for _, row := range r.rates {
			row.every = 0
		}
	}
	if r.epoch != epoch {
		r.epoch = epoch
		for _, row := range r.rates {
			row.read, row.sequence = time.Time{}, ""
		}
	}
	row := r.rate(phase)
	return row.every == 0 || row.read.IsZero() || now.Sub(row.read) >= row.every
}

// fieldsFor is the phase's field declaration in force, or nil for every
// field. due runs first on each tick, so a changed revision has already
// returned every feed to whole observations.
func (r *policyFeedRates) fieldsFor(phase string) policyFeedFields {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fields[phase]
}

func (r *policyFeedRates) delivered(phase, sequence string, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	row := r.rate(phase)
	row.read, row.sequence = now, sequence
}

func (r *policyFeedRates) carried(phase string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rate(phase).sequence
}

// declare applies decide's observe table. A value that cannot be honoured as
// written is adjusted and named; it is a fact for the policy, never a fault.
func (r *policyFeedRates) declare(output map[string]any, feeds []policyFeed) {
	declared, present := output["observe"]
	if !present {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.problems = nil
	problem := func(phase, text string) {
		if r.problems == nil {
			r.problems = map[string]string{}
		}
		r.problems[phase] = text
	}
	table, ok := declared.(map[string]any)
	if list, empty := declared.([]any); empty && len(list) == 0 {
		table, ok = map[string]any{}, true // an empty Lua table has no keys to tell it from a list
	}
	if !ok {
		problem("observe", "ignored: observe must be a table keyed by phase")
		return
	}
	r.fields = nil
	context := map[string]bool{}
	for _, feed := range feeds {
		context[feed.phase] = true
		r.rate(feed.phase).every = 0 // the table is the whole declaration
	}
	for phase, value := range table {
		if !context[phase] {
			problem(phase, "ignored: no such observation feed")
			continue
		}
		entry, _ := value.(map[string]any)
		if spec, present := entry["fields"]; present {
			parsed, problems := parsePolicyFields(spec)
			if parsed != nil {
				if r.fields == nil {
					r.fields = map[string]policyFeedFields{}
				}
				r.fields[phase] = parsed
			}
			if len(problems) != 0 {
				problem(phase+".fields", strings.Join(problems, "; "))
			}
		}
		if _, present := entry["everyMs"]; !present && entry["fields"] != nil {
			continue // fields alone leave the feed on every tick
		}
		ms, numeric := entry["everyMs"].(float64)
		row := r.rate(phase)
		switch {
		case !numeric || math.IsNaN(ms) || ms < 0:
			row.every = 0
			problem(phase, "everyMs must be a number of milliseconds, zero or more; reading every tick")
		case ms > float64(policyFeedLongestInterval/time.Millisecond):
			row.every = policyFeedLongestInterval
			problem(phase, "everyMs clamped to 10000")
		case time.Duration(ms*float64(time.Millisecond)) <= policyObservationInterval:
			row.every = 0 // no faster than the tick itself
		default:
			row.every = time.Duration(ms * float64(time.Millisecond))
		}
	}
}

// view is what the next frame and session.policy_state show for each context feed.
func (r *policyFeedRates) view(feeds []policyFeed, read map[string]bool, now time.Time) map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]any{}
	for i, feed := range feeds {
		row := r.rate(feed.phase)
		if i == len(feeds)-1 && row.every == 0 {
			break // the decision feed is shown only while it has an idle interval
		}
		entry := map[string]any{"everyMs": float64(row.every) / float64(time.Millisecond), "read": read[feed.phase]}
		if !row.read.IsZero() {
			entry["ageMs"] = float64(now.Sub(row.read) / time.Millisecond)
		}
		out[feed.phase] = entry
	}
	if len(r.problems) != 0 {
		names := make([]string, 0, len(r.problems))
		for name := range r.problems {
			names = append(names, name)
		}
		sort.Strings(names)
		problems := map[string]any{}
		for _, name := range names {
			problems[name] = r.problems[name]
		}
		out["declarationProblems"] = problems
	}
	return out
}

// rollCustody reports a roll press of this session whose outcome is not yet
// settled. Its receipt arrives only in the roll feed, so that feed stays on
// the tick while such a press is outstanding, whatever interval was declared.
func (m *Manager) rollCustody(sessionID string) bool {
	m.policySpells.mu.Lock()
	defer m.policySpells.mu.Unlock()
	for _, op := range m.policySpells.active {
		if op.roll != nil && op.origin.SessionID == sessionID {
			return true
		}
	}
	return false
}
