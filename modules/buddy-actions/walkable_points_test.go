package buddyactions

import (
	"context"
	"errors"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/buddynav"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestWalkablePointsSampleAroundTheCurrentPoseWithoutChangingIntent(t *testing.T) {
	s, f, route := routeLegRig(t)
	s.state.Following, s.state.CastPending = true, true
	var gotFrom position
	var gotOpts buddynav.WalkableOptions
	s.walkablePointsAt = func(_ context.Context, _ string, _ uint32, from position, o buddynav.WalkableOptions) ([]position, error) {
		gotFrom, gotOpts = from, o
		return []position{{x: 1, y: 2, z: 3}, {x: 4, y: 5, z: 6}}, nil
	}
	got, err := s.WalkablePoints(context.Background(), &actionsv1.WalkablePointsRequest{SessionId: route.SessionId, SelfGuid: 4, MapId: route.MapId, MinRadius: 5, MaxRadius: 15, Seed: 9})
	if err != nil {
		t.Fatal(err)
	}
	p := s.clientPositionLocked()
	if gotFrom.x != p.X || gotFrom.y != p.Y || gotFrom.z != p.Z {
		t.Fatalf("sampled around %+v, want the current pose", gotFrom)
	}
	if gotOpts != (buddynav.WalkableOptions{MinRadius: 5, MaxRadius: 15, FloorBand: defaultWalkableFloorBand, Count: defaultWalkableCount, Seed: 9}) {
		t.Fatalf("options %+v", gotOpts)
	}
	if got.VisitId != f.world.VisitRevision || got.Start.X != p.X || len(got.Points) != 2 || got.Points[1].Z != 6 {
		t.Fatalf("response %+v", got)
	}
	if !s.state.Following || !s.state.CastPending || s.state.Moving || s.state.Traveling {
		t.Fatalf("walkable points changed state: %+v", &s.state)
	}
	// No ground under the body is a factual refusal, not an empty success.
	s.walkablePointsAt = func(context.Context, string, uint32, position, buddynav.WalkableOptions) ([]position, error) {
		return nil, errors.New("no nearby ground polygon")
	}
	if _, err := s.WalkablePoints(context.Background(), &actionsv1.WalkablePointsRequest{SessionId: route.SessionId, SelfGuid: 4, MapId: route.MapId, MaxRadius: 10}); status.Code(err) != codes.FailedPrecondition {
		t.Fatal(err)
	}
}

func TestWalkablePointsRefusesUnboundedRequests(t *testing.T) {
	s, _, route := routeLegRig(t)
	s.walkablePointsAt = func(context.Context, string, uint32, position, buddynav.WalkableOptions) ([]position, error) {
		t.Fatal("planner reached")
		return nil, nil
	}
	for _, r := range []*actionsv1.WalkablePointsRequest{
		{SessionId: route.SessionId, SelfGuid: 4, MapId: route.MapId},
		{SessionId: route.SessionId, SelfGuid: 4, MapId: route.MapId, MaxRadius: 61},
		{SessionId: route.SessionId, SelfGuid: 4, MapId: route.MapId, MaxRadius: 10, Count: 17},
		{SessionId: route.SessionId, SelfGuid: 4, MapId: route.MapId, MaxRadius: 10, FloorBand: 11},
		{SessionId: route.SessionId, SelfGuid: 0, MapId: route.MapId, MaxRadius: 10},
	} {
		if _, err := s.WalkablePoints(context.Background(), r); status.Code(err) != codes.InvalidArgument {
			t.Fatalf("%+v: %v", r, err)
		}
	}
}

func TestNearestWalkableReportsEachColumn(t *testing.T) {
	s, f, route := routeLegRig(t)
	s.nearestWalkableAt = func(_ context.Context, _ string, _ uint32, _ position, at position, radius, band float32) (position, bool, bool, error) {
		if radius != defaultNearestRadius || band != defaultWalkableFloorBand {
			t.Fatalf("radius %v band %v", radius, band)
		}
		switch at.x {
		case 1:
			return position{x: 4, y: 6, z: -3.4}, true, true, nil
		case 2:
			return position{}, false, false, nil
		}
		return position{}, false, false, errors.New("nearest walkable point is outside the navigation tile window")
	}
	got, err := s.NearestWalkable(context.Background(), &actionsv1.NearestWalkableRequest{SessionId: route.SessionId, SelfGuid: 4, MapId: route.MapId,
		Points: []*actionsv1.RouteLegPoint{{X: 1, Y: 2, Z: -3}, {X: 2, Y: 2, Z: 9}, {X: 3}}})
	if err != nil || got.VisitId != f.world.VisitRevision || len(got.Columns) != 3 {
		t.Fatal(got, err)
	}
	if c := got.Columns[0]; c.Nearest == nil || c.Nearest.Z != -3.4 || c.Distance != 5 || !c.Truncated || c.Error != "" {
		t.Fatalf("found column %+v", c)
	}
	if c := got.Columns[1]; c.Nearest != nil || c.Error != "" {
		t.Fatalf("searched-empty column %+v", c)
	}
	if c := got.Columns[2]; c.Nearest != nil || c.Error == "" {
		t.Fatalf("unsearched column %+v", c)
	}
	if _, err := s.NearestWalkable(context.Background(), &actionsv1.NearestWalkableRequest{SessionId: route.SessionId, SelfGuid: 4, MapId: route.MapId}); status.Code(err) != codes.InvalidArgument {
		t.Fatal("empty request", err)
	}
}
