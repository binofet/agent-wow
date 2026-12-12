package main

import (
	"fmt"
	"sort"
	"time"
)

// Settings bound how many streams are written to disk and how eagerly the set
// changes. They come from the rules file, so tuning needs no rebuild.
type Settings struct {
	Baseline        int     // streams recorded at all times
	Extra           int     // more that come and go with score
	StartScore      float64 // an idle stream starts an extra clip at or above this
	StopScore       float64 // a clip is "hot" at or above this
	SwapMargin      float64 // a challenger must beat a recorded stream by this much to replace it
	LingerSeconds   float64 // a clip continues this long after it was last hot
	MinClipSeconds  float64 // no automatic stop before this
	MaxClipSeconds  float64 // a long clip is cut into files of this length; 0 never cuts
	PrerollSeconds  float64 // a clip starts this far before its trigger, from the live buffer
	ManualSeconds   float64 // a manual start is kept at least this long
	HoldSeconds     float64 // a manual stop keeps the director away this long
	DecayPerSecond  float64 // a score falls at most this fast, so a peak outlives its tick
	PollSeconds     float64 // how often agents are observed and scored
	LiveGoneSeconds float64 // a stream with no new segment for this long is not live: no clip starts on it
	LostSeconds     float64 // an open clip waits this long for a stalled stream before it is closed
}

func DefaultSettings() Settings {
	return Settings{Baseline: 5, Extra: 5, StartScore: 50, StopScore: 30, SwapMargin: 15,
		LingerSeconds: 20, MinClipSeconds: 30, MaxClipSeconds: 600, PrerollSeconds: 12,
		ManualSeconds: 60, HoldSeconds: 120, DecayPerSecond: 2, PollSeconds: 2, LiveGoneSeconds: 10, LostSeconds: 60}
}

func (s Settings) validate() error {
	if s.Baseline < 0 || s.Extra < 0 || s.Baseline+s.Extra > 64 {
		return fmt.Errorf("baseline and extra must be non-negative and total at most 64")
	}
	if s.StopScore > s.StartScore {
		return fmt.Errorf("stopScore must not exceed startScore")
	}
	for name, value := range map[string]float64{"swapMargin": s.SwapMargin, "lingerSeconds": s.LingerSeconds,
		"minClipSeconds": s.MinClipSeconds, "maxClipSeconds": s.MaxClipSeconds, "prerollSeconds": s.PrerollSeconds,
		"manualSeconds": s.ManualSeconds, "holdSeconds": s.HoldSeconds, "decayPerSecond": s.DecayPerSecond} {
		if value < 0 {
			return fmt.Errorf("%s must not be negative", name)
		}
	}
	if s.PollSeconds < 0.2 || s.LiveGoneSeconds < 1 || s.LostSeconds < s.LiveGoneSeconds {
		return fmt.Errorf("pollSeconds must be at least 0.2, liveGoneSeconds at least 1 and lostSeconds no shorter")
	}
	return nil
}

// Mode is the operator's standing wish for one stream.
type Mode string

const (
	ModeAuto   Mode = "auto"   // the director decides
	ModePinned Mode = "pinned" // record until unpinned
)

// Stream is what the selection knows about one agent's view.
type Stream struct {
	Name      string
	Live      bool    // the live buffer is receiving segments
	Lost      bool    // no segment for LostSeconds: the view is gone, not merely stalled
	Score     float64 // decayed score
	Raw       float64 // score from the latest observation
	Reason    string  // why the decayed score is what it is: the reason of its peak
	RawReason string  // why, for the latest observation

	Mode        Mode
	HoldUntil   time.Time // a manual stop: no automatic start before this
	ManualUntil time.Time // a manual start: no automatic stop before this

	Recording bool
	RecSince  time.Time // when the stream began recording (across file cuts)
	Trigger   string    // why it began
	LastHot   time.Time // last time Score was at or above StopScore
}

type Action struct {
	Start   bool
	Name    string
	Trigger string // for a start
	Reason  string // for a stop
}

func (s *Stream) eligible(now time.Time) bool { return s.Live && !now.Before(s.HoldUntil) }

func (s *Stream) mustKeep(now time.Time, set Settings) bool {
	return s.Mode == ModePinned || now.Before(s.ManualUntil) ||
		now.Sub(s.RecSince) < seconds(set.MinClipSeconds)
}

func (s *Stream) hot(now time.Time, set Settings) bool {
	return s.Score >= set.StopScore || (!s.LastHot.IsZero() && now.Sub(s.LastHot) < seconds(set.LingerSeconds))
}

func seconds(value float64) time.Duration { return time.Duration(value * float64(time.Second)) }

// Observe folds a fresh raw score into a stream. A score rises at once and
// falls no faster than DecayPerSecond, which keeps one quiet tick in the middle
// of a fight from ending its clip.
func (s *Stream) Observe(now time.Time, elapsed time.Duration, raw float64, reason string, set Settings) {
	floor := s.Score - set.DecayPerSecond*elapsed.Seconds()
	s.Raw, s.RawReason = raw, reason
	if raw >= floor || set.DecayPerSecond == 0 {
		s.Score, s.Reason = raw, reason
	} else {
		s.Score = floor // The reason stays that of the peak this score is decaying from.
	}
	if s.Score >= set.StopScore {
		s.LastHot = now
	}
}

// Decide returns the starts and stops for this tick and applies them to the
// streams. It does no I/O: the caller opens and closes the clip files.
//
// The rules, in order: a stream whose live view is gone stops; a pinned stream
// records; a clip that is neither protected (pinned, manual, shorter than the
// minimum) nor hot stops while more than Baseline quiet streams record; a stream at
// StartScore starts while fewer than Baseline+Extra record; the best remaining
// streams fill up to Baseline; and one stream may replace a weaker one when it
// leads by SwapMargin.
func Decide(now time.Time, streams []*Stream, set Settings) []Action {
	var actions []Action
	start := func(s *Stream, trigger string) {
		s.Recording, s.RecSince, s.Trigger = true, now, trigger
		s.Score, s.Reason = s.Raw, s.RawReason // A new clip starts from what is happening now.
		if s.Score >= set.StopScore {
			s.LastHot = now
		} else {
			s.LastHot = time.Time{}
		}
		actions = append(actions, Action{Start: true, Name: s.Name, Trigger: trigger})
	}
	stop := func(s *Stream, reason string) {
		s.Recording = false
		actions = append(actions, Action{Name: s.Name, Reason: reason})
	}
	trigger := func(s *Stream) string {
		if s.RawReason == "" {
			return "score"
		}
		return s.RawReason
	}

	count := 0
	for _, s := range streams {
		// A stalled stream keeps its clip, which simply resumes with the next
		// segment; closing and reopening it would only cut the recording up.
		if s.Recording && s.Lost {
			stop(s, "stream_lost")
		}
		if !s.Recording && s.Mode == ModePinned && s.eligible(now) {
			start(s, "pinned")
		}
		if s.Recording {
			count++
		}
	}

	// Weakest first for stopping, strongest first for starting; names break ties
	// so that equal scores never make the choice wander between ticks.
	// A recorded stream is judged by its decayed score, which is what keeps a
	// clip going; an idle one by its current raw score, so a fight that already
	// ended cannot start a clip.
	value := func(s *Stream) float64 {
		if s.Recording {
			return s.Score
		}
		return s.Raw
	}
	byScore := func(descending bool, keep func(*Stream) bool) []*Stream {
		var chosen []*Stream
		for _, s := range streams {
			if keep(s) {
				chosen = append(chosen, s)
			}
		}
		sort.SliceStable(chosen, func(i, j int) bool {
			if value(chosen[i]) != value(chosen[j]) {
				return (value(chosen[i]) > value(chosen[j])) == descending
			}
			return (chosen[i].Name < chosen[j].Name) == descending
		})
		return chosen
	}
	replaceable := func(s *Stream) bool { return s.Recording && !s.mustKeep(now, set) }
	idle := func(s *Stream) bool { return !s.Recording && s.eligible(now) }

	// The baseline is a number of quiet streams kept on top of whatever is hot:
	// a fight adds a clip, it does not push a baseline stream out.
	// A clip still inside its minimum or manual time is not yet anyone's
	// baseline; a pinned stream is, so pins do not add to the disk budget.
	cold := 0
	for _, s := range streams {
		if s.Recording && !s.hot(now, set) && (s.Mode == ModePinned || !s.mustKeep(now, set)) {
			cold++
		}
	}
	for _, s := range byScore(false, replaceable) {
		if cold <= set.Baseline {
			break
		}
		if !s.hot(now, set) {
			stop(s, "score_dropped")
			cold--
			count--
		}
	}
	for _, s := range byScore(true, idle) {
		if count >= set.Baseline+set.Extra || s.Raw < set.StartScore {
			break
		}
		start(s, trigger(s))
		count++
	}
	for _, s := range byScore(true, idle) {
		if count >= set.Baseline {
			break
		}
		start(s, "baseline: "+trigger(s))
		count++
	}

	// One replacement per tick. Below the cap only a cold clip can be replaced
	// (a hot one keeps its slot and the challenger waits for StartScore); at the
	// cap a challenger above StartScore may also displace the weakest hot clip.
	if challengers := byScore(true, idle); len(challengers) > 0 && count >= set.Baseline {
		challenger := challengers[0]
		atCap := count >= set.Baseline+set.Extra && challenger.Raw >= set.StartScore
		for _, weakest := range byScore(false, replaceable) {
			if weakest.hot(now, set) && !atCap {
				continue
			}
			if challenger.Raw >= weakest.Score+set.SwapMargin {
				stop(weakest, "replaced_by "+challenger.Name)
				label := trigger(challenger)
				if challenger.Raw < set.StartScore {
					label = "baseline: " + label
				}
				start(challenger, label)
			}
			break
		}
	}
	return actions
}
