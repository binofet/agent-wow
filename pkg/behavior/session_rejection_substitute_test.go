package behavior

import (
	"context"
	"errors"
	"testing"
)

// A host may send an action that came from an attached policy in place of the
// decision's own output. The ledger stays exact: the decision must be the
// newest one, its own proposal must first be closed as not sent, and the
// substitute takes one ticket like any other action.
func TestAdmitSubstituteIssuesOneTicketForTheNewestDecision(t *testing.T) {
	ctx := context.Background()
	s, err := NewSession(ctx, "substitute", `local n=0;return {on_event=function()return true end,
 decide=function() n=n+1; if n==2 then return {action={capability="lua_choice"}} end; return {} end,
 export_state=function()return {version=1,data={n=n}}end,import_state=function(c)n=c.data.n;return true end}`)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	substitute := map[string]any{"action": map[string]any{"capability": "network_choice"}}

	// A decision that proposed nothing holds no ticket and cannot reserve.
	idle, err := s.Decide(ctx, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReserveAction(idle); !errors.Is(err, ErrFenced) {
		t.Fatal("an action-less decision reserved", err)
	}
	if _, err = s.AdmitSubstitute(idle, map[string]any{}); err == nil {
		t.Fatal("a substitute without an action was admitted")
	}
	admitted, err := s.AdmitSubstitute(idle, substitute)
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.ReserveAction(admitted)
	if err != nil || id != 1 {
		t.Fatal(id, err)
	}
	// One use: the same ticket cannot reserve again.
	if _, err = s.ReserveAction(admitted); !errors.Is(err, ErrFenced) {
		t.Fatal("a substitute ticket was used twice", err)
	}
	// The ledger names the action that was reserved, not anything Lua said.
	if rows := s.Outstanding(); len(rows) != 1 || rows[0].Action["capability"] != "network_choice" {
		t.Fatalf("ledger %+v", rows)
	}

	// A decision that proposed its own action: the proposal must be closed
	// first, so Lua learns it was not sent.
	own, err := s.Decide(ctx, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.AdmitSubstitute(own, substitute); !errors.Is(err, ErrFenced) {
		t.Fatal("a substitute was admitted over an open Lua proposal", err)
	}
	// The older decision is no longer the newest.
	if _, err = s.AdmitSubstitute(idle, substitute); !errors.Is(err, ErrFenced) {
		t.Fatal("a stale decision was admitted", err)
	}
	rejected, err := s.RejectAction(own)
	if err != nil || rejected != 2 {
		t.Fatal(rejected, err)
	}
	admitted, err = s.AdmitSubstitute(own, substitute)
	if err != nil {
		t.Fatal(err)
	}
	if id, err = s.ReserveButtonPress(admitted); err != nil || id != 3 {
		t.Fatal(id, err)
	}
	// A later decision closes the window for the earlier one.
	if _, err = s.Decide(ctx, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.AdmitSubstitute(own, substitute); !errors.Is(err, ErrFenced) {
		t.Fatal("an old decision was admitted after a newer one", err)
	}
}
