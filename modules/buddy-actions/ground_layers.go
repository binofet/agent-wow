package buddyactions

import (
	"context"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// maxGroundLayerPoints bounds one observation so a policy can search a ring of
// candidate positions in a single decision without an unbounded mesh query.
const maxGroundLayerPoints = 32

// GroundLayers is observational only: no lease, controller, cast, packet or
// movement is changed. A returned floor height is geometry, never a route,
// line of sight, safety or permission to move there.
func (s *Service) GroundLayers(ctx context.Context, req *actionsv1.GroundLayersRequest) (*actionsv1.GroundLayersResponse, error) {
	if req == nil || req.SessionId == "" || len(req.SessionId) > 128 || req.SelfGuid == 0 {
		return nil, status.Error(codes.InvalidArgument, "ground layers require exact body identity")
	}
	if len(req.Points) == 0 || len(req.Points) > maxGroundLayerPoints {
		return nil, status.Errorf(codes.InvalidArgument, "ground layers take 1..%d points", maxGroundLayerPoints)
	}
	points := make([]position, len(req.Points))
	for i, p := range req.Points {
		if p == nil {
			return nil, status.Error(codes.InvalidArgument, "ground layer point required")
		}
		points[i] = position{x: p.X, y: p.Y, z: p.Z}
		if !finite(points[i]) {
			return nil, status.Error(codes.InvalidArgument, "ground layer point must be finite")
		}
	}
	sid, guid, mapID := req.SessionId, req.SelfGuid, req.MapId
	s.mu.Lock()
	start, _, visit, err := s.routePositionLocked(ctx, sid, guid, mapID)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	layers, root := s.groundLayersAt, s.navDataDir
	s.mu.Unlock()
	if layers == nil {
		return nil, status.Error(codes.FailedPrecondition, "ground layer query unavailable")
	}
	from := position{x: start.X, y: start.Y, z: start.Z}
	out := &actionsv1.GroundLayersResponse{SessionId: sid, SelfGuid: guid, MapId: mapID, VisitId: visit}
	for _, at := range points {
		column := &actionsv1.GroundLayerColumn{Point: &actionsv1.RouteLegPoint{X: at.x, Y: at.y, Z: at.z}}
		heights, err := layers(ctx, root, mapID, from, at)
		if ctx.Err() != nil {
			return nil, status.FromContextError(ctx.Err()).Err()
		}
		if err != nil {
			column.Error = err.Error()
		} else {
			column.Heights = heights
		}
		out.Columns = append(out.Columns, column)
	}
	// The body must still be the one whose map the heights were read for.
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, _, currentVisit, err := s.routePositionLocked(ctx, sid, guid, mapID); err != nil {
		return nil, err
	} else if currentVisit != visit {
		return nil, status.Error(codes.FailedPrecondition, "ground layer visit changed during the query")
	}
	return out, nil
}
