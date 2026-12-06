package behavior

import (
	"context"
	"errors"
	"testing"
)

func TestPendingActionKeepsDetachedProposalThroughRecovery(t *testing.T) {
	ctx := context.Background()
	source := `return {on_event=function()return true end,
 decide=function(f)if f.input.propose then return {action={capability="plan_route_leg",targetGuid="42",observation={large="not retained"}}} end;return {pending=f.pending} end,
 export_state=function()return {version=1,data={}}end,import_state=function()return true end}`
	s, err := NewSession(ctx, "pending-proposal", source)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d, err := s.Decide(ctx, map[string]any{"propose": true})
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	// Neither the caller's proposal nor the returned inspection may mutate custody.
	d.Output["action"].(map[string]any)["capability"] = "forged"
	if _, err = s.Enqueue(Event{Kind: "action_result", Receipt: &ActionReceipt{SessionID: "pending-proposal", ActionID: id, Outcome: ActionUnknown}}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Reload(ctx, source, s.Status().Revision); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		d, err := s.Decide(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		rows := d.Output["pending"].([]any)
		row := rows[0].(map[string]any)
		action, ok := row["action"].(map[string]any)
		if len(rows) != 1 || row["outcome"] != "unknown" || !ok || action["capability"] != "plan_route_leg" || action["targetGuid"] != "42" || action["observation"] != nil {
			t.Fatal("pending custody lost its original proposal", d.Output)
		}
		action["targetGuid"] = "forged"
	}
	check()
	check()
}

func TestDistinctButtonPressesKeepUnknownsPastOrdinaryLedgerCapacity(t *testing.T) {
	ctx := context.Background()
	s, err := NewSession(ctx, "presses", `return {
 on_event=function()return true end,
 decide=function(f)return {action={capability="cast_spell",spellId=7386}}end,
 export_state=function()return {version=1,data={}}end,import_state=function()return true end}`)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for i := uint64(1); i <= 300; i++ {
		d, err := s.Decide(ctx, nil)
		if err != nil {
			t.Fatal(i, err)
		}
		// New facts between selection and reservation cannot veto a button.
		if _, err = s.Enqueue(Event{Kind: "fresh_fact"}); err != nil {
			t.Fatal(err)
		}
		id, err := s.ReserveButtonPress(d)
		if err != nil || id != i {
			t.Fatal("distinct press refused", i, id, err)
		}
		if _, err = s.ReserveButtonPress(d); !errors.Is(err, ErrFenced) {
			t.Fatal("same decision replayed", err)
		}
		if _, err = s.Enqueue(Event{Kind: "action_result", Receipt: &ActionReceipt{SessionID: "presses", ActionID: id, Outcome: ActionUnknown}}); err != nil {
			t.Fatal(err)
		}
	}
	if err = s.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	_, pending := s.Inspect()
	if len(pending) != 300 {
		t.Fatal("earlier UNKNOWN discarded", len(pending))
	}
	for i, r := range pending {
		if r.ActionID != uint64(i+1) || r.Outcome != ActionUnknown {
			t.Fatal("original custody changed", r)
		}
	}
	d, err := s.Decide(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReserveAction(d); !errors.Is(err, ErrActionCapacity) {
		t.Fatal("ordinary action capacity changed", err)
	}
	if _, err = s.ReserveButtonPress(d); err != nil {
		t.Fatal("ordinary capacity blocked button", err)
	}
	s.Close()
	if _, err = s.ReserveButtonPress(d); !errors.Is(err, ErrSessionClosed) {
		t.Fatal("explicit stop ignored", err)
	}
}
