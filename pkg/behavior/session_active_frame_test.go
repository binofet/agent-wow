package behavior

import (
	"context"
	"testing"
)

func TestActiveReservationCannotBeBuriedByHistoricalUnknownProjection(t *testing.T) {
	ctx := context.Background()
	sid := "active-frame"
	source := `return {on_event=function()return true end,decide=function(f)return {action=f.input.action,pending=f.pending}end,export_state=function()return{version=1,data={}}end,import_state=function()return true end}`
	s, err := NewSession(ctx, sid, source)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	press := func(cap string) Decision {
		d, e := s.Decide(ctx, map[string]any{"action": map[string]any{"capability": cap, "sessionId": sid, "selfGuid": "4", "visitId": "1", "targetGuid": "42", "spellId": 7386}})
		if e != nil {
			t.Fatal(e)
		}
		return d
	}
	active, err := s.ReserveAction(press("approach_target"))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 270; i++ {
		id, e := s.ReserveAction(press("cast_spell"))
		if e != nil {
			t.Fatal(i, e)
		}
		_, e = s.Enqueue(Event{Kind: "action_result", Receipt: &ActionReceipt{SessionID: sid, ActionID: id, Outcome: ActionUnknown}})
		if e != nil {
			t.Fatal(e)
		}
		if e = s.Drain(ctx); e != nil {
			t.Fatal(e)
		}
	}
	for _, reload := range []bool{false, true} {
		if reload {
			if _, e := s.Reload(ctx, source, s.Status().Revision); e != nil {
				t.Fatal(e)
			}
		}
		d, e := s.Decide(ctx, nil)
		if e != nil {
			t.Fatal(e)
		}
		rows := d.Output["pending"].([]any)
		found := false
		for _, x := range rows {
			r := x.(map[string]any)
			if r["action_id"] == "1" && r["outcome"] == "reserved" {
				found = true
			}
		}
		if !found {
			t.Fatalf("real active reservation%d buried outside%d-row frame beside historicalUNKNOWNs; reload=%v ledger=%d", active, len(rows), reload, len(s.Outstanding()))
		}
	}
}
