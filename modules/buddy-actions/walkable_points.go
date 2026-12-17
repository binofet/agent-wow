package buddyactions

import (
	"context"
	"math"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/buddynav"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	defaultWalkableFloorBand = 3
	defaultWalkableCount     = 4
	defaultNearestRadius     = 8
	maxNearestWalkablePoints = 32
)

func walkablePointsNavigation(ctx context.Context, root string, mapID uint32, from position, o buddynav.WalkableOptions) ([]position, error) {
	points, err := buddynav.WalkablePointsContext(ctx, root, mapID, buddynav.Point{X: from.x, Y: from.y, Z: from.z}, o)
	out := make([]position, len(points))
	for i, p := range points {
		out[i] = position{x: p.X, y: p.Y, z: p.Z}
	}
	return out, err
}

func nearestWalkableNavigation(ctx context.Context, root string, mapID uint32, from, at position, radius, band float32) (position, bool, bool, error) {
	p, ok, truncated, err := buddynav.NearestWalkableContext(ctx, root, mapID, buddynav.Point{X: from.x, Y: from.y, Z: from.z}, buddynav.Point{X: at.x, Y: at.y, Z: at.z}, radius, band)
	return position{x: p.X, y: p.Y, z: p.Z}, ok, truncated, err
}

// WalkablePoints is observational only, like GroundLayers: no lease,
// controller, cast, packet or movement changes. It gives the policy random
// walkable steps on its own floor when every planned candidate was refused;
// choosing one and moving there stays with the policy and normal custody.
func (s *Service) WalkablePoints(ctx context.Context, req *actionsv1.WalkablePointsRequest) (*actionsv1.WalkablePointsResponse, error) {
	if req == nil || req.SessionId == "" || len(req.SessionId) > 128 || req.SelfGuid == 0 {
		return nil, status.Error(codes.InvalidArgument, "walkable points require exact body identity")
	}
	o := buddynav.WalkableOptions{MinRadius: req.MinRadius, MaxRadius: req.MaxRadius, FloorBand: req.FloorBand, Count: int(req.Count), Seed: int64(req.Seed)}
	if o.FloorBand == 0 {
		o.FloorBand = defaultWalkableFloorBand
	}
	if req.Count == 0 {
		o.Count = defaultWalkableCount
	} else if req.Count > buddynav.WalkablePointsMax {
		o.Count = buddynav.WalkablePointsMax + 1 // rejected below with the bound
	}
	if !finite(position{x: o.MinRadius, y: o.MaxRadius, z: o.FloorBand}) {
		return nil, status.Error(codes.InvalidArgument, "walkable point bounds must be finite")
	}
	if err := o.Validate(); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	sid, guid, mapID := req.SessionId, req.SelfGuid, req.MapId
	s.mu.Lock()
	start, _, visit, err := s.routePositionLocked(ctx, sid, guid, mapID)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	sample, root := s.walkablePointsAt, s.navDataDir
	s.mu.Unlock()
	if sample == nil {
		return nil, status.Error(codes.FailedPrecondition, "walkable point query unavailable")
	}
	from := position{x: start.X, y: start.Y, z: start.Z}
	points, err := sample(ctx, root, mapID, from, o)
	if ctx.Err() != nil {
		return nil, status.FromContextError(ctx.Err()).Err()
	}
	if err != nil {
		return nil, status.Error(codes.FailedPrecondition, navigationDiagnostic(err, root))
	}
	out := &actionsv1.WalkablePointsResponse{SessionId: sid, SelfGuid: guid, MapId: mapID, VisitId: visit, Start: &actionsv1.RouteLegPoint{X: from.x, Y: from.y, Z: from.z}}
	for _, p := range points {
		out.Points = append(out.Points, &actionsv1.RouteLegPoint{X: p.x, Y: p.y, Z: p.z})
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, _, currentVisit, err := s.routePositionLocked(ctx, sid, guid, mapID); err != nil {
		return nil, err
	} else if currentVisit != visit {
		return nil, status.Error(codes.FailedPrecondition, "walkable point visit changed during the query")
	}
	return out, nil
}

// NearestWalkable is observational only. For each requested point it reports
// the nearest walkable ground on the floor at that point's height.
func (s *Service) NearestWalkable(ctx context.Context, req *actionsv1.NearestWalkableRequest) (*actionsv1.NearestWalkableResponse, error) {
	if req == nil || req.SessionId == "" || len(req.SessionId) > 128 || req.SelfGuid == 0 {
		return nil, status.Error(codes.InvalidArgument, "nearest walkable requires exact body identity")
	}
	if len(req.Points) == 0 || len(req.Points) > maxNearestWalkablePoints {
		return nil, status.Errorf(codes.InvalidArgument, "nearest walkable takes 1..%d points", maxNearestWalkablePoints)
	}
	radius, band := req.Radius, req.FloorBand
	if radius == 0 {
		radius = defaultNearestRadius
	}
	if band == 0 {
		band = defaultWalkableFloorBand
	}
	if !(radius > 0 && radius <= buddynav.WalkableRadiusMax) || !(band > 0 && band <= buddynav.WalkableFloorBandMax) {
		return nil, status.Error(codes.InvalidArgument, "nearest walkable needs radius in (0, 60] and floor band in (0, 10] yd")
	}
	points := make([]position, len(req.Points))
	for i, p := range req.Points {
		if p == nil {
			return nil, status.Error(codes.InvalidArgument, "nearest walkable point required")
		}
		points[i] = position{x: p.X, y: p.Y, z: p.Z}
		if !finite(points[i]) {
			return nil, status.Error(codes.InvalidArgument, "nearest walkable point must be finite")
		}
	}
	sid, guid, mapID := req.SessionId, req.SelfGuid, req.MapId
	s.mu.Lock()
	start, _, visit, err := s.routePositionLocked(ctx, sid, guid, mapID)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	nearest, root := s.nearestWalkableAt, s.navDataDir
	s.mu.Unlock()
	if nearest == nil {
		return nil, status.Error(codes.FailedPrecondition, "nearest walkable query unavailable")
	}
	from := position{x: start.X, y: start.Y, z: start.Z}
	out := &actionsv1.NearestWalkableResponse{SessionId: sid, SelfGuid: guid, MapId: mapID, VisitId: visit}
	for _, at := range points {
		column := &actionsv1.NearestWalkableColumn{Point: &actionsv1.RouteLegPoint{X: at.x, Y: at.y, Z: at.z}}
		q, ok, truncated, err := nearest(ctx, root, mapID, from, at, radius, band)
		column.Truncated = truncated
		if ctx.Err() != nil {
			return nil, status.FromContextError(ctx.Err()).Err()
		}
		switch {
		case err != nil:
			column.Error = err.Error()
		case ok:
			column.Nearest = &actionsv1.RouteLegPoint{X: q.x, Y: q.y, Z: q.z}
			column.Distance = float32(math.Hypot(float64(q.x-at.x), float64(q.y-at.y)))
		}
		out.Columns = append(out.Columns, column)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, _, currentVisit, err := s.routePositionLocked(ctx, sid, guid, mapID); err != nil {
		return nil, err
	} else if currentVisit != visit {
		return nil, status.Error(codes.FailedPrecondition, "nearest walkable visit changed during the query")
	}
	return out, nil
}
