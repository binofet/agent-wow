package modrt

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	inventoryv1 "github.com/agent-wow/agent-wow/modules/buddy-inventory/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	moddisc "github.com/agent-wow/agent-wow/pkg/modules/discovery"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func TestObservationFailureWithdrawsContextWithoutStarvingCurrentDecision(t *testing.T) {
	for _, failure := range []string{"deadline", "unavailable", "wrong_session"} {
		t.Run(failure, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			registry, err := moddisc.Load(filepath.Join("..", "..", "..", "modules"))
			if err != nil {
				t.Fatal(err)
			}
			m := New(registry, nil, nil)
			m.started, m.dir = true, "/synthetic/liveness"
			m.session.Identity = modsession.Identity{CharacterGUID: 4}
			for _, inst := range m.instances {
				inst.healthy = true
			}
			defer m.cancel()
			var fail atomic.Bool
			primary := make(chan struct{}, 1)
			conn, err := grpc.NewClient("passthrough:///liveness", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithUnaryInterceptor(func(ctx context.Context, method string, _, reply any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
				switch method {
				case inventoryv1.BuddyInventory_GetState_FullMethodName:
					if fail.Load() {
						switch failure {
						case "deadline":
							// Current combat must be read while the unrelated read
							// is still blocked, not after its timeout expires.
							select {
							case <-primary:
							case <-ctx.Done():
								return status.Error(codes.DeadlineExceeded, "primary was starved")
							}
							<-ctx.Done()
							return status.FromContextError(ctx.Err()).Err()
						case "unavailable":
							return status.Error(codes.Unavailable, "transient inventory read")
						case "wrong_session":
							mergeLivenessReply(reply, &inventoryv1.State{SessionId: "other-body", SelfGuid: 99})
							return nil
						}
					}
					mergeLivenessReply(reply, &inventoryv1.State{SessionId: "liveness", SelfGuid: 4, InventoryKnown: true})
					return nil
				case actionsv1.BuddyActions_EncounterObservation_FullMethodName:
					if fail.Load() {
						select {
						case primary <- struct{}{}:
						default:
						}
					}
					mergeLivenessReply(reply, &actionsv1.EncounterObservationResponse{SessionId: "liveness", SelfGuid: 4, VisitId: 1, HostRequested: proto.Bool(true)})
					return nil
				}
				t.Fatalf("unexpected method %s", method)
				return nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			m.instances[inventoryModule].conn, m.instances[actionsModule].conn = conn, conn
			p, err := m.StartPolicy(context.Background(), `local s={};return {
 on_event=function(e)if e.kind=="inventory_observation" then s.inventory=e.value;s.sequence=e.sequence end;return true end,
 decide=function(f)return {inventory=s.inventory,inventorySequence=s.sequence,inputSequence=f.input.observationSequences.inventory,current=f.input.observationSequence}end,
 export_state=function()return {version=1,data=s}end,import_state=function(c)s=c.data;return true end}`)
			if err != nil {
				t.Fatal(err)
			}
			defer p.close()
			feeds := []policyFeed{{phase: "inventory", method: "buddy-inventory.state"}, {phase: "encounter", method: encounterObservationMethod}}
			if err = p.stepObservation(ctx, "liveness", feeds); err != nil {
				t.Fatal(err)
			}
			fail.Store(true)
			if err = p.stepObservation(ctx, "liveness", feeds); err != nil {
				t.Fatal("optional failure stopped defense decision", err)
			}
			state, err := p.vm.State(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			out := state.LatestDecision.Output
			inv := out["inventory"].(map[string]any)
			if inv["available"] != false || inv["inventoryKnown"] != nil || inv["sessionId"] != "liveness" || inv["selfGuid"] != "4" || inv["unavailableReason"] == "" || out["inventorySequence"] != out["inputSequence"] || state.Status.Fault != "" || m.Err() != nil {
				t.Fatal("stale inventory or fatal read latch", out, state.Status, m.Err())
			}
		})
	}
}

func TestEnteredDispatchDoesNotStopFreshDecisionOrIndependentDefense(t *testing.T) {
	for _, fault := range []string{"", "ordinary", "watchdog", "parent"} {
		t.Run("decision_"+fault, func(t *testing.T) { testEnteredDispatchDefense(t, fault) })
	}
}

func testEnteredDispatchDefense(t *testing.T, fault string) {
	m := catalogManager(t, 4, "aw-4")
	p, err := m.StartPolicyWithOptions(context.Background(), `local s={};return {
 on_event=function(e)if e.kind=="injury" then s.injured=true end;return true end,
 decide=function(f)if f.input.start then return {action={capability="plan_route_leg"}} end
 if f.input.fault=="ordinary" then s.uncommitted=true;error("failed tactical substep") end
 if f.input.fault=="watchdog" or f.input.fault=="parent" then s.uncommitted=true;while true do end end
 if s.injured and #f.pending==1 then return {action={capability="heal"},original=f.pending[1]} end;return {} end,
 export_state=function()return {version=1,data=s}end,import_state=function(c)s=c.data;return true end}`, behavior.SessionOptions{ExecutionLimit: behavior.DefaultSessionExecutionLimit})
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	entered, release, finished := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	defer close(release)
	go func() {
		_, _, err := p.Step(context.Background(), map[string]any{"start": true}, func(map[string]any) (PolicyDispatch, error) {
			return PolicyDispatch{Module: "route-fixture", Send: func(context.Context) (behavior.ActionOutcome, map[string]any) {
				close(entered)
				<-release
				return behavior.ActionUnknown, map[string]any{"capability": "plan_route_leg"}
			}}, nil
		})
		finished <- err
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("original dispatch never entered")
	}
	if _, err = p.Enqueue(behavior.Event{Kind: "injury"}); err != nil {
		t.Fatal(err)
	}
	if fault != "" {
		ctx := context.Background()
		if fault == "parent" {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, time.Millisecond)
			defer cancel()
		}
		if _, _, err = p.Step(ctx, map[string]any{"fault": fault}, nil); err == nil {
			t.Fatal("fixture didn't fault", fault)
		}
	}
	writes := 0
	out, receipt, err := p.Step(context.Background(), nil, func(a map[string]any) (PolicyDispatch, error) {
		return PolicyDispatch{Module: actionsModule, Send: func(context.Context) (behavior.ActionOutcome, map[string]any) {
			writes++
			return behavior.ActionConfirmed, map[string]any{"capability": a["capability"]}
		}}, nil
	})
	if err != nil || receipt == nil || receipt.Outcome != behavior.ActionConfirmed || writes != 1 || out["original"].(map[string]any)["outcome"] != "reserved" {
		t.Fatal("entered unrelated call starved defense", out, receipt, err, writes)
	}
	if p.vm.Status().Pending != 2 {
		t.Fatal("original entered action was discarded", p.vm.Status())
	}
	if fault != "" {
		state, err := p.vm.State(context.Background())
		if err != nil || state.Status.Fault != "" || state.Status.Epoch != 2 || state.Checkpoint["data"].(map[string]any)["uncommitted"] != nil || state.Status.LastExecutionFault == nil {
			t.Fatal("failed transaction was not rolled back", state, err)
		}
	}
	// Defer releases the original call before close waits for it.
	_ = finished
}

func TestAsyncCompletionBackpressureKeepsUnknownWithoutResending(t *testing.T) {
	m := catalogManager(t, 4, "aw-4")
	p, err := m.StartPolicy(context.Background(), `local s={results=0};return {
 on_event=function(e)if e.receipt then s.results=s.results+1 end;return true end,
 decide=function(f)if f.input.start then return {action={capability="plan_route_leg"}} end;return {results=s.results,pending=f.pending}end,
 export_state=function()return {version=1,data=s}end,import_state=function(c)s=c.data;return true end}`)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	entered, release := make(chan struct{}), make(chan struct{})
	writes := 0
	if _, _, err = p.step(context.Background(), map[string]any{"start": true}, func(map[string]any) (PolicyDispatch, error) {
		return PolicyDispatch{Module: "fixture", Send: func(context.Context) (behavior.ActionOutcome, map[string]any) {
			writes++
			close(entered)
			<-release
			return behavior.ActionUnknown, map[string]any{"capability": "plan_route_leg"}
		}}, nil
	}, true); err != nil {
		t.Fatal(err)
	}
	<-entered
	for i := 0; i < 256; i++ {
		if _, err = p.Enqueue(behavior.Event{Kind: "buffered"}); err != nil {
			t.Fatal(err)
		}
	}
	p.advance.Lock()
	done := p.dispatchDone
	p.advance.Unlock()
	close(release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("completion was not retained")
	}
	out, receipt, err := p.Step(context.Background(), nil, nil)
	if err != nil || receipt != nil || writes != 1 || out["results"] != float64(1) || p.vm.Status().Pending != 1 || len(p.completedReceipts) != 0 {
		t.Fatal("lost/repeated entered transport", out, receipt, err, writes, p.vm.Status())
	}
	row := out["pending"].([]any)[0].(map[string]any)
	if row["action_id"] != "1" || row["outcome"] != "unknown" || row["action"].(map[string]any)["capability"] != "plan_route_leg" {
		t.Fatal("original UNKNOWN custody changed", row)
	}
}

func mergeLivenessReply(reply any, value proto.Message) {
	raw, err := proto.Marshal(value)
	if err != nil {
		panic(err)
	}
	if err = proto.Unmarshal(raw, reply.(proto.Message)); err != nil {
		panic(err)
	}
}

func TestCloseConsumesRetainedCompletionWithoutAnotherDecision(t *testing.T) {
	m := catalogManager(t, 4, "aw-4")
	p, err := m.StartPolicy(context.Background(), `return {
 on_event=function()return true end,decide=function()return {action={capability="cast_spell"}}end,
 export_state=function()return {version=1,data={}}end,import_state=function()return true end}`)
	if err != nil {
		t.Fatal(err)
	}
	release, entered := make(chan struct{}), make(chan struct{})
	if _, _, err = p.step(context.Background(), nil, func(map[string]any) (PolicyDispatch, error) {
		return PolicyDispatch{Module: "fixture", Send: func(context.Context) (behavior.ActionOutcome, map[string]any) {
			close(entered)
			<-release
			return behavior.ActionConfirmed, nil
		}}, nil
	}, true); err != nil {
		t.Fatal(err)
	}
	<-entered
	for i := 0; i < 256; i++ {
		if _, err = p.Enqueue(behavior.Event{Kind: "buffered"}); err != nil {
			t.Fatal(err)
		}
	}
	p.advance.Lock()
	done := p.dispatchDone
	p.advance.Unlock()
	close(release)
	<-done
	if len(p.completedReceipts) != 1 {
		t.Fatal("fixture did not retain completion")
	}
	p.close()
	_, pending := p.vm.Inspect()
	if len(pending) != 0 || len(p.completedReceipts) != 0 || !p.vm.Status().Closed {
		t.Fatal("close lost the known completion", pending, p.completedReceipts)
	}
}

func TestFaultedCloseRetainsEveryUnconsumedCompletion(t *testing.T) {
	m := catalogManager(t, 4, "aw-4")
	p, err := m.StartPolicy(context.Background(), `return {
 on_event=function(e)if e.kind=="poison"then error("event fault")end;return true end,
 decide=function()return {action={capability="cast_spell"}}end,
 export_state=function()return {version=1,data={}}end,import_state=function()return true end}`)
	if err != nil {
		t.Fatal(err)
	}
	release, entered := make(chan struct{}), make(chan struct{}, 2)
	for i := 0; i < 2; i++ {
		if _, _, err = p.step(context.Background(), nil, func(map[string]any) (PolicyDispatch, error) {
			return PolicyDispatch{Module: "fixture", Send: func(context.Context) (behavior.ActionOutcome, map[string]any) {
				entered <- struct{}{}
				<-release
				return behavior.ActionConfirmed, map[string]any{"factual": "result"}
			}}, nil
		}, true); err != nil {
			t.Fatal(err)
		}
	}
	<-entered
	<-entered
	if _, err = p.Enqueue(behavior.Event{Kind: "poison"}); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < 256; i++ {
		if _, err = p.Enqueue(behavior.Event{Kind: "buffered"}); err != nil {
			t.Fatal(err)
		}
	}
	p.advance.Lock()
	done := p.dispatchDone
	p.advance.Unlock()
	close(release)
	<-done
	p.close()
	rows := p.retainedCompletionSnapshot()
	if len(rows) != 2 || rows[0].ActionID == rows[1].ActionID || rows[0].Outcome != behavior.ActionConfirmed || rows[1].Outcome != behavior.ActionConfirmed {
		t.Fatal("faulted close discarded a known result", rows)
	}
	rows[0].Payload["factual"] = "mutated reader"
	if p.retainedCompletionSnapshot()[0].Payload["factual"] != "result" {
		t.Fatal("mutable result publication")
	}
}
