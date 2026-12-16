package modrt

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/behavior"
	"github.com/agent-wow/agent-wow/pkg/policyact"
	"github.com/agent-wow/agent-wow/pkg/policyrecord"
)

// Live DMW 2026-12-16 03:23:15 (tank guid 91): new ingress fenced the
// reservation of go_to's travel_to ("behavior writer fenced"). The proposal
// carried no actionRequestId, so Lua was never told it was not sent; go_to sat
// in waiting_for_travel_to until a restart at 03:32. Every unentered proposal
// gets its factual not_dispatched receipt.
func TestFencedReservationTellsLuaItsProposalWasNotSent(t *testing.T) {
	for _, tc := range []struct{ name, action, phase, cause string }{
		{"reservation", `{capability="travel_to",sessionId=o.sessionId,selfGuid=o.selfGuid,visitId=o.visitId,mapId=429,x=1,y=2,z=3,token="t",arrivalDistance=0.5}`,
			"reservation", "behavior writer fenced"},
		// A failed encounter-writer renewal is equally not the proposal's
		// defect: here a points step with no point input.
		{"encounter_admission", `{capability="movement_points_step",sessionId=o.sessionId,selfGuid=o.selfGuid,visitId=o.visitId}`,
			"encounter_admission", "requires current source-owned point input"},
	} {
		t.Run(tc.name, func(t *testing.T) { unenteredProposalReceipt(t, tc.action, tc.phase, tc.cause) })
	}
}

func unenteredProposalReceipt(t *testing.T, proposal, phase, cause string) {
	source := `local s={n=0,receipts={}};return {
 on_event=function(e)
  if e.kind=="encounter_observation" then s.obs=e.value end
  if e.receipt then s.receipts[#s.receipts+1]={id=e.receipt.action_id,outcome=e.receipt.outcome,payload=e.receipt.payload} end
  return true end,
 decide=function(f) s.n=s.n+1
  local o=s.obs
  local out={internalState={n=s.n,receipts=s.receipts}}
  if s.n==1 then out.action=` + proposal + ` end
  return out end,
 export_state=function()return {version=1,data=s}end,import_state=function(c)s=c.data;return true end}`
	p, root, stop := policyActRigSource(t, source, policyact.ModeShadow, 2*time.Second, policyact.Policy{Source: "nn:test", New: func(policyact.Hello) func(policyact.Obs) *policyrecord.Action {
		return func(policyact.Obs) *policyrecord.Action { return nil }
	}})
	defer stop()
	var sent int
	resolve := func(action map[string]any) (PolicyDispatch, error) {
		// New ingress between Lua's decision and the reservation fences it.
		if phase == "reservation" {
			if _, err := p.Enqueue(behavior.Event{Kind: "tick_note", Value: map[string]any{"n": 1}}); err != nil {
				t.Fatal(err)
			}
		}
		return PolicyDispatch{Module: actionsModule, Send: func(context.Context) (behavior.ActionOutcome, map[string]any) {
			sent++
			return behavior.ActionConfirmed, map[string]any{"phase": "synthetic_confirmed"}
		}}, nil
	}
	ctx := context.Background()
	for cycle := uint64(1); cycle <= 2; cycle++ {
		observed, err := p.manager.readPolicyObservation(ctx, "act", encounterObservationMethod)
		if err != nil {
			t.Fatal(err)
		}
		p.beginTick("act", 7)
		sequence, err := p.Enqueue(behavior.Event{Kind: "encounter_observation", Value: observed})
		if err != nil {
			t.Fatal(err)
		}
		text := strconv.FormatUint(sequence, 10)
		tick := context.WithValue(ctx, policyTickKey{}, &policyTick{cycle: cycle, sessionID: "act", visit: 7, observation: observed, sequences: map[string]any{"encounter": text}})
		tick = context.WithValue(tick, policyEncounterVisitKey{}, policyEncounterObservation{visit: 7, sequence: text})
		_, receipt, err := p.step(tick, map[string]any{"kind": "encounter", "observationSequence": text}, resolve, false)
		if cycle == 1 && (err == nil || receipt == nil || receipt.Outcome != behavior.ActionNotDispatched) {
			t.Fatal("unentered proposal returned no not_dispatched receipt", receipt, err)
		}
	}
	p.close()
	if sent != 0 {
		t.Fatal("fenced proposal was sent", sent)
	}
	rows, _ := rowsAndShadows(t, root)
	state := rows[len(rows)-1]["state"].(map[string]any)
	receipts, _ := state["receipts"].([]any)
	if len(receipts) != 1 {
		t.Fatalf("Lua receipts %v", receipts)
	}
	r := receipts[0].(map[string]any)
	payload, _ := r["payload"].(map[string]any)
	errText, _ := payload["error"].(string)
	if r["outcome"] != "not_dispatched" || payload["admissionPhase"] != phase ||
		payload["transport_written"] != false || !strings.Contains(errText, cause) {
		t.Fatalf("Lua was not told its proposal was not sent: %v", r)
	}
	if pending := p.vm.Status().Pending; pending != 0 {
		t.Fatal("pending after the run", pending)
	}
}
