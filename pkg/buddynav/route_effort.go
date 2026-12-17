package buddynav

import (
	"context"
	"fmt"
	"time"
)

// Physical verification used to be a veto: the navmesh returned a corridor,
// planWithin sampled it every yard, and the first sample that could not be
// proven (a ledge taller than one step, a missing floor measurement, a
// segment the collision ray rejected) discarded the whole route. A real client
// does collision locally and the realm accepts the positions it is sent, so a
// refused route left the body standing still where a player would have walked.
//
// Verification now adjusts the route. groundRoute tries, in order:
//
//  1. the fully verified route (unchanged);
//  2. a nearby crossing of a refused ledge (unchanged, now reported);
//  3. the same route across a ledge whose rise a hop clears with a run-up;
//  4. the navmesh corridor itself at mesh height where a sample cannot be
//     proven.
//
// Every fallback used is recorded as a fact. Two refusals remain hard: no
// navmesh corridor at all, and a step that is a fall beyond MaxUnverifiedDrop.

// HopClearRise is the tallest ledge a route may cross as a hop. A standing
// jump (BodyJumpVelocity, BodyGravity) peaks at 1.64 yd; the margin leaves
// room for the lip itself. The live Dire Maul courtyard step was 1.11 yd.
const HopClearRise = 1.4

// HopRunUpYards is the level approach a running hop needs before the lip so
// that the peak is reached over the upper floor (measured live: a hop from
// 0.8 yd failed, one from 3 yd crossed).
const HopRunUpYards = 1.3

// MaxUnverifiedDrop bounds a downward step on an unverified sample. It stays
// under the height where falling starts to cost health (14.57 yd), so no
// fallback can walk a body off a lethal drop.
const MaxUnverifiedDrop = 12.0

const (
	FallbackNearbyCrossing = "nearby_crossing"
	FallbackHop            = "hop"
	FallbackMeshHeight     = "mesh_height"
	// FallbackStartAccess: the body stood just off the ground polygon edge;
	// the route starts with a physically walked connector onto it.
	FallbackStartAccess = "start_ground_access"
)

// RouteFallback is one adjustment a returned route depends on.
type RouteFallback struct {
	Kind   string
	At     Point
	Detail string
}

func (f RouteFallback) String() string {
	return fmt.Sprintf("%s at %.2f,%.2f,%.2f: %s", f.Kind, f.At.X, f.At.Y, f.At.Z, f.Detail)
}

// RouteReport receives the fallbacks of the route planned under its context.
// An empty report after a successful plan means the route is fully verified.
type RouteReport struct {
	Fallbacks []RouteFallback
	// Refused is the verification failure the fallbacks replaced.
	Refused string
}

func (r *RouteReport) add(f RouteFallback) {
	if r == nil {
		return
	}
	for _, old := range r.Fallbacks {
		if old.Kind == f.Kind && distance(old.At, f.At) < 0.5 {
			return
		}
	}
	if len(r.Fallbacks) < 16 {
		r.Fallbacks = append(r.Fallbacks, f)
	}
}

// Kinds lists the distinct fallback kinds in first-use order.
func (r *RouteReport) Kinds() []string {
	if r == nil {
		return nil
	}
	var kinds []string
	for _, f := range r.Fallbacks {
		seen := false
		for _, k := range kinds {
			seen = seen || k == f.Kind
		}
		if !seen {
			kinds = append(kinds, f.Kind)
		}
	}
	return kinds
}

type routeReportKey struct{}

// WithRouteReport makes the planner record its fallbacks in report.
func WithRouteReport(ctx context.Context, report *RouteReport) context.Context {
	return context.WithValue(ctx, routeReportKey{}, report)
}

func routeReport(ctx context.Context) *RouteReport {
	r, _ := ctx.Value(routeReportKey{}).(*RouteReport)
	return r
}

type strictRouteKey struct{}

// WithVerifiedRouteOnly restores the previous behaviour for one plan: any
// sample that cannot be proven refuses the route. Diagnostics and tests that
// measure the verifier itself use it.
func WithVerifiedRouteOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, strictRouteKey{}, true)
}

// A dangerous fall is never accepted by any fallback.
type dangerousFall struct {
	at   Point
	drop float32
}

func (e *dangerousFall) Error() string {
	return fmt.Sprintf("navigation step at %.4f,%.4f is a fall of %.1f yd (limit %.1f)", e.at.X, e.at.Y, e.drop, float32(MaxUnverifiedDrop))
}

// routeEffort relaxes planWithin for one attempt. The planner gate makes its
// use exclusive.
type routeEffort struct {
	maxRise float32 // accept a rise up to this as a hop
	mesh    bool    // an unproven sample keeps the corridor at mesh height
	notes   []RouteFallback
}

func (e *routeEffort) note(kind string, at Point, detail string) {
	if len(detail) > 160 {
		detail = detail[:160]
	}
	e.notes = append(e.notes, RouteFallback{Kind: kind, At: at, Detail: detail})
}

func (p *planner) routeEffort() *routeEffort { return p.effort }

// fallbackBudget is separate from the caller's planning second: the verified
// attempts may have used most of it before the first fallback starts.
const fallbackBudget = 750 * time.Millisecond
