package buddyactions

import (
	"strings"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// Each melee press keeps its own receipt. A server START or STOP carries no
// request ID: it confirms a press only when exactly one open press has its
// direction, target and visit, and is never guessed onto one of several.
func TestOverlappingMeleePressesKeepSeparateReceipts(t *testing.T) {
	t.Run("different targets", func(t *testing.T) {
		s, _, a, _ := meleeReceiptFixture(t, true)
		b := s.reserveMeleeOperationLocked(strings.Repeat("b", 64), meleeReceiptTarget+1, true)
		if a == b || len(s.meleePresses) != 2 {
			t.Fatal("second press replaced the first", s.meleePresses)
		}
		deliverMeleeReceipt(t, s, opcode.SMSGAttackstart, meleeReceiptStart(s.selfGUID, meleeReceiptTarget+1))
		if b.view.Phase != "confirmed_attack_start" || a.view.Phase != "waiting_server" || a.view.CorrelationAmbiguous || b.view.CorrelationAmbiguous {
			t.Fatalf("START(B) settled the wrong press: a=%v b=%v", &a.view, &b.view)
		}
		if s.meleePressAmbiguousResults != 0 {
			t.Fatal("a unique match was counted as ambiguous")
		}
	})

	t.Run("same target", func(t *testing.T) {
		s, advance, a, _ := meleeReceiptFixture(t, true)
		b := s.reserveMeleeOperationLocked(strings.Repeat("b", 64), meleeReceiptTarget, true)
		deliverMeleeReceipt(t, s, opcode.SMSGAttackstart, meleeReceiptStart(s.selfGUID, meleeReceiptTarget))
		if !s.state.AutoAttacking || s.state.AutoAttackTargetGuid != meleeReceiptTarget {
			t.Fatal("the realm's START was not observed", s.stateLocked())
		}
		for _, op := range []*meleeAttempt{a, b} {
			if op.view.Phase != "waiting_server" || !op.view.CorrelationAmbiguous {
				t.Fatalf("a realm START was guessed onto one of two same-target presses: %v", &op.view)
			}
		}
		if s.meleePressAmbiguousResults != 1 || s.stateLocked().MeleePressAmbiguousResults != 1 {
			t.Fatal("ambiguous result not counted")
		}
		advance(meleeReceiptLimit)
		s.expireMeleeOperationLocked()
		for _, op := range []*meleeAttempt{a, b} {
			if op.view.Phase != "outcome_unconfirmed_no_retry" || !op.view.CorrelationAmbiguous {
				t.Fatalf("ambiguous press did not settle unconfirmed: %v", &op.view)
			}
		}
	})

	t.Run("one report per delivery", func(t *testing.T) {
		s, advance, a, tokenA := meleeReceiptFixture(t, true)
		tokenB := strings.Repeat("b", 64)
		b := s.reserveMeleeOperationLocked(tokenB, meleeReceiptTarget+1, true)
		advance(meleeReceiptLimit)
		s.expireMeleeOperationLocked()
		unrelated := meleeReceiptStart(7, meleeReceiptTarget)
		first, got := deliverMeleeReceipt(t, s, opcode.SMSGAttackstart, unrelated)
		if first != tokenA || got.GetOperationRevision() != a.view.OperationRevision || a.token != "" || b.token != tokenB {
			t.Fatalf("first delivery reported %q, want the oldest press %q", first, tokenA)
		}
		second, _ := deliverMeleeReceipt(t, s, opcode.SMSGAttackstart, unrelated)
		if second != tokenB || b.token != "" {
			t.Fatalf("second delivery reported %q, want %q", second, tokenB)
		}
		if third, _ := deliverMeleeReceipt(t, s, opcode.SMSGAttackstart, unrelated); third != "" {
			t.Fatal("a settled receipt was reported twice", third)
		}
	})

	t.Run("pruning keeps open and unreported presses", func(t *testing.T) {
		s, advance, first, _ := meleeReceiptFixture(t, true)
		advance(time.Millisecond)
		for i := 0; i < meleePressLimit+8; i++ {
			op := s.reserveMeleeOperationLocked("", meleeReceiptTarget+uint64(i)+1, true)
			op.view.Phase = "outcome_unconfirmed_no_retry"
		}
		if len(s.meleePresses) != meleePressLimit || s.meleePresses[0] != first || first.view.Phase != "waiting_server" {
			t.Fatalf("pruning dropped an open press or kept too many: %d", len(s.meleePresses))
		}
		if st := s.stateLocked(); len(st.MeleePresses) != meleePressLimit || st.MeleePressesTruncated || st.MeleePresses[0].Phase != "waiting_server" {
			t.Fatal("public view lost the open press", len(st.MeleePresses), st.MeleePressesTruncated)
		}
	})
}
