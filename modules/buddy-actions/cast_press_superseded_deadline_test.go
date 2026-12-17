package buddyactions

import (
	"context"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// DMW 16 Dec: Arlen's heal presses whose GO was observed but whose heal log
// never arrived (an overheal, a target topped up by someone else) stayed
// waiting_heal_effect when a newer press had already replaced the support
// operation before their effect deadline: the expiry closed the window but
// published no final phase. Lua's ledger kept each one transport_accepted
// for good, and after ~2 h 256 of them filled it ("behavior action ledger
// full") and blocked every action, self_relog included. The expiry now ends
// such a press as server_cast_go_effect_unverified (settled_unverified: GO is
// a positive server fact) and publishes it. Nothing is replayed.
func TestSupersededHealPressSettlesAtItsEffectDeadline(t *testing.T) {
	s, f, advance := rig(t)
	s.sessionID = f.party.SessionId
	learn(s)
	press := func() *supportAttempt {
		s.mu.Lock()
		defer s.mu.Unlock()
		if _, err := s.castPressLocked(context.Background(), &actionsv1.CastSpellRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: 2050, Targets: &actionsv1.SpellCastTargets{Mask: 2, ObjectGuid: ownerGUID}}, "heal", nil); err != nil {
			t.Fatal(err)
		}
		return s.supportOp
	}
	first := press()
	deliverHealReceiptPacket(t, s, opcode.SMSGSpellGo, healReceiptCast(true, s.castCount, ownerGUID))
	if first.view.Phase != "waiting_heal_effect" {
		t.Fatalf("first press after GO: %s", first.view.Phase)
	}
	second := press() // the next heal, before the first's effect deadline
	if second == first || s.supportOp != second {
		t.Fatal("second press did not replace the support operation")
	}
	advance(5 * time.Second)
	s.mu.Lock()
	revision := s.castPressRevision
	s.mu.Unlock()
	// Any later packet runs the observation sweep.
	deliverHealReceiptPacket(t, s, opcode.SMSGSpellStart, healReceiptCast(false, s.castCount+7, 9))
	s.mu.Lock()
	defer s.mu.Unlock()
	if first.view.Phase != "server_cast_go_effect_unverified" || first.view.EffectObserved || !first.view.ServerCastGo {
		t.Fatalf("superseded heal not settled at its deadline: %+v", &first.view)
	}
	if s.castPressRevision == revision {
		t.Fatal("the settled press was not published")
	}
}
