package modrt

import (
	"context"
	"errors"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"testing"
	"time"
)

func TestObservationDriverBackpressureDoesNotRedateCapturedPose(t *testing.T) {
	ctx := context.Background()
	m := New(packagedPolicySpellRegistry(t), nil, nil)
	t.Cleanup(m.cancel)
	vm, err := behavior.NewSession(ctx, "capture-backpressure", `local seen={};return {
 on_event=function(e)if e.value.marker then seen=e.clock end;return true end,
 decide=function()return {seen=seen}end,export_state=function()return {version=1,data={seen=seen}}end,
 import_state=function(c)seen=c.data.seen;return true end}`)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(vm.Close)
	host := &SessionPolicy{vm: vm, manager: m}
	captured, err := vm.CaptureEvent(behavior.Event{Kind: "encounter_observation", Value: map[string]any{"marker": true}})
	if err != nil {
		t.Fatal(err)
	}
	bound, err := vm.Clock()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; ; i++ {
		_, err = vm.Enqueue(behavior.Event{Kind: "filler"})
		if errors.Is(err, behavior.ErrEventBackpressure) {
			break
		}
		if err != nil || i > 1024 {
			t.Fatal("fixture queue", err)
		}
	}
	time.Sleep(3 * time.Millisecond) // separate capture from retry, not a gameplay timeout
	if _, err = host.enqueueCapturedObservation(ctx, captured); err != nil {
		t.Fatal(err)
	}
	out, err := vm.Decide(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	seen := out.Output["seen"].(map[string]any)["monotonicMs"].(float64)
	if seen > float64(bound.MonotonicMs) {
		t.Fatal("backpressure redated source pose", seen, bound)
	}
}
