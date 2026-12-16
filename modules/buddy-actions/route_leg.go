package buddyactions

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/buddynav"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func planLegNavigation(ctx context.Context, root string, mapID uint32, from, to position) ([]position, error) {
	points, err := planWithRouteFacts(ctx, func(ctx context.Context) ([]buddynav.Point, error) {
		return buddynav.PlanLegProgressContext(ctx, root, mapID, buddynav.Point{X: from.x, Y: from.y, Z: from.z}, buddynav.Point{X: to.x, Y: to.y, Z: to.z})
	})
	var incomplete *buddynav.PartialGuidance
	if err != nil && !errors.As(err, &incomplete) {
		return nil, err
	}
	path := make([]position, len(points))
	for i, p := range points {
		path[i] = position{x: p.X, y: p.Y, z: p.Z}
	}
	return path, err
}

// destinationWithoutGround is a variable only so tests can exercise the
// diagnostic without installed client navigation assets.
var destinationWithoutGround = buddynav.IsDestinationWithoutGround

func groundLayersNavigation(ctx context.Context, root string, mapID uint32, from, at position) ([]float32, error) {
	return buddynav.GroundLayersContext(ctx, root, mapID, buddynav.Point{X: from.x, Y: from.y, Z: from.z}, buddynav.Point{X: at.x, Y: at.y, Z: at.z})
}

// groundLayersDiagnostic names the walkable floor heights at the requested XY
// when the destination height had no nearby ground. It is observation only:
// the caller chooses whether and where to route.
func groundLayersDiagnostic(ctx context.Context, layers func(context.Context, string, uint32, position, position) ([]float32, error), root string, mapID uint32, from, goal position) string {
	if layers == nil {
		return ""
	}
	heights, err := layers(ctx, root, mapID, from, goal)
	if err != nil {
		return ""
	}
	if len(heights) == 0 {
		return fmt.Sprintf("; no walkable floor at x=%.2f y=%.2f within %dyd of z=%.2f", goal.x, goal.y, buddynav.GroundLayerSearchYards, goal.z)
	}
	parts := make([]string, len(heights))
	for i, h := range heights {
		parts[i] = strconv.FormatFloat(float64(h), 'f', 2, 32)
	}
	return fmt.Sprintf("; walkable floor at x=%.2f y=%.2f: z=%s (requested z=%.2f)", goal.x, goal.y, strings.Join(parts, ", "), goal.z)
}

// PlanRouteLeg is observational only: no lease, controller, cast, packet or
// movement is changed. A returned endpoint is guidance, never a player pose or
// permission to move. TravelTo must independently plan it under normal custody.
func (s *Service) PlanRouteLeg(ctx context.Context, req *actionsv1.PlanRouteLegRequest) (*actionsv1.RouteLeg, error) {
	if req == nil || req.SessionId == "" || len(req.SessionId) > 128 || req.SelfGuid == 0 {
		return nil, status.Error(codes.InvalidArgument, "route leg requires exact body identity")
	}
	// Capture caller values before releasing the lock for potentially slow IO.
	sid, guid, revision, mapID := req.SessionId, req.SelfGuid, req.ExpectedPositionRevision, req.MapId
	goal := position{x: req.X, y: req.Y, z: req.Z}
	if !finite(goal) {
		return nil, status.Error(codes.InvalidArgument, "route leg destination must be finite")
	}
	s.mu.Lock()
	start, rawRevision, visit, err := s.routePositionLocked(ctx, sid, guid, mapID)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	if start.Revision != revision {
		s.mu.Unlock()
		return nil, status.Error(codes.FailedPrecondition, "route position revision changed")
	}
	from := position{x: start.X, y: start.Y, z: start.Z}
	if distance(from, goal) > buddynav.LegMaxTargetDistance {
		s.mu.Unlock()
		return nil, status.Error(codes.InvalidArgument, "route destination exceeds 1200yd budget")
	}
	planner, layers, root := s.planLegPath, s.groundLayersAt, s.navDataDir
	s.mu.Unlock()
	if planner == nil {
		return nil, status.Error(codes.FailedPrecondition, "route planner unavailable")
	}
	ctx, facts := withRouteFacts(ctx)
	path, err := planner(ctx, root, mapID, from, goal)
	if ctx.Err() != nil {
		return nil, status.FromContextError(ctx.Err()).Err()
	}
	var incomplete *buddynav.PartialGuidance
	if err != nil && !errors.As(err, &incomplete) {
		message := navigationDiagnostic(err, root)
		if destinationWithoutGround(err) {
			message += groundLayersDiagnostic(ctx, layers, root, mapID, from, goal)
		}
		return nil, status.Error(codes.FailedPrecondition, message)
	}
	guidance := "complete_corridor"
	if incomplete != nil {
		guidance = "partial_corridor"
	}
	relaxed := facts.adjusted()
	var edge *routeEdge
	var cut bool
	if relaxed {
		// A fallback leg is not held to the one-step rule; present only
		// its walkable part, as segments Lua's route_leg check accepts.
		path, edge, cut = walkableRoutePrefix(path)
	}
	if edge != nil || cut {
		guidance = "partial_corridor"
	}
	var length float64
	if edge != nil && (len(path) < 2 || distance(path[len(path)-1], from) <= 1) {
		// The step is where the body stands: no walk to offer. Return the
		// start alone with the step, so Lua can read its geometry.
		path, length = []position{from}, 0
	} else {
		var valid bool
		if length, valid = validRouteLeg(path, from, goal, relaxed); !valid {
			return nil, status.Error(codes.FailedPrecondition, "route planner returned invalid physical leg")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current, currentRaw, currentVisit, err := s.routePositionLocked(ctx, sid, guid, mapID)
	if err != nil {
		return nil, err
	}
	if currentVisit != visit || currentRaw != rawRevision || current.Revision != revision || current.X != start.X || current.Y != start.Y || current.Z != start.Z || current.Orientation != start.Orientation || current.Estimated != start.Estimated {
		return nil, status.Error(codes.FailedPrecondition, "route position changed during planning")
	}
	end := path[len(path)-1]
	planned := make([]*actionsv1.RouteLegPoint, len(path))
	for n, p := range path {
		planned[n] = &actionsv1.RouteLegPoint{X: p.x, Y: p.y, Z: p.z}
	}
	var unwalked *actionsv1.RouteLegEdge
	if edge != nil {
		unwalked = &actionsv1.RouteLegEdge{
			From: &actionsv1.RouteLegPoint{X: edge.from.x, Y: edge.from.y, Z: edge.from.z},
			To:   &actionsv1.RouteLegPoint{X: edge.to.x, Y: edge.to.y, Z: edge.to.z},
			Rise: edge.rise, Run: edge.run,
		}
	}
	return &actionsv1.RouteLeg{
		SessionId: sid, SelfGuid: guid, MapId: mapID, Start: current,
		// No revision/age is assigned to a planned geometry point.
		Endpoint:   &actionsv1.ClientPosition{Known: true, MapKnown: true, MapId: mapID, X: end.x, Y: end.y, Z: end.z},
		PathLength: float32(length), PointCount: uint32(len(path)),
		GoalReached: incomplete == nil && edge == nil && !cut && distance(end, goal) <= 2, ServerPositionRevision: rawRevision,
		GuidanceStatus: guidance,
		PlannedPoints:  planned, VisitId: visit, UnwalkedEdge: unwalked,
	}, nil
}

func (s *Service) routePositionLocked(ctx context.Context, sid string, guid uint64, mapID uint32) (*actionsv1.ClientPosition, uint64, uint64, error) {
	if s.closed || s.sessionID != sid || s.selfGUID != guid {
		return nil, 0, 0, status.Error(codes.FailedPrecondition, "route body changed or closing")
	}
	world, err := s.snapshot(ctx)
	if err != nil {
		return nil, 0, 0, status.Error(codes.FailedPrecondition, "route world observation unavailable")
	}
	p := s.clientPositionLocked()
	if !p.Known || !p.MapKnown || p.MapId != mapID {
		return nil, 0, 0, status.Error(codes.FailedPrecondition, "route current map or position unknown")
	}
	// Stationary baselines remain valid without recurring movement packets.
	// An actively moving pose must be recent; quiet ability intent is unrelated.
	if (s.state.Moving || world.Self.MovementFlags&0xff != 0) && p.AgeMs > 2000 {
		return nil, 0, 0, status.Error(codes.FailedPrecondition, "route moving position stale")
	}
	return p, world.Self.PositionRevision, world.VisitRevision, nil
}

// A leg that depends on a reported planner fallback (a ledge within hop
// height, the navmesh corridor at mesh height) is bounded by that fallback's
// own rule instead of the one-step rule.
func validRouteLeg(path []position, start, goal position, adjusted ...bool) (float64, bool) {
	relaxed := len(adjusted) != 0 && adjusted[0]
	if len(path) < 2 || len(path) > 256 || distance(path[0], start) > 2 {
		return 0, false
	}
	var length float64
	for i, p := range path {
		if !finite(p) {
			return 0, false
		}
		if i > 0 {
			step := distance(path[i-1], p)
			if relaxed {
				if path[i-1].z-p.z > buddynav.MaxUnverifiedDrop {
					return 0, false
				}
			} else if step > routeWalkStep || !walkableSegment(path[i-1], p) {
				return 0, false
			}
			length += step
		}
	}
	end := path[len(path)-1]
	return length, length <= buddynav.LegMaxLength && !(distance(end, start) <= 1 && distance(goal, start) > 3)
}

// The walking contract a returned leg keeps (and Lua's route_leg check
// enforces on every pair of points): segments of at most 2 yd, a rise of up
// to 1.2 yd at any slope and more only along a slope of at most 50 degrees,
// and a drop a body can walk off (MaxWalkOffDrop) or a slope as steep. A planner fallback may still verify a steeper lip (one it
// expects a hop over); a leg never presents that as a walk.
const (
	routeWalkStep = 2.0
	// The DMW hollow's rim is a 1.116 yd step over 0.06 yd that the tank's
	// body walked (16 Dec, seq 16042); the library lip (1.5 yd over 0.1 yd)
	// is still a lip.
	routeWalkLip        = 1.2
	routeWalkMaxGrade   = 1.19 // tan(50 degrees), as route_leg's slope rule
	routeWalkMaxSegment = 256
)

type routeEdge struct {
	from, to  position
	rise, run float32
}

// walkableSegment is the one walking rule for a segment: a rise up to
// routeWalkLip or a drop a body can walk off at any slope, anything more only
// along a slope of at most routeWalkMaxGrade. The 2 yd length is separate.
func walkableSegment(a, b position) bool {
	rise := b.z - a.z
	run := float32(math.Hypot(float64(b.x-a.x), float64(b.y-a.y)))
	steep := math.Abs(float64(rise)) > routeWalkMaxGrade*float64(run)
	return !steep || rise <= routeWalkLip && -rise <= buddynav.MaxWalkOffDrop
}

// walkableRoutePrefix returns the path up to its first unwalkable segment,
// splitting longer walkable segments into equal pieces of at most 2 yd, and
// that segment when there is one. Splitting adds points on the segment
// itself: no new geometry is claimed. cut reports a walkable path that was
// shortened to fit the point budget.
func walkableRoutePrefix(path []position) (out []position, edge *routeEdge, cut bool) {
	if len(path) == 0 {
		return path, nil, false
	}
	out = []position{path[0]}
	for i := 1; i < len(path); i++ {
		a, b := path[i-1], path[i]
		if !walkableSegment(a, b) {
			return out, &routeEdge{from: a, to: b, rise: b.z - a.z, run: float32(math.Hypot(float64(b.x-a.x), float64(b.y-a.y)))}, false
		}
		pieces := int(math.Ceil(distance(a, b) / routeWalkStep))
		if len(out)+pieces > routeWalkMaxSegment {
			// Too many points to present: keep the walkable prefix.
			return out, nil, true
		}
		for n := 1; n < pieces; n++ {
			f := float32(n) / float32(pieces)
			out = append(out, position{x: a.x + (b.x-a.x)*f, y: a.y + (b.y-a.y)*f, z: a.z + (b.z-a.z)*f})
		}
		out = append(out, b)
	}
	return out, nil, false
}
