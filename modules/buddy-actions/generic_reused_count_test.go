package buddyactions

import (
	"context"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"testing"
	"time"
)

func TestRetainedGenericRejectionCannotAttributeOldFailureAfterCountReuse(t *testing.T) {
	s, f, advance := genericCastRig(t)
	s.applySpellbookLocked(map[uint32]bool{3018: true})
	req := genericRequest(s, 3018)
	f.failSend = true
	if _, err := s.CastSpell(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	oldCount := s.castCount
	oldFailure := healingRejectionPacket(opcode.SMSGSpellFailure, s.selfGUID, oldCount, 3018)
	// Keep the original entered write UNKNOWN. Other counters can receive
	// their own definitive replies; they do not settle this old wire tuple.
	f.failSend = false

	for i := 0; i < 255; i++ {
		if _, err := s.CastSpell(context.Background(), req); err != nil {
			t.Fatal(i, err)
		}
		if _, err := s.OnPacket(context.Background(), healingRejectionPacket(opcode.SMSGCastFailed, s.selfGUID, s.castCount, 3018)); err != nil {
			t.Fatal(i, err)
		}
	}
	if _, err := s.CastSpell(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if s.castCount != oldCount {
		t.Fatal("fixture did not actually reuse byte count", s.castCount, oldCount)
	}
	revision := s.supportOp.view.OperationRevision
	advance(s.supportOp.until.Sub(s.now()) + time.Millisecond)
	s.supportSnapshotLocked(nil)
	before := len(f.packets)
	if _, err := s.OnPacket(context.Background(), oldFailure); err != nil {
		t.Fatal(err)
	}
	out := state(t, s)
	if out.LastSpellOperation.Phase != "outcome_unconfirmed_no_retry" || out.LastCastFailure != 0 || out.LastSpellOperation.OperationRevision != revision || out.CastPending || len(f.packets) != before {
		t.Fatal("old failure was attributed to a different latest operation after actual count reuse", out, len(f.packets), before)
	}
}
