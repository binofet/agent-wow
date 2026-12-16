package behavior

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
)

const capacityMovementPolicy = `return {
 decide=function(f)return {action={capability="approach_target",sessionId=f.session_id,selfGuid="91",visitId="1",targetGuid="123",requestId=f.input.requestId}}end,
 on_event=function()return true end,
 export_state=function()return {version=1,data={}}end,
 import_state=function()return true end}`

func capacityDecision(t *testing.T, s *Session, request string) Decision {
	t.Helper()
	d, err := s.Decide(context.Background(), map[string]any{"requestId": request})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func capacityReceipt(t *testing.T, s *Session, id uint64, outcome ActionOutcome) {
	t.Helper()
	if _, err := s.Enqueue(Event{Kind: "action_result", Receipt: &ActionReceipt{SessionID: s.id, ActionID: id, Outcome: outcome}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestActionCapacityRetainedUnknownDoesNotFenceDistinctMovement(t *testing.T) {
	s := newTestSessionWithPolicy(t, capacityMovementPolicy)
	for i := 0; i < maxPendingActions; i++ {
		id := sessionReserve(t, s, capacityDecision(t, s, fmt.Sprintf("old-%d", i)))
		capacityReceipt(t, s, id, ActionUnknown)
	}
	old := s.Outstanding()
	if len(old) != maxPendingActions {
		t.Fatal("original UNKNOWN history missing", len(old))
	}
	if _, err := s.Reload(context.Background(), capacityMovementPolicy+"\n-- retain history", s.Status().Revision); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(old, s.Outstanding()) {
		t.Fatal("reload changed UNKNOWN history")
	}
	d := capacityDecision(t, s, "fresh-distinct-movement")
	id, err := s.ReserveAction(d)
	if err != nil || id != uint64(maxPendingActions+1) {
		t.Fatal("retained historical UNKNOWNs fenced a new movement reservation", id, err)
	}
	if _, err = s.ReserveAction(d); !errors.Is(err, ErrFenced) {
		t.Fatal("same decision replayed", err)
	}
	capacityReceipt(t, s, id, ActionSettledUnverified)
	if !reflect.DeepEqual(old, s.Outstanding()) {
		t.Fatal("new operation settled or changed an earlier UNKNOWN", old, s.Outstanding())
	}
	// A later exact result still resolves only its original retained operation.
	capacityReceipt(t, s, old[0].ActionID, ActionFailed)
	if !reflect.DeepEqual(old[1:], s.Outstanding()) {
		t.Fatal("late result lost another operation", s.Outstanding())
	}
}

func TestActionCapacityStillBoundsActualReservationsAndAcceptedWrites(t *testing.T) {
	for _, accepted := range []bool{false, true} {
		t.Run(fmt.Sprint(accepted), func(t *testing.T) {
			s := newTestSessionWithPolicy(t, capacityMovementPolicy)
			var first uint64
			for i := 0; i < ordinaryActionLimit; i++ {
				id := sessionReserve(t, s, capacityDecision(t, s, fmt.Sprintf("active-%d", i)))
				if first == 0 {
					first = id
				}
				if accepted {
					capacityReceipt(t, s, id, ActionTransportAccepted)
				}
			}
			before := s.Outstanding()
			d := capacityDecision(t, s, "capacity-must-hold")
			if _, err := s.ReserveAction(d); !errors.Is(err, ErrActionCapacity) {
				t.Fatal("actual in-flight reservations exceeded the unchanged bound", err)
			}
			if !reflect.DeepEqual(before, s.Outstanding()) {
				t.Fatal("capacity rejection mutated an entered operation")
			}
			if _, err := s.Enqueue(Event{Kind: "action_result", Receipt: &ActionReceipt{SessionID: s.id, ActionID: first, Outcome: ActionUnknown}}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.ReserveAction(d); !errors.Is(err, ErrFenced) {
				t.Fatal("uncommitted ingress bypassed the decision fence", err)
			}
			if err := s.Drain(context.Background()); err != nil {
				t.Fatal(err)
			}
			next := capacityDecision(t, s, "after-known-unknown-result")
			if id, err := s.ReserveAction(next); err != nil || id != uint64(ordinaryActionLimit+1) {
				t.Fatal("returned UNKNOWN did not release its reservation capacity", id, err)
			}
			if _, err := s.ReserveAction(capacityDecision(t, s, "still-full")); !errors.Is(err, ErrActionCapacity) {
				t.Fatal("UNKNOWN history accidentally removed the remaining live bound", err)
			}
		})
	}
}

// A refused proposal must always reach Lua as not_dispatched, otherwise the
// policy waits forever for a receipt the host could not record.
func TestActionCapacityRejectionAlwaysRecordableBesideFullLedger(t *testing.T) {
	for _, fill := range []ActionOutcome{ActionUnknown, ActionReserved} {
		s := newTestSessionWithPolicy(t, capacityMovementPolicy)
		fillCount := maxPendingActions
		if fill == ActionReserved {
			fillCount = ordinaryActionLimit
		}
		for i := 0; i < fillCount; i++ {
			id := sessionReserve(t, s, capacityDecision(t, s, fmt.Sprintf("old-%d", i)))
			if fill == ActionUnknown {
				capacityReceipt(t, s, id, ActionUnknown)
			}
		}
		d := capacityDecision(t, s, "refused")
		if fill == ActionReserved {
			if _, err := s.ReserveAction(d); !errors.Is(err, ErrActionCapacity) {
				t.Fatal("a full ordinary ledger must still bound dispatch", err)
			}
		}
		id, err := s.RejectAction(d)
		if err != nil {
			t.Fatalf("fill=%s: refusal could not be recorded: %v", fill, err)
		}
		before := len(s.Outstanding())
		if _, err := s.Enqueue(Event{Kind: "action_result", Receipt: &ActionReceipt{SessionID: s.id, ActionID: id, Outcome: ActionNotDispatched, NeverDispatched: true}}); err != nil {
			t.Fatal(err)
		}
		if err := s.Drain(context.Background()); err != nil {
			t.Fatal(err)
		}
		if after := len(s.Outstanding()); after != before-1 {
			t.Fatalf("fill=%s: rejection did not retire (%d -> %d)", fill, before, after)
		}
	}
}

// Ordinary actions stop at the ordinary limit; the last slots belong to the
// never-stop recovery rungs.
const ordinaryActionLimit = maxPendingActions - recoveryReservedActions

const capacityRecoveryPolicy = `return {
 decide=function(f)
  local kind=f.input.kind
  if kind=="relog" then return {action={capability="self_relog",sessionId=f.session_id,selfGuid="91",reason="test"}} end
  if kind=="stop" then return {action={capability="stop_movement",sessionId=f.session_id,selfGuid="91",visitId="1"}} end
  if kind=="witness" then return {action={capability="move_body",sessionId=f.session_id,selfGuid="91",visitId="1",witnessPose=true}} end
  if kind=="step" then return {action={capability="move_body",sessionId=f.session_id,selfGuid="91",visitId="1",durationMs=200}} end
  return {action={capability="approach_target",sessionId=f.session_id,selfGuid="91",visitId="1",targetGuid="123"},
   capacity=f.pending_capacity,reserve=f.pending_recovery_reserve,active=f.pending_active}
 end,
 on_event=function()return true end,
 export_state=function()return {version=1,data={}}end,
 import_state=function()return true end}`

// DMW 16 Dec 14:37: Arlen's ledger held 256 in-flight heal rows and her
// self_relog was refused "behavior action ledger full", a stop state. A
// ledger full of ordinary actions refuses the next ordinary action (and an
// ordinary body step) but still admits self_relog, stop_movement and the
// witness press from the reserved slots; status and the Lua frame report the
// occupancy before it fills.
func TestFullOrdinaryLedgerStillAdmitsRecoveryRungs(t *testing.T) {
	s := newTestSessionWithPolicy(t, capacityRecoveryPolicy)
	decide := func(kind string) Decision {
		t.Helper()
		d, err := s.Decide(context.Background(), map[string]any{"kind": kind})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	first := decide("ordinary")
	if first.Output["capacity"] != "256" || first.Output["reserve"] != "16" || first.Output["active"] != "0" {
		t.Fatalf("frame occupancy: %+v", first.Output)
	}
	sessionReserve(t, s, first)
	for i := 1; i < ordinaryActionLimit; i++ {
		sessionReserve(t, s, decide("ordinary"))
	}
	st := s.Status()
	if st.PendingActive != ordinaryActionLimit || st.PendingCapacity != maxPendingActions || st.PendingRecoveryReserve != recoveryReservedActions {
		t.Fatalf("status occupancy: %+v", st)
	}
	for _, kind := range []string{"ordinary", "step"} {
		if _, err := s.ReserveAction(decide(kind)); !errors.Is(err, ErrActionCapacity) {
			t.Fatalf("%s action used the recovery reserve: %v", kind, err)
		}
	}
	for _, kind := range []string{"relog", "stop", "witness"} {
		if _, err := s.ReserveAction(decide(kind)); err != nil {
			t.Fatalf("%s refused beside a full ordinary ledger: %v", kind, err)
		}
	}
	// The reserve itself is bounded too.
	for s.Status().PendingActive < maxPendingActions {
		sessionReserve(t, s, decide("relog"))
	}
	if _, err := s.ReserveAction(decide("relog")); !errors.Is(err, ErrActionCapacity) {
		t.Fatalf("the reserve is unbounded: %v", err)
	}
}

// Grommash, review of 943: stop_movement is an everyday press. 240 ordinary
// rows plus 16 attempted stops must still leave self_relog its own slots:
// stops (and the witness press) stop at 252, the relog alone reaches 256.
func TestEverydayStopsNeverTakeTheRelogSlots(t *testing.T) {
	s := newTestSessionWithPolicy(t, capacityRecoveryPolicy)
	decide := func(kind string) Decision {
		t.Helper()
		d, err := s.Decide(context.Background(), map[string]any{"kind": kind})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	for i := 0; i < ordinaryActionLimit; i++ {
		sessionReserve(t, s, decide("ordinary"))
	}
	admitted := 0
	for i := 0; i < recoveryReservedActions; i++ {
		_, err := s.ReserveAction(decide("stop"))
		switch {
		case err == nil:
			admitted++
		case !errors.Is(err, ErrActionCapacity):
			t.Fatal(err)
		}
	}
	if admitted != recoveryReservedActions-relogReservedActions {
		t.Fatalf("stops admitted from the reserve: %d", admitted)
	}
	if _, err := s.ReserveAction(decide("witness")); !errors.Is(err, ErrActionCapacity) {
		t.Fatalf("the witness press took a relog slot: %v", err)
	}
	for i := 0; i < relogReservedActions; i++ {
		if _, err := s.ReserveAction(decide("relog")); err != nil {
			t.Fatalf("self_relog %d refused after 240 ordinary rows and 16 stops: %v", i, err)
		}
	}
	if st := s.Status(); st.PendingActive != maxPendingActions {
		t.Fatalf("occupancy: %+v", st)
	}
}
