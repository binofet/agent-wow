package modrt

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// The owner command arrives after reservation and before the admission
// receipt. No further Decide on the old session can be assumed.
func TestRelogHandoffCommitsOwnerInput(t *testing.T) {
	for _, task := range []string{"cancel_plan", "wait_here"} {
		t.Run(task, func(t *testing.T) {
			ctx := context.Background()
			m := catalogManager(t, 4, "aw-old")
			const src = `local count,last = 0,nil
return {
 on_event=function(e) if e.kind=="command" then last=e.value.task end return true end,
 decide=function(frame)
  count=count+1
  if count==1 then return {action={capability="self_relog",sessionId=frame.session_id,selfGuid="4",reason="stalled"}} end
  return {}
 end,
 export_state=function() return {version=1,data={count=count,last=last}} end,
 import_state=function(s) count,last=s.data.count,s.data.last return true end}`
			p, err := m.StartPolicy(ctx, src)
			if err != nil {
				t.Fatal(err)
			}
			defer p.close()
			send := func() error {
				ack, err := m.InvokeJSON(ctx, "session.send_event", json.RawMessage(`{"sessionId":"aw-old","characterGuid":"4","kind":"command","value":{"task":"`+task+`","id":"clear-old"}}`))
				if err == nil && !strings.Contains(string(ack), `"status":"queued"`) {
					t.Fatal("missing input acknowledgement", string(ack))
				}
				return err
			}
			var resume func()
			m.SetSelfRelogHandler(func(req SelfRelogRequest) SelfRelogAdmission {
				if req.ActionID == "" {
					t.Fatal("missing reservation")
				}
				if err := send(); err != nil {
					t.Fatal(err)
				}
				capture, release, err := m.BeginPolicyRelog(ctx)
				resume = release
				if err != nil || resume == nil {
					t.Fatal("capture", err)
				}
				data := capture.Checkpoint["data"].(map[string]any)
				if data["last"] != task || data["count"] != float64(1) {
					t.Fatal("accepted command was not committed at handoff", data)
				}
				if len(capture.Outstanding) != 1 || capture.Outstanding[0].Outcome != behavior.ActionReserved {
					t.Fatal("missing reservation", capture.Outstanding)
				}
				return SelfRelogAdmission{RelogID: "r1", Status: SelfRelogRequested}
			})
			_, r, err := p.Step(ctx, nil, nil)
			if err != nil || r == nil || r.Outcome != behavior.ActionSettledUnverified {
				t.Fatal("lost admitted receipt", r, err)
			}
			if err := send(); err == nil {
				t.Fatal("accepted input on outgoing session")
			}
			if _, _, err := p.Step(ctx, nil, nil); !errors.Is(err, behavior.ErrFenced) {
				t.Fatal("new decision after handoff", err)
			}
			if _, err := p.Reload(ctx, src, p.vm.Status().Revision); !errors.Is(err, behavior.ErrFenced) {
				t.Fatal("source changed after handoff", err)
			}
			if _, release, err := m.BeginPolicyRelog(ctx); !errors.Is(err, behavior.ErrFenced) || release != nil {
				t.Fatal("overlapping capture", err)
			}
			// A refused logout returns to this policy with the same ledger.
			resume()
			if err := send(); err != nil {
				t.Fatal("owner input still closed after abort", err)
			}
			if _, _, err := p.Step(ctx, nil, nil); err != nil || p.vm.Status().Pending != 0 {
				t.Fatal("admission receipt lost across failed logout", err)
			}
			_, release, err := m.BeginPolicyRelog(ctx)
			if err != nil || release == nil {
				t.Fatal(err)
			}
			resume()
			if err := send(); err == nil {
				t.Fatal("old cleanup opened a later handoff")
			}
			release()
		})
	}
}

func TestFailedRelogCaptureReopensInput(t *testing.T) {
	ctx := context.Background()
	m := catalogManager(t, 4, "aw-old")
	if _, resume, err := m.BeginPolicyRelog(ctx); err != nil || resume != nil {
		t.Fatal("capture without policy", err)
	}
	p, err := m.StartPolicy(ctx, selfRelogTestPolicy)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, resume, err := m.BeginPolicyRelog(cancelled); !errors.Is(err, context.Canceled) || resume != nil {
		t.Fatal("capture not canceled", err)
	}
	if err := m.EnqueuePolicyEvent("command", map[string]any{"task": "cancel_plan"}); err != nil {
		t.Fatal("input still closed", err)
	}
	if _, _, err := p.Step(ctx, nil, nil); err != nil {
		t.Fatal(err)
	}
}
