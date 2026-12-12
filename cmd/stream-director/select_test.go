package main

import (
	"fmt"
	"testing"
	"time"
)

type fleet struct {
	t       *testing.T
	now     time.Time
	set     Settings
	streams []*Stream
}

func newFleet(t *testing.T, count int) *fleet {
	f := &fleet{t: t, now: time.Unix(1_800_000_000, 0), set: DefaultSettings()}
	for index := 0; index < count; index++ {
		f.streams = append(f.streams, &Stream{Name: fmt.Sprintf("A%02d", index), Live: true, Mode: ModeAuto})
	}
	return f
}

// tick advances time, applies raw scores by name (others keep their raw score)
// and returns the decisions.
func (f *fleet) tick(step time.Duration, scores map[string]float64) []Action {
	f.now = f.now.Add(step)
	for _, s := range f.streams {
		raw := s.Raw
		if value, ok := scores[s.Name]; ok {
			raw = value
		}
		s.Observe(f.now, step, raw, fmt.Sprintf("score %.0f", raw), f.set)
	}
	return Decide(f.now, f.streams, f.set)
}

func (f *fleet) recording() map[string]bool {
	result := map[string]bool{}
	for _, s := range f.streams {
		if s.Recording {
			result[s.Name] = true
		}
	}
	return result
}

func (f *fleet) get(name string) *Stream {
	for _, s := range f.streams {
		if s.Name == name {
			return s
		}
	}
	f.t.Fatalf("no stream %s", name)
	return nil
}

func TestBaselineAlwaysRecordsAndIdleFleetDoesNotFlap(t *testing.T) {
	f := newFleet(t, 30)
	first := f.tick(2*time.Second, nil)
	if len(first) != 5 || len(f.recording()) != 5 {
		t.Fatalf("an idle fleet must record exactly the baseline, got %v", first)
	}
	for tick := 0; tick < 600; tick++ {
		// Small noise below the swap margin must not move the set.
		noise := map[string]float64{f.streams[tick%30].Name: float64(tick % 10)}
		if actions := f.tick(2*time.Second, noise); len(actions) != 0 {
			t.Fatalf("tick %d: idle fleet changed its recordings: %v", tick, actions)
		}
	}
}

func TestExtrasStartAtThresholdWithCapAndStopAfterLinger(t *testing.T) {
	f := newFleet(t, 30)
	f.tick(2*time.Second, nil)
	hot := map[string]float64{}
	for index := 10; index < 18; index++ { // eight fights at once
		hot[fmt.Sprintf("A%02d", index)] = 60 + float64(index)
	}
	f.tick(2*time.Second, hot)
	if got := len(f.recording()); got != 10 {
		t.Fatalf("baseline 5 plus at most 5 extras, got %d", got)
	}
	// The five strongest of the eight got the extra slots.
	for index := 13; index < 18; index++ {
		if !f.recording()[fmt.Sprintf("A%02d", index)] {
			t.Fatalf("A%02d outscored the others and should record: %v", index, f.recording())
		}
	}
	// The fights end. Scores decay, then linger, and only then do clips stop;
	// the director returns to exactly the baseline.
	cold := map[string]float64{}
	for name := range hot {
		cold[name] = 0
	}
	stops := 0
	for tick := 0; tick < 60; tick++ {
		for _, action := range f.tick(2*time.Second, cold) {
			if action.Start {
				t.Fatalf("nothing should start while the fleet cools: %+v", action)
			}
			stops++
			if elapsed := f.now.Sub(f.get(action.Name).RecSince); elapsed < seconds(f.set.MinClipSeconds) {
				t.Fatalf("%s stopped after %s, before the minimum clip length", action.Name, elapsed)
			}
		}
	}
	if stops != 5 || len(f.recording()) != 5 {
		t.Fatalf("expected the five extras to stop and the baseline to remain, stops=%d recording=%d", stops, len(f.recording()))
	}
}

func TestScoreDipInsideAFightDoesNotEndTheClip(t *testing.T) {
	f := newFleet(t, 12)
	f.tick(2*time.Second, nil)
	f.tick(2*time.Second, map[string]float64{"A09": 80})
	if !f.recording()["A09"] {
		t.Fatal("A09 should start an extra clip")
	}
	// Alternate between a fight and nothing every tick for two minutes.
	for tick := 0; tick < 60; tick++ {
		score := 80.0
		if tick%2 == 1 {
			score = 0
		}
		for _, action := range f.tick(2*time.Second, map[string]float64{"A09": score}) {
			t.Fatalf("flapping score changed recordings at tick %d: %+v", tick, action)
		}
	}
}

func TestMinimumClipLengthHoldsEvenWhenScoreCollapses(t *testing.T) {
	f := newFleet(t, 12)
	f.set.DecayPerSecond, f.set.LingerSeconds = 1000, 0 // no smoothing: only the minimum protects it
	f.tick(2*time.Second, nil)
	f.tick(2*time.Second, map[string]float64{"A09": 80})
	started := f.now
	for {
		actions := f.tick(2*time.Second, map[string]float64{"A09": 0})
		if len(actions) == 0 {
			continue
		}
		if actions[0].Name != "A09" || actions[0].Start || actions[0].Reason != "score_dropped" {
			t.Fatalf("unexpected action %+v", actions[0])
		}
		if clip := f.now.Sub(started); clip < seconds(f.set.MinClipSeconds) {
			t.Fatalf("clip was only %s", clip)
		}
		return
	}
}

func TestBaselineSwapNeedsMarginAndReplacesTheWeakest(t *testing.T) {
	f := newFleet(t, 8)
	f.tick(2*time.Second, map[string]float64{"A00": 20, "A01": 20, "A02": 20, "A03": 20, "A04": 5})
	for range 30 { // past the minimum clip length
		f.tick(2*time.Second, nil)
	}
	if actions := f.tick(2*time.Second, map[string]float64{"A07": 15}); len(actions) != 0 {
		t.Fatalf("a lead of 10 is below the swap margin: %v", actions)
	}
	actions := f.tick(2*time.Second, map[string]float64{"A07": 25})
	if len(actions) != 2 || actions[0].Name != "A04" || actions[0].Reason != "replaced_by A07" ||
		!actions[1].Start || actions[1].Name != "A07" || actions[1].Trigger != "baseline: score 25" {
		t.Fatalf("A07 should replace the weakest baseline stream: %+v", actions)
	}
	if len(f.recording()) != 5 {
		t.Fatalf("a swap keeps the count, got %d", len(f.recording()))
	}
}

func TestAtTheCapAStrongerFightDisplacesTheWeakestClip(t *testing.T) {
	f := newFleet(t, 20)
	hot := map[string]float64{}
	for index := 0; index < 10; index++ {
		hot[fmt.Sprintf("A%02d", index)] = 60 + float64(index)
	}
	f.tick(2*time.Second, hot)
	for range 20 {
		f.tick(2*time.Second, nil)
	}
	if actions := f.tick(2*time.Second, map[string]float64{"A15": 70}); len(actions) != 0 {
		t.Fatalf("70 does not lead the weakest clip (60) by the margin: %v", actions)
	}
	actions := f.tick(2*time.Second, map[string]float64{"A15": 150})
	if len(actions) != 2 || actions[0].Name != "A00" || !actions[1].Start || actions[1].Name != "A15" {
		t.Fatalf("a flag carrier must displace the weakest clip at the cap: %+v", actions)
	}
	if len(f.recording()) != 10 {
		t.Fatalf("the cap holds, got %d", len(f.recording()))
	}
}

func TestPinsHoldsAndManualStartsOverrideScore(t *testing.T) {
	f := newFleet(t, 12)
	f.tick(2*time.Second, nil)

	pinned := f.get("A11")
	pinned.Mode = ModePinned
	actions := f.tick(2*time.Second, nil)
	if len(actions) != 1 || !actions[0].Start || actions[0].Trigger != "pinned" {
		t.Fatalf("a pinned stream starts at once: %+v", actions)
	}
	for range 100 {
		for _, action := range f.tick(2*time.Second, nil) {
			if action.Name == "A11" {
				t.Fatalf("a pinned stream never stops by score: %+v", action)
			}
		}
	}

	// A manual stop of a top scorer is respected for the hold period.
	f.tick(2*time.Second, map[string]float64{"A05": 90})
	held := f.get("A05")
	if !held.Recording {
		t.Fatal("A05 should be recording")
	}
	held.Recording, held.HoldUntil = false, f.now.Add(seconds(f.set.HoldSeconds))
	for f.now.Before(held.HoldUntil.Add(-2 * time.Second)) {
		f.tick(2*time.Second, nil)
		if held.Recording {
			t.Fatal("the director restarted a stream inside its manual hold")
		}
	}
	f.tick(4*time.Second, nil)
	if !held.Recording {
		t.Fatal("after the hold a hot stream records again")
	}

	// A manual start of a boring stream is kept for ManualSeconds.
	manual := f.get("A08")
	manual.Recording, manual.RecSince, manual.Trigger = true, f.now, "manual"
	manual.ManualUntil = f.now.Add(seconds(f.set.ManualSeconds))
	for f.now.Before(manual.ManualUntil.Add(-2 * time.Second)) {
		f.tick(2*time.Second, nil)
		if !manual.Recording {
			t.Fatal("a manual recording stopped early")
		}
	}
}

func TestLostLiveViewStopsAndIsNotChosen(t *testing.T) {
	f := newFleet(t, 7)
	f.tick(2*time.Second, map[string]float64{"A06": 90})
	lost := f.get("A06")
	// A stall: the clip stays open and nothing is started in its place.
	lost.Live = false
	for range 20 {
		if actions := f.tick(2*time.Second, nil); len(actions) != 0 || !lost.Recording {
			t.Fatalf("a stalled stream keeps its clip: %+v", actions)
		}
	}
	lost.Lost = true
	actions := f.tick(2*time.Second, nil)
	if len(actions) == 0 || actions[0].Name != "A06" || actions[0].Reason != "stream_lost" {
		t.Fatalf("a stream whose live view is gone stops: %+v", actions)
	}
	for range 20 {
		f.tick(2*time.Second, nil)
		if lost.Recording {
			t.Fatal("a stream without a live view was started")
		}
	}
	// With fewer live streams than the baseline, everything live records.
	for _, s := range f.streams[:4] {
		s.Live, s.Lost = false, true
	}
	f.tick(2*time.Second, nil)
	if got := f.recording(); len(got) != 2 || !got["A04"] || !got["A05"] {
		t.Fatalf("only the two live streams can record: %v", got)
	}
}

func TestSettingsAreValidated(t *testing.T) {
	for name, change := range map[string]func(*Settings){
		"stop above start": func(s *Settings) { s.StopScore = s.StartScore + 1 },
		"negative count":   func(s *Settings) { s.Extra = -1 },
		"negative time":    func(s *Settings) { s.MinClipSeconds = -1 },
		"busy poll":        func(s *Settings) { s.PollSeconds = 0 },
	} {
		settings := DefaultSettings()
		change(&settings)
		if settings.validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
