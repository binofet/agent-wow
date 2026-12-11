package buddyactions

import (
	"context"
	"errors"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestGroundLayersReportsEachColumnFromTheCurrentPose(t *testing.T) {
	s, f, route := routeLegRig(t)
	s.state.Following, s.state.CastPending = true, true
	var froms []position
	s.groundLayersAt = func(_ context.Context, _ string, _ uint32, from, at position) ([]float32, error) {
		froms = append(froms, from)
		switch {
		case at.x == 1:
			return []float32{-3.4, 28.3}, nil
		case at.x == 2:
			return nil, nil
		default:
			return nil, errors.New("ground layer point is outside the navigation tile window")
		}
	}
	got, err := s.GroundLayers(context.Background(), &actionsv1.GroundLayersRequest{SessionId: route.SessionId, SelfGuid: 4, MapId: route.MapId,
		Points: []*actionsv1.RouteLegPoint{{X: 1, Y: 5, Z: 0}, {X: 2, Y: 5, Z: 0}, {X: 3, Y: 5, Z: 0}}})
	if err != nil {
		t.Fatal(err)
	}
	if got.SessionId != route.SessionId || got.SelfGuid != 4 || got.MapId != route.MapId || got.VisitId != f.world.VisitRevision || len(got.Columns) != 3 {
		t.Fatalf("want three bound columns: %+v", got)
	}
	if c := got.Columns[0]; c.Point.X != 1 || len(c.Heights) != 2 || c.Heights[0] != -3.4 || c.Heights[1] != 28.3 || c.Error != "" {
		t.Fatalf("want both floors in order: %+v", c)
	}
	if c := got.Columns[1]; len(c.Heights) != 0 || c.Error != "" {
		t.Fatalf("want a searched column with no floor: %+v", c)
	}
	if c := got.Columns[2]; len(c.Heights) != 0 || c.Error == "" {
		t.Fatalf("want an unsearched column to name its error: %+v", c)
	}
	p := s.clientPositionLocked()
	for _, from := range froms {
		if from.x != p.X || from.y != p.Y || from.z != p.Z {
			t.Fatalf("want every column searched from the current pose, got %+v", from)
		}
	}
	// Observation only: no intent changed.
	if !s.state.Following || !s.state.CastPending || s.state.Moving || s.state.Traveling {
		t.Fatalf("ground layers changed state: %+v", &s.state)
	}
}

func TestGroundLayersRefusesWrongBodyMapOrUnboundedRequests(t *testing.T) {
	s, _, route := routeLegRig(t)
	s.groundLayersAt = func(context.Context, string, uint32, position, position) ([]float32, error) {
		t.Fatal("refused request reached the mesh")
		return nil, nil
	}
	one := []*actionsv1.RouteLegPoint{{X: 1}}
	many := make([]*actionsv1.RouteLegPoint, maxGroundLayerPoints+1)
	for i := range many {
		many[i] = &actionsv1.RouteLegPoint{X: float32(i)}
	}
	for name, tc := range map[string]struct {
		req  *actionsv1.GroundLayersRequest
		code codes.Code
	}{
		"session": {&actionsv1.GroundLayersRequest{SessionId: "other", SelfGuid: 4, MapId: route.MapId, Points: one}, codes.FailedPrecondition},
		"guid":    {&actionsv1.GroundLayersRequest{SessionId: route.SessionId, SelfGuid: 5, MapId: route.MapId, Points: one}, codes.FailedPrecondition},
		"map":     {&actionsv1.GroundLayersRequest{SessionId: route.SessionId, SelfGuid: 4, MapId: route.MapId + 1, Points: one}, codes.FailedPrecondition},
		"none":    {&actionsv1.GroundLayersRequest{SessionId: route.SessionId, SelfGuid: 4, MapId: route.MapId}, codes.InvalidArgument},
		"many":    {&actionsv1.GroundLayersRequest{SessionId: route.SessionId, SelfGuid: 4, MapId: route.MapId, Points: many}, codes.InvalidArgument},
		"nil":     {&actionsv1.GroundLayersRequest{SessionId: route.SessionId, SelfGuid: 4, MapId: route.MapId, Points: []*actionsv1.RouteLegPoint{nil}}, codes.InvalidArgument},
	} {
		if _, err := s.GroundLayers(context.Background(), tc.req); status.Code(err) != tc.code {
			t.Fatalf("%s: want %v, got %v", name, tc.code, err)
		}
	}
}
