package buddyactions

import (
	"context"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/buddynav"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const maxSightPairs = 32

func staticSightNavigation(ctx context.Context, root string, mapID uint32, a, b position) (bool, error) {
	return buddynav.LineOfSightContext(ctx, root, mapID, buddynav.Point{X: a.x, Y: a.y, Z: a.z}, buddynav.Point{X: b.x, Y: b.y, Z: b.z})
}

// LineOfSight is observational only: no lease, controller, cast, packet or
// movement is changed. The answer is the client map's static collision; doors
// and dynamic objects are not modelled and the server still decides a cast.
func (s *Service) LineOfSight(ctx context.Context, req *actionsv1.LineOfSightRequest) (*actionsv1.LineOfSightResponse, error) {
	if req == nil || req.SessionId == "" || len(req.SessionId) > 128 || req.SelfGuid == 0 {
		return nil, status.Error(codes.InvalidArgument, "line of sight requires exact body identity")
	}
	if len(req.Pairs) == 0 || len(req.Pairs) > maxSightPairs {
		return nil, status.Errorf(codes.InvalidArgument, "line of sight takes 1..%d pairs", maxSightPairs)
	}
	type segment struct{ from, to position }
	segments := make([]segment, len(req.Pairs))
	for i, p := range req.Pairs {
		if p == nil || p.From == nil || p.To == nil {
			return nil, status.Error(codes.InvalidArgument, "line of sight pair needs from and to")
		}
		segments[i] = segment{position{x: p.From.X, y: p.From.Y, z: p.From.Z}, position{x: p.To.X, y: p.To.Y, z: p.To.Z}}
		if !finite(segments[i].from) || !finite(segments[i].to) {
			return nil, status.Error(codes.InvalidArgument, "line of sight points must be finite")
		}
	}
	sid, guid, mapID := req.SessionId, req.SelfGuid, req.MapId
	s.mu.Lock()
	_, _, visit, err := s.routePositionLocked(ctx, sid, guid, mapID)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	sight, root := s.sightBetween, s.navDataDir
	s.mu.Unlock()
	if sight == nil {
		return nil, status.Error(codes.FailedPrecondition, "line of sight query unavailable")
	}
	out := &actionsv1.LineOfSightResponse{SessionId: sid, SelfGuid: guid, MapId: mapID, VisitId: visit}
	for i, seg := range segments {
		result := &actionsv1.SightResult{Pair: req.Pairs[i]}
		clear, err := sight(ctx, root, mapID, seg.from, seg.to)
		if ctx.Err() != nil {
			return nil, status.FromContextError(ctx.Err()).Err()
		}
		if err != nil {
			result.Error = err.Error()
		} else {
			result.Clear = clear
		}
		out.Results = append(out.Results, result)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, _, currentVisit, err := s.routePositionLocked(ctx, sid, guid, mapID); err != nil {
		return nil, err
	} else if currentVisit != visit {
		return nil, status.Error(codes.FailedPrecondition, "line of sight visit changed during the query")
	}
	return out, nil
}
