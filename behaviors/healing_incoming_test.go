package behaviors

import (
	"context"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// clockedHealingPolicy composes healing.lua like the encounter host does, but
// lets the test supply the frame clock so incoming-damage history is exact.
func clockedHealingPolicy(t *testing.T) string {
	t.Helper()
	return "local healing = (function()\n" + healingPolicy(t) + "\nend)()\n" + `
return {
  on_event = healing.on_event,
  decide = function(frame)
    if frame.input.kind == "offense_hold" then return {hold=healing.offense_hold(frame.input.nowMs)} end
    return healing.decide({session_id=frame.session_id, cursor=frame.cursor, pending=frame.pending,
      clock={monotonicMs=frame.input.nowMs}, input=frame.input})
  end,
  export_state = healing.export_state,
  import_state = healing.import_state,
}`
}

func decideHealingAt(t *testing.T, session *behavior.Session, sequence string, nowMs int) behavior.Decision {
	t.Helper()
	decision, err := session.Decide(context.Background(), map[string]any{
		"kind": "healing", "observationSequence": sequence, "nowMs": nowMs,
	})
	if err != nil {
		t.Fatal(err)
	}
	return decision
}

func offenseHoldAt(t *testing.T, session *behavior.Session, nowMs int) any {
	t.Helper()
	decision, err := session.Decide(context.Background(), map[string]any{"kind": "offense_hold", "nowMs": nowMs})
	if err != nil {
		t.Fatal(err)
	}
	return decision.Output["hold"]
}

// Dire Maul West, 14 Dec: the priest kept Flash Healing herself against
// steady ~475 spell hits while a loose Seether meleed the mage ~650/s.
type incomingFrame struct {
	at                    int
	healer, mage, nixwick int // health out of 3000; 0 omits the patient
}

func incomingObservation(frame incomingFrame, spells []any) map[string]any {
	var patients []any
	if frame.healer > 0 {
		patients = append(patients, patient("1", frame.healer, 3000, 0, false, true))
	}
	if frame.mage > 0 {
		patients = append(patients, patient("93", frame.mage, 3000, 20, false, true))
	}
	if frame.nixwick > 0 {
		patients = append(patients, patient("95", frame.nixwick, 3000, 15, false, true))
	}
	return healingObservation(true, 4000, patients, spells)
}

func incomingSpells() []any {
	flashHeal := healRank(10917, 56, 7, 900, 380, 1500, 0, 40, false)
	greaterHeal := healRank(2060, 40, 1, 950, 370, 3000, 0, 40, false)
	return []any{flashHeal, greaterHeal}
}

func runIncoming(t *testing.T, session *behavior.Session, frames []incomingFrame) behavior.Decision {
	t.Helper()
	var last behavior.Decision
	for _, frame := range frames {
		last = decideHealingAt(t, session, enqueueHealing(t, session, incomingObservation(frame, incomingSpells())), frame.at)
	}
	return last
}

// Healer at 70% after a 475 hit, mage at 80% but losing ~550-600/s, Nixwick
// at 85%. Current health alone picks the healer; projected health picks the mage.
func steadyHealerDroppingMage() []incomingFrame {
	return []incomingFrame{
		{at: 0, healer: 2575, nixwick: 2550},
		{at: 500, healer: 2100, nixwick: 2550},
		{at: 1000, healer: 2100, nixwick: 2550},
		{at: 1500, healer: 2100, nixwick: 2550},
		{at: 2000, healer: 2100, mage: 2950, nixwick: 2550},
		{at: 2500, healer: 2100, mage: 2700, nixwick: 2550},
		{at: 3000, healer: 2100, mage: 2400, nixwick: 2550},
	}
}

func TestHealingIncomingDamageOutranksSteadierLowerHealth(t *testing.T) {
	session := newHealingSession(t, clockedHealingPolicy(t))
	requireHeal(t, runIncoming(t, session, steadyHealerDroppingMage()), "93", 10917)
	if hold := offenseHoldAt(t, session, 3000); hold == nil {
		t.Fatal("healer damage was not held while the mage is dropping")
	}
}

func TestHealingDroppingAllyAboveThresholdStillNeedsHealAndHoldsDamage(t *testing.T) {
	session := newHealingSession(t, clockedHealingPolicy(t))
	// Everyone at or above the 85% standing threshold; the mage is still
	// losing ~500/s, which is the moment the live priest cast Shadow Word: Pain.
	decision := runIncoming(t, session, []incomingFrame{
		{at: 0, mage: 2990, nixwick: 2550},
		{at: 500, mage: 2850, nixwick: 2550},
		{at: 1000, mage: 2700, nixwick: 2550},
	})
	requireHeal(t, decision, "93", 10917)
	if hold := offenseHoldAt(t, session, 1000); hold != "patient_dropping" {
		t.Fatalf("offense hold = %v, want patient_dropping", hold)
	}
	// Stale evidence does not hold damage forever.
	if hold := offenseHoldAt(t, session, 1000+3001); hold != nil {
		t.Fatalf("stale offense hold = %v", hold)
	}
}

func TestHealingStableModerateDamageDoesNotHoldOffense(t *testing.T) {
	session := newHealingSession(t, clockedHealingPolicy(t))
	decision := runIncoming(t, session, []incomingFrame{
		{at: 0, mage: 2900, nixwick: 2700},
		{at: 1000, mage: 2900, nixwick: 2700},
		{at: 2000, mage: 2900, nixwick: 2700},
	})
	requireHeal(t, decision, "", 0)
	if hold := offenseHoldAt(t, session, 2000); hold != nil {
		t.Fatalf("offense held without a hurt or dropping patient: %v", hold)
	}
}

func TestHealingSelfPreservationWhenHealerActuallyInDanger(t *testing.T) {
	session := newHealingSession(t, clockedHealingPolicy(t))
	frames := steadyHealerDroppingMage()
	for i := range frames {
		frames[i].healer -= 800 // 1300/3000 = 43% after the hit
	}
	requireHeal(t, runIncoming(t, session, frames), "1", 10917)
}
