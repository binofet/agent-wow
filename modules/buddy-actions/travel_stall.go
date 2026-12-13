package buddyactions

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"google.golang.org/protobuf/proto"
)

// A travel attempt used to end at its first refused step or failed plan and
// leave the body where it stood until Lua noticed and asked again. Movement is
// a mechanical capability: when an attempt ends short of the destination and
// the observed position has stopped advancing, the same TravelTo now escalates
// by itself and reports each step it took.
//
//	replan         plan again from the current observed position
//	sidestep_left  walk three yards to the left of the line to the goal, replan
//	sidestep_right the same to the right
//
// A ledge within hop height is crossed by the planner's own route fallback, so
// a replan is also the hop step. Nothing here chooses a destination, and an
// owner stop, a newer instruction, a lost lease or combat ends the escalation
// at once with the last attempt's own reason. An attempt that ended on a
// refused or uncertain write is never replayed (see travelAttemptStalled).
const (
	stallWindow        = 3 * time.Second // no observed progress for this long
	stallProgressYards = 0.75
	stallRetryDelay    = time.Second
	stallSidestepYards = 3.0
	stallMaxSteps      = 6
	stallBudget        = 20 * time.Second
)

type travelStall struct {
	anchor  position
	since   time.Time
	started time.Time
	stage   int
	steps   []string
}

// observe records progress. Any real advance resets the ladder.
func (t *travelStall) observe(now time.Time, pos position) {
	if t.since.IsZero() {
		t.anchor, t.since, t.started = pos, now, now
		return
	}
	if distance(pos, t.anchor) >= stallProgressYards {
		t.anchor, t.since, t.stage = pos, now, 0
	}
}

// next names the following escalation step, or "" when the ladder is spent.
// Before the stall window elapses only replans are tried.
func (t *travelStall) next(now time.Time) string {
	if len(t.steps) >= stallMaxSteps || now.Sub(t.started) >= stallBudget {
		return ""
	}
	if now.Sub(t.since) < stallWindow {
		return "replan"
	}
	t.stage++
	switch t.stage {
	case 1:
		return "sidestep_left"
	case 2:
		return "sidestep_right"
	case 3:
		return "replan"
	}
	return ""
}

// Only these endings are stalls: the attempt ended before any movement write
// whose outcome could be uncertain, so trying again replays nothing. A refused
// or unknown write, a speed or clock check, an arrival-precision refusal, an
// owner stop and a newer instruction all keep their one-attempt meaning.
func travelAttemptStalled(state *actionsv1.State) bool {
	if state == nil || state.MotionUnconfirmed {
		return false
	}
	switch state.Reason {
	case "exploration_navigation_unavailable", "exploration_idle_scope_unavailable",
		"exploration_position_changed_after_planning", "exploration_route_ended_outside_range":
		return true
	}
	return false
}

type travelStallHost struct {
	attempt  func(context.Context, *actionsv1.TravelToRequest) (*actionsv1.State, error)
	position func() (position, bool) // current observed position; false when the lease or body is gone
	inCombat func() bool
	now      func() time.Time
	wait     func(context.Context, time.Duration) error
}

// recoverStalledTravel runs the ladder after a first attempt. It returns the
// last attempt's state and the steps taken, in order, each with its outcome.
func recoverStalledTravel(ctx context.Context, h travelStallHost, r *actionsv1.TravelToRequest, state *actionsv1.State, err error) (*actionsv1.State, error, []string) {
	stall := &travelStall{}
	if pos, ok := h.position(); ok {
		stall.observe(h.now(), pos)
	}
	for err == nil && travelAttemptStalled(state) && ctx.Err() == nil {
		pos, ok := h.position()
		if !ok {
			break
		}
		if h.inCombat() {
			stall.steps = append(stall.steps, "held_in_combat")
			break
		}
		stall.observe(h.now(), pos)
		step := stall.next(h.now())
		if step == "" {
			stall.steps = append(stall.steps, "exhausted("+state.Reason+")")
			break
		}
		refused := state.Reason
		if h.wait(ctx, stallRetryDelay) != nil {
			break
		}
		if step != "replan" {
			side := 1.0
			if step == "sidestep_right" {
				side = -1
			}
			pos, ok = h.position()
			if !ok {
				break
			}
			dx, dy := float64(r.X-pos.x), float64(r.Y-pos.y)
			n := math.Hypot(dx, dy)
			if n < 1e-3 {
				dx, dy, n = math.Cos(float64(pos.o)), math.Sin(float64(pos.o)), 1
			}
			lateral := proto.Clone(r).(*actionsv1.TravelToRequest)
			lateral.X = pos.x + float32(-dy/n*side*stallSidestepYards)
			lateral.Y = pos.y + float32(dx/n*side*stallSidestepYards)
			lateral.Z, lateral.ArrivalDistance = pos.z, 1
			aside, sideErr := h.attempt(ctx, lateral)
			outcome := "unknown"
			if sideErr != nil {
				outcome = "error"
			} else if aside != nil {
				outcome = aside.Reason
			}
			stall.steps = append(stall.steps, fmt.Sprintf("%s(after %s)=%s", step, refused, outcome))
			if sideErr != nil || ctx.Err() != nil {
				break
			}
			if aside != nil && aside.Reason == "exploration_interrupted_by_controller_change" {
				state = aside
				break
			}
			refused = "sidestep"
		}
		state, err = h.attempt(ctx, r)
		outcome := "error"
		if err == nil && state != nil {
			outcome = state.Reason
		}
		stall.steps = append(stall.steps, fmt.Sprintf("replan(after %s)=%s", refused, outcome))
	}
	return state, err, stall.steps
}

// TravelTo is one travel attempt followed, when it ends short without
// progress, by the bounded recovery ladder above. Every step is reported in
// NavReason; the final Reason is always the last attempt's own.
func (s *Service) TravelTo(ctx context.Context, r *actionsv1.TravelToRequest) (*actionsv1.State, error) {
	state, err := s.travelToOnce(ctx, r)
	if err != nil || r == nil || r.Flightmaster != nil || !travelAttemptStalled(state) {
		return state, err
	}
	token := r.Token
	host := travelStallHost{
		attempt: s.travelToOnce,
		position: func() (position, bool) {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.pos, !s.closed && s.ownsExploration(token)
		},
		inCombat: func() bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.lastWorld.GetSelf().GetUnitFlags()&unitFlagInCombat != 0
		},
		now:  s.now,
		wait: s.approachDelay,
	}
	state, err, steps := recoverStalledTravel(ctx, host, r, state, err)
	if len(steps) == 0 || state == nil {
		return state, err
	}
	report := "stall_recovery: " + strings.Join(steps, " > ")
	s.mu.Lock()
	if s.ownsExploration(token) {
		if s.state.NavReason != "" {
			report = s.state.NavReason + "; " + report
		}
		s.state.NavReason = boundedPolicyDiagnostic(report, 480)
		state = s.stateLocked()
	}
	s.mu.Unlock()
	return state, err
}

// UNIT_FLAG_IN_COMBAT.
const unitFlagInCombat = uint32(0x80000)
