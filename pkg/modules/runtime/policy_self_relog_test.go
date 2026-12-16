package modrt

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// SelfRelogTestPolicy counts decisions in its checkpoint, proposes a relog
// when told to, and keeps the last self_relog event it received.
const selfRelogTestPolicy = `local count, relog, want = 0, nil, nil
return {
 on_event=function(e)
  if e.kind=="self_relog" then relog=e.value end
  if e.kind=="want_relog" then want=e.value.reason end
  return true end,
 decide=function(frame)
  count = count + 1
  if want then local reason = want; want = nil
   return {count=count, action={capability="self_relog", sessionId=frame.session_id, selfGuid=frame.input.selfGuid, reason=reason}} end
  return {count=count, relog=relog}
 end,
 export_state=function() return {version=1, data={count=count}} end,
 import_state=function(s) if s.version ~= 1 or type(s.data) ~= "table" then return false end count = s.data.count return true end}`

func TestSelfRelogCapabilityAdmitsThroughTheHostHandler(t *testing.T) {
	ctx := context.Background()
	m := catalogManager(t, 4, "aw-4")
	host, err := m.StartPolicy(ctx, selfRelogTestPolicy)
	if err != nil {
		t.Fatal(err)
	}
	defer host.close()
	ask := func(reason string) (*behavior.ActionReceipt, error) {
		t.Helper()
		if _, err := host.Enqueue(behavior.Event{Kind: "want_relog", Value: map[string]any{"reason": reason}}); err != nil {
			t.Fatal(err)
		}
		_, receipt, err := host.Step(ctx, map[string]any{"selfGuid": "4"}, nil)
		return receipt, err
	}

	// Without a host that owns the connection, the request is refused, not dropped.
	if _, err := ask("stuck"); err == nil || !strings.Contains(err.Error(), "self relog is not available") {
		t.Fatal("self relog without a handler was not refused:", err)
	}
	if body, _ := m.InvokeJSON(ctx, "session.describe", json.RawMessage(`{}`)); strings.Contains(string(body), "selfRelogSupported") ||
		strings.Contains(string(body), `"session.relog"`) || strings.Contains(string(body), `"session.relog_status"`) {
		t.Fatal("describe advertised self relog without a relog-capable host")
	}

	var mu sync.Mutex
	var requests []SelfRelogRequest
	inFlight := false
	m.SetSelfRelogHandler(func(request SelfRelogRequest) SelfRelogAdmission {
		mu.Lock()
		defer mu.Unlock()
		requests = append(requests, request)
		if inFlight {
			return SelfRelogAdmission{RelogID: "relog-1", Status: SelfRelogInProgress}
		}
		inFlight = true
		return SelfRelogAdmission{RelogID: "relog-1", Status: SelfRelogRequested}
	})
	body, _ := m.InvokeJSON(ctx, "session.describe", json.RawMessage(`{}`))
	var described SessionCatalog
	if err := json.Unmarshal(body, &described); err != nil || !described.SelfRelogSupported {
		t.Fatal("describe does not reflect self relog", string(body), err)
	}
	effects := map[string]string{}
	for _, method := range described.HostMethods {
		effects[method.Name] = method.Effect
	}
	if effects["session.relog"] != "mutation" || effects["session.relog_status"] != "read" {
		t.Fatal("relog host methods not described", effects)
	}
	receipt, err := ask("route refused three times")
	if err != nil || receipt == nil {
		t.Fatal(receipt, err)
	}
	if receipt.Outcome != behavior.ActionSettledUnverified || receipt.Payload["phase"] != SelfRelogRequested ||
		receipt.Payload["relogId"] != "relog-1" || receipt.Payload["capability"] != "self_relog" {
		t.Fatalf("admission receipt: %+v", receipt)
	}
	if len(requests) != 1 || requests[0].Reason != "route refused three times" || requests[0].SessionID != "aw-4" ||
		requests[0].CharacterGUID != "4" || requests[0].ActionID == "" {
		t.Fatalf("handler request: %+v", requests)
	}
	// A second press while one runs is answered, never queued or dropped.
	receipt, err = ask("again")
	if err != nil || receipt.Outcome != behavior.ActionNotDispatched || receipt.Payload["phase"] != SelfRelogInProgress || receipt.Payload["relogId"] != "relog-1" {
		t.Fatalf("concurrent relog: %+v %v", receipt, err)
	}
	if len(requests) != 2 || requests[1].ActionID == requests[0].ActionID {
		t.Fatal("each press is its own request", requests)
	}
	// A blank reason or a foreign body is refused before the handler.
	if _, err := ask(" "); err == nil {
		t.Fatal("blank reason admitted")
	}
	if _, err := host.Enqueue(behavior.Event{Kind: "want_relog", Value: map[string]any{"reason": "x"}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := host.Step(ctx, map[string]any{"selfGuid": "5"}, nil); err == nil {
		t.Fatal("foreign body admitted")
	}
	if len(requests) != 2 {
		t.Fatal("refused proposals reached the handler", requests)
	}
}

func TestCapturedPolicyRestoresIntoANewSessionWithItsStartEvent(t *testing.T) {
	ctx := context.Background()
	old := catalogManager(t, 4, "aw-old")
	host, err := old.StartPolicyWithOptions(ctx, selfRelogTestPolicy, behavior.SessionOptions{ValueBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if _, _, err := host.Step(ctx, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	capture, ok, err := old.CapturePolicy(ctx)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if len(capture.Outstanding) != 0 {
		t.Fatal("unexpected ledger", capture.Outstanding)
	}
	if capture.Source != selfRelogTestPolicy || capture.SessionID != "aw-old" || capture.Options.ValueBytes != 1<<20 || capture.Options.Restore != nil {
		t.Fatalf("capture: %+v", capture)
	}
	host.close()

	next := catalogManager(t, 4, "aw-new")
	next.SetPolicyStartEvent(SelfRelogEventKind, map[string]any{"relogId": "relog-7", "outcome": "completed"})
	options := capture.Options
	options.Restore = &behavior.SessionRestore{Checkpoint: capture.Checkpoint, FromSessionID: capture.SessionID}
	restored, err := next.StartPolicyWithOptions(ctx, capture.Source, options)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.close()
	out, _, err := restored.Step(ctx, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	relog, _ := out["relog"].(map[string]any)
	if out["count"] != float64(4) || relog["relogId"] != "relog-7" || relog["outcome"] != "completed" {
		t.Fatalf("restored policy did not continue from its checkpoint with the relog event first: %v", out)
	}
	if restored.vm.Options().Restore != nil {
		t.Fatal("restore leaked into reload options")
	}
	if _, ok, err := catalogManager(t, 4, "aw-none").CapturePolicy(ctx); ok || err != nil {
		t.Fatal("policy-less capture", ok, err)
	}

	// A checkpoint the policy refuses is a typed error, so the host can start fresh.
	refused := catalogManager(t, 4, "aw-refused")
	options.Restore = &behavior.SessionRestore{Checkpoint: map[string]any{"version": 2, "data": map[string]any{}}}
	if _, err := refused.StartPolicyWithOptions(ctx, capture.Source, options); !errors.Is(err, behavior.ErrRestoreRefused) {
		t.Fatal("refused checkpoint:", err)
	}
	if err := refused.EnqueuePolicyEvent(SelfRelogEventKind, nil); err == nil {
		t.Fatal("event to a policy-less manager reported delivered")
	}
}
