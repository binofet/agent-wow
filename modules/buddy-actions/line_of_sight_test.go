package buddyactions

import (
	"context"
	"errors"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func sightPair(fx, tx float32) *actionsv1.SightPair {
	return &actionsv1.SightPair{From: &actionsv1.RouteLegPoint{X: fx, Y: 0, Z: 1.5}, To: &actionsv1.RouteLegPoint{X: tx, Y: 0, Z: 1.5}}
}

func TestLineOfSightReportsEachPairUnchanged(t *testing.T) {
	s, f, route := routeLegRig(t)
	s.state.Following, s.state.CastPending = true, true
	s.sightBetween = func(_ context.Context, _ string, _ uint32, a, b position) (bool, error) {
		switch a.x {
		case 1:
			return true, nil
		case 2:
			return false, nil
		default:
			return false, errors.New("outside the map window")
		}
	}
	got, err := s.LineOfSight(context.Background(), &actionsv1.LineOfSightRequest{SessionId: route.SessionId, SelfGuid: 4, MapId: route.MapId,
		Pairs: []*actionsv1.SightPair{sightPair(1, 9), sightPair(2, 9), sightPair(3, 9)}})
	if err != nil {
		t.Fatal(err)
	}
	if got.VisitId != f.world.VisitRevision || len(got.Results) != 3 {
		t.Fatalf("want three bound results: %+v", got)
	}
	if r := got.Results[0]; !r.Clear || r.Error != "" || r.Pair.From.X != 1 || r.Pair.To.Z != 1.5 {
		t.Fatalf("want a clear pair, unchanged: %+v", r)
	}
	if r := got.Results[1]; r.Clear || r.Error != "" {
		t.Fatalf("want a blocked pair: %+v", r)
	}
	if r := got.Results[2]; r.Clear || r.Error == "" {
		t.Fatalf("want an untested pair to name its error: %+v", r)
	}
	if !s.state.Following || !s.state.CastPending || s.state.Moving || s.state.Traveling {
		t.Fatalf("line of sight changed state: %+v", &s.state)
	}
}

func TestLineOfSightRefusesWrongBodyOrUnboundedRequests(t *testing.T) {
	s, _, route := routeLegRig(t)
	s.sightBetween = func(context.Context, string, uint32, position, position) (bool, error) {
		t.Fatal("refused request reached the collision query")
		return false, nil
	}
	many := make([]*actionsv1.SightPair, 33)
	for i := range many {
		many[i] = sightPair(1, 2)
	}
	for name, r := range map[string]*actionsv1.LineOfSightRequest{
		"none":    {SessionId: route.SessionId, SelfGuid: 4, MapId: route.MapId},
		"many":    {SessionId: route.SessionId, SelfGuid: 4, MapId: route.MapId, Pairs: many},
		"no end":  {SessionId: route.SessionId, SelfGuid: 4, MapId: route.MapId, Pairs: []*actionsv1.SightPair{{From: &actionsv1.RouteLegPoint{}}}},
		"body":    {SessionId: route.SessionId, SelfGuid: 5, MapId: route.MapId, Pairs: []*actionsv1.SightPair{sightPair(1, 2)}},
		"session": {SessionId: "other", SelfGuid: 4, MapId: route.MapId, Pairs: []*actionsv1.SightPair{sightPair(1, 2)}},
	} {
		if _, err := s.LineOfSight(context.Background(), r); status.Code(err) == codes.OK {
			t.Fatalf("%s: want a refusal", name)
		}
	}
}
