package behavior

import (
	"context"
	"errors"
	"strings"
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

func TestPendingPressProjectionFitsWhileFullCustodySurvivesReload(t *testing.T) {
	ctx := context.Background()
	source := `return {on_event=function()return true end,
 decide=function(f)return {count=#f.pending,total=f.pending_total,truncated=f.pending_truncated,
 action={capability="cast_spell",sessionId=f.session_id,selfGuid="4",targetGuid="3",spellId=7386,requestId="REQUEST_ID"}}end,
 export_state=function()return {version=1,data={}}end,import_state=function()return true end}`
	source = strings.ReplaceAll(source, "REQUEST_ID", strings.Repeat("r", 128))
	s, err := NewSessionWithOptions(ctx, "small-presses", source, SessionOptions{ValueBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for i := 0; i < 1000; i++ {
		d, err := s.Decide(ctx, nil)
		if err != nil {
			t.Fatal("pending observation stopped new decisions", i, err)
		}
		id, err := s.ReserveButtonPress(d)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.Enqueue(Event{Kind: "action_result", Receipt: &ActionReceipt{SessionID: "small-presses", ActionID: id, Outcome: ActionUnknown}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = s.Reload(ctx, source+"\n-- same body", s.Status().Revision); err != nil {
		t.Fatal("large custody blocked reload", err)
	}
	d, err := s.Decide(ctx, nil)
	if err != nil || d.Output["total"] != "1000" || d.Output["truncated"] != true || d.Output["count"].(float64) > maxPendingActions {
		t.Fatal(d.Output, err)
	}
	full := s.Outstanding()
	if len(full) != 1000 || full[0].ActionID != 1 || full[999].ActionID != 1000 || full[0].Action["requestId"] != strings.Repeat("r", 128) {
		t.Fatal("bounded projection erased full custody", len(full))
	}
	full[0].Action["requestId"] = "mutated reader"
	if s.Outstanding()[0].Action["requestId"] != strings.Repeat("r", 128) {
		t.Fatal("reader mutated custody")
	}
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
	if id, err := s.ReserveAction(d); err != nil || id != 301 {
		t.Fatal("historical UNKNOWNs blocked a distinct ordinary action", id, err)
	}
	if _, err = s.ReserveButtonPress(d); !errors.Is(err, ErrFenced) {
		t.Fatal("same ordinary reservation ticket replayed as a press", err)
	}
	d, err = s.Decide(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReserveButtonPress(d); err != nil {
		t.Fatal("ordinary capacity blocked button", err)
	}
	s.Close()
	if _, err = s.ReserveButtonPress(d); !errors.Is(err, ErrSessionClosed) {
		t.Fatal("explicit stop ignored", err)
	}
}

// Retained UNKNOWNs stay in pending_total for good; pending_active counts only
// the actions whose result is still coming, so quiet-ledger rules can fire in
// a long-running session.
func TestPendingActiveExcludesRetainedUnknowns(t *testing.T) {
	ctx := context.Background()
	source := `return {on_event=function()return true end,
 decide=function(f)return {total=f.pending_total,active=f.pending_active,
 action={capability="travel_to",sessionId=f.session_id,selfGuid="4",token="lease-1"}}end,
 export_state=function()return {version=1,data={}}end,import_state=function()return true end}`
	s, err := NewSession(ctx, "active", source)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var ids []uint64
	for i := 0; i < 3; i++ {
		d, err := s.Decide(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		id, err := s.ReserveButtonPress(d)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	for _, id := range ids[:2] {
		if _, err := s.Enqueue(Event{Kind: "action_result", Receipt: &ActionReceipt{SessionID: "active", ActionID: id, Outcome: ActionUnknown}}); err != nil {
			t.Fatal(err)
		}
	}
	d, err := s.Decide(ctx, nil)
	if err != nil || d.Output["total"] != "3" || d.Output["active"] != "1" {
		t.Fatal("two UNKNOWNs and one reserved", d.Output, err)
	}
	if _, err := s.Enqueue(Event{Kind: "action_result", Receipt: &ActionReceipt{SessionID: "active", ActionID: ids[2], Outcome: ActionConfirmed}}); err != nil {
		t.Fatal(err)
	}
	if d, err = s.Decide(ctx, nil); err != nil || d.Output["total"] != "2" || d.Output["active"] != "0" {
		t.Fatal("only retained UNKNOWNs remain", d.Output, err)
	}
	if _, err = s.Reload(ctx, strings.Replace(source, "active=f.pending_active", "active=f.pending_active,reloaded=true", 1), s.Status().Revision); err != nil {
		t.Fatal(err)
	}
	if d, err = s.Decide(ctx, nil); err != nil || d.Output["active"] != "0" || d.Output["reloaded"] != true {
		t.Fatal("after reload", d.Output, err)
	}
}
