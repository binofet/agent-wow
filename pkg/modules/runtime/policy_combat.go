package modrt

import (
	"sync"
	"time"

	world "github.com/agent-wow/agent-wow/modules/buddy-world"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/policyrecord"
)

const maxCombatBatch = 4096

// One feed per managed recording. The packet owner only appends numeric
// facts. No recorder writes, disk waits or slot assignments on its path.
type combatFeed struct {
	mu         sync.Mutex
	self, next uint64
	queue      []incomingCombat
	dropped    map[uint64]uint64
}
type incomingCombat struct {
	visit, source, target uint64
	record                policyrecord.Combat
}

func (f *combatFeed) push(op uint16, p []byte, scope *modv1.TransportScope) {
	if f.self == 0 || scope.GetSelfGuid() != f.self || !scope.VisitBound || scope.VisitRevision == 0 {
		return
	}
	e, count, duration := world.CombatFact(uint32(op), p, f.self)
	if e == nil {
		return
	}
	c := policyrecord.Combat{T: "combat", UnixMs: time.Now().UnixMilli(), Kind: e.Kind, Spell: e.SpellId, Count: count, Duration: duration, Malformed: e.Malformed}
	if e.AmountKnown {
		v := e.Amount
		c.Amount = &v
	}
	if e.ResultKnown {
		v := e.Result
		c.Result = &v
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	if len(f.queue) >= maxCombatBatch {
		if f.dropped == nil {
			f.dropped = map[uint64]uint64{}
		}
		f.dropped[scope.VisitRevision]++
		return
	}
	c.Sequence = f.next
	f.queue = append(f.queue, incomingCombat{scope.VisitRevision, e.SourceGuid, e.TargetGuid, c})
}

func (f *combatFeed) take(visit uint64, final bool) ([]incomingCombat, uint64, uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	// The network may already be in a later visit than the policy.
	i := 0
	for i < len(f.queue) && f.queue[i].visit <= visit {
		i++
	}
	batch := f.queue[:i:i]
	f.queue = f.queue[i:]
	var lost, unbound uint64
	for v, count := range f.dropped {
		if v <= visit || final {
			if v == visit {
				lost += count
			} else {
				unbound += count
			}
			delete(f.dropped, v)
		}
	}
	if final {
		unbound += uint64(len(f.queue))
		f.queue = nil
	}
	return batch, lost, unbound
}

func (r *policyRecording) flushCombat(final bool) {
	if r.encoder == nil {
		return
	}
	batch, lost, unbound := r.feed.take(r.visit, final)
	var rows []policyrecord.Combat
	for _, v := range batch {
		if v.visit != r.visit {
			unbound++
			continue
		}
		row := v.record
		if n, ok := r.encoder.Units.Lookup(v.source); ok && v.source != 0 {
			row.Source = &n
		}
		if n, ok := r.encoder.Units.Lookup(v.target); ok && v.target != 0 {
			row.Target = &n
		}
		rows = append(rows, row)
	}
	if lost > 0 {
		rows = append(rows, policyrecord.Combat{T: "combat", Kind: "gap", Dropped: lost})
	}
	// Never attribute a skipped or still-future visit to this episode.
	if unbound > 0 {
		rows = append(rows, policyrecord.Combat{T: "combat", Kind: "unbound_gap", Dropped: unbound})
	}
	if len(rows) > 0 {
		r.recorder.Write(rows)
	}
}

func (r *policyRecording) interval(tick uint64, ms int64) *policyrecord.Interval {
	if r.previous == 0 {
		return nil
	}
	dt := ms - r.previousMs
	gap := &policyrecord.Interval{Previous: r.previous, Elapsed: dt, Irregular: dt <= 0 || dt > int64(3*policyObservationInterval/(2*time.Millisecond))}
	if tick > r.previous {
		gap.Missing = tick - r.previous - 1
	}
	return gap
}
