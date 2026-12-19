package modrt

import (
	"encoding/binary"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"testing"
)

func TestCombatFeed(t *testing.T) {
	f := combatFeed{self: 5}
	scope := &modv1.TransportScope{SelfGuid: 5, VisitBound: true, VisitRevision: 1}
	cast := func(goEvent bool) []byte {
		data := []byte{0, 1, 7, 0}
		for _, x := range []uint32{133, 0, 1200} {
			data = binary.LittleEndian.AppendUint32(data, x)
		}
		if goEvent {
			data = append(data, 0, 0)
		}
		return append(data, 2, 0, 0, 0, 1, 5)
	}
	f.push(opcode.SMSGSpellStart, cast(false), nil)
	f.push(opcode.SMSGSpellStart, cast(false), scope)
	f.push(opcode.SMSGSpellGo, cast(true), scope)
	f.push(opcode.SMSGCastFailed, []byte{0, 133, 0, 0, 0, 19}, scope)
	f.push(opcode.SMSGSpellStart, nil, scope)
	f.push(opcode.SMSGMessagechat, []byte("not combat"), scope)
	scope.VisitRevision++
	heal := []byte{1, 5, 1, 7}
	for _, x := range []uint32{2050, 100, 20, 0} {
		heal = binary.LittleEndian.AppendUint32(heal, x)
	}
	f.push(opcode.SMSGSpellheallog, append(heal, 0, 0), scope)
	q, lost, _ := f.take(1, false)
	if len(q) != 4 || lost != 0 {
		t.Fatal(q, lost)
	}
	a, b, c, d := q[0], q[1], q[2], q[3]
	if a.source != 7 || a.target != 5 || a.record.Kind != "cast_start" || *a.record.Duration != 1200 || *a.record.Count != 0 || b.record.Kind != "cast_go" || b.record.Duration != nil || b.record.Amount != nil || c.source != 5 || *c.record.Result != 19 || !d.record.Malformed || d.record.Spell != 0 {
		t.Fatal(q)
	}
	q, lost, _ = f.take(2, false)
	if len(q) != 1 || lost != 0 || *q[0].record.Amount != 80 || q[0].record.Sequence != 5 {
		t.Fatal(q)
	}
	for i := 0; i < maxCombatBatch+2; i++ {
		f.push(opcode.SMSGSpellGo, cast(true), scope)
	}
	q, lost, _ = f.take(2, true)
	if len(q) != maxCombatBatch || lost != 2 {
		t.Fatal(len(q), lost)
	}
}
func TestCombatIntervals(t *testing.T) {
	r := policyRecording{}
	if r.interval(1, 10) != nil {
		t.Fatal("fabricated prior")
	}
	r.previous, r.previousMs = 1, 10
	for _, tc := range []struct {
		tick uint64
		ms   int64
		skip uint64
		late bool
	}{{2, 385, 0, false}, {2, 386, 0, true}, {3, 260, 1, false}, {6, 1300, 4, true}, {2, 9, 0, true}} {
		got := r.interval(tc.tick, tc.ms)
		if got.Missing != tc.skip || got.Irregular != tc.late || got.Elapsed != tc.ms-10 {
			t.Fatal(got)
		}
	}
}

func TestCombatFeedDelayedVisit(t *testing.T) {
	f := combatFeed{self: 4}
	scope := &modv1.TransportScope{SelfGuid: 4, VisitBound: true, VisitRevision: 2}
	// An exhausted queue in a future visit cannot be charged to this one.
	for i := 0; i <= maxCombatBatch; i++ {
		f.push(opcode.SMSGCastFailed, []byte{0, 133, 0, 0, 0, 19}, scope)
	}
	if q, n, _ := f.take(1, false); len(q) != 0 || n != 0 {
		t.Fatal(len(q), n)
	}
	if q, n, _ := f.take(2, false); len(q) != maxCombatBatch || n != 1 {
		t.Fatal(len(q), n)
	}
}

func TestCombatFeedShutdownAcrossVisits(t *testing.T) {
	f := combatFeed{self: 4, dropped: map[uint64]uint64{1: 2, 2: 4, 3: 8}}
	f.push(opcode.SMSGCastFailed, []byte{0, 133, 0, 0, 0, 19}, &modv1.TransportScope{SelfGuid: 4, VisitBound: true, VisitRevision: 3})
	if q, lost, unbound := f.take(2, true); len(q) != 0 || lost != 4 || unbound != 11 {
		t.Fatal(len(q), lost, unbound)
	}
}
