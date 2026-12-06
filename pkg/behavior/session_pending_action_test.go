package behavior

import (
	"context"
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
