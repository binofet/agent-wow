package behavior

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSessionClockDrivesLuaExpiryAcrossReload(t *testing.T) {
	const source = `local state={}
return {on_event=function(e)return true end,
 decide=function(frame)
   state.deadline=state.deadline or frame.clock.monotonicMs+500
   return {expired=frame.clock.monotonicMs>=state.deadline,deadline=state.deadline,
           clock=frame.clock,session=frame.session_id}
 end,
 export_state=function()return {version=1,data=state} end,
 import_state=function(checkpoint)state=checkpoint.data;return true end}`
	s := newTestSessionWithPolicy(t, source)
	start, elapsed := time.Now(), 100*time.Millisecond
	s.clockStart = start
	s.clockNow = func() time.Time { return start.Add(elapsed) }
	first := sessionDecide(t, s)
	clock := first.Output["clock"].(map[string]any)
	if first.Output["expired"] != false || first.Output["deadline"] != float64(600) ||
		clock["monotonicMs"] != float64(100) || clock["unixMs"] != float64(start.Add(elapsed).UnixMilli()) {
		t.Fatal("Lua did not receive the host clock", first.Output)
	}
	if _, err := s.Reload(context.Background(), source+"\n-- replacement VM", s.Status().Revision); err != nil {
		t.Fatal(err)
	}
	elapsed = 599 * time.Millisecond
	if out := sessionDecide(t, s).Output; out["expired"] != false || out["deadline"] != float64(600) {
		t.Fatal("reload reset deadline or clock origin", out)
	}
	elapsed = 600 * time.Millisecond
	if out := sessionDecide(t, s).Output; out["expired"] != true || out["session"] != "offline-session" {
		t.Fatal("Lua could not finish at its chosen deadline", out)
	}
	reading, err := s.Clock()
	if err != nil || reading.MonotonicMs != 600 || reading.UnixMs != start.Add(elapsed).UnixMilli() {
		t.Fatalf("host read differs from persistent frame: %+v %v", reading, err)
	}
}

func TestSessionClockIsHostOwnedAndStopsWithSession(t *testing.T) {
	s := newTestSessionWithPolicy(t, `return {on_event=function(e)return true end,
 decide=function(frame)return {clock=frame.clock} end,
 export_state=function()return {version=1,data={}} end,import_state=function(s)return true end}`)
	out, err := s.Decide(context.Background(), map[string]any{"clock": map[string]any{"monotonicMs": float64(-1)}})
	if err != nil {
		t.Fatal(err)
	}
	clock := out.Output["clock"].(map[string]any)
	if clock["monotonicMs"].(float64) < 0 || clock["unixMs"].(float64) <= 0 {
		t.Fatal("input replaced the host clock", out.Output)
	}
	s.Close()
	if _, err := s.Clock(); !errors.Is(err, ErrSessionClosed) {
		t.Fatal("closed session still supplied clock readings", err)
	}
}

func TestSessionEventClockRetainsIngressTimeAcrossBatchedDecisions(t *testing.T) {
	s := newTestSessionWithPolicy(t, `local clocks={}
return {on_event=function(e)clocks[#clocks+1]=e.clock or {};return true end,
decide=function(f)return {clocks=clocks,clock=f.clock}end,
export_state=function()return {version=1,data={clocks=clocks}}end,
import_state=function(c)clocks=c.data.clocks;return true end}`)
	start, elapsed := time.Now(), 100*time.Millisecond
	s.clockStart = start
	s.clockNow = func() time.Time { return start.Add(elapsed) }
	for _, at := range []time.Duration{100 * time.Millisecond, 250 * time.Millisecond} {
		elapsed = at
		if _, err := s.Enqueue(Event{Kind: "observation", Value: map[string]any{"clock": map[string]any{"monotonicMs": -1}}}); err != nil {
			t.Fatal(err)
		}
	}
	elapsed = time.Second
	out := sessionDecide(t, s).Output
	clocks := out["clocks"].([]any)
	for i, want := range []float64{100, 250} {
		if clocks[i].(map[string]any)["monotonicMs"] != want {
			t.Fatal("queued observations lost their own ingress time", out)
		}
	}
	if out["clock"].(map[string]any)["monotonicMs"] != float64(1000) {
		t.Fatal("event time replaced the current decision clock", out)
	}
}

func TestCapturedEventRetainsOriginalClockThroughBackpressure(t *testing.T) {
	s := newTestSessionWithPolicy(t, `local captured={}
return {on_event=function(e)if e.value.marker then captured=e.clock end;return true end,
decide=function(f)return {captured=captured}end,
export_state=function()return {version=1,data={captured=captured}}end,
import_state=function(c)captured=c.data.captured;return true end}`)
	start, elapsed := time.Now(), 100*time.Millisecond
	s.clockStart = start
	s.clockNow = func() time.Time { return start.Add(elapsed) }
	for range maxSessionEvents {
		if _, err := s.Enqueue(Event{Kind: "filler"}); err != nil {
			t.Fatal(err)
		}
	}
	elapsed = 250 * time.Millisecond
	event, err := s.CaptureEvent(Event{Kind: "observation", Value: map[string]any{"marker": true}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Enqueue(event); !errors.Is(err, ErrEventBackpressure) {
		t.Fatal(err)
	}
	elapsed = time.Second
	if err := s.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Enqueue(event); err != nil {
		t.Fatal(err)
	}
	elapsed = 2 * time.Second
	if got := sessionDecide(t, s).Output["captured"].(map[string]any)["monotonicMs"]; got != float64(250) {
		t.Fatal("retry redated the original observation", got)
	}
	other := newTestSession(t)
	if _, err := other.Enqueue(event); err == nil {
		t.Fatal("another session accepted the captured clock")
	}
}
