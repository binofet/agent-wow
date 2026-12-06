package buddyactions

import (
	"context"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func TestRouteLegRetainsValidatedCornerGeometry(t *testing.T) {
	s, f, req := routeLegRig(t)
	f.world.VisitRevision = 7
	from := playerPosition(f.world.Self)
	// The planner's projected start is permitted to differ from the observed
	// body. Retain both rather than replacing a corner with a direct chord.
	path := []position{
		{x: from.x + .5, y: from.y, z: from.z},
		{x: from.x + .5, y: from.y + 1, z: from.z},
		{x: from.x + .5, y: from.y + 2, z: from.z},
		{x: from.x + .5, y: from.y + 3, z: from.z},
		{x: from.x + 1.5, y: from.y + 3, z: from.z},
		{x: from.x + 2.5, y: from.y + 3, z: from.z},
		{x: from.x + 3.5, y: from.y + 3, z: from.z},
	}
	req.X, req.Y, req.Z = path[6].x, path[6].y, path[6].z
	s.planLegPath = func(context.Context, string, uint32, position, position) ([]position, error) { return path, nil }
	out, err := s.PlanRouteLeg(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.PlannedPoints) != len(path) {
		t.Fatalf("validated corners missing: got %d points, want %d", len(out.PlannedPoints), len(path))
	}
	for n, p := range path {
		if got := out.PlannedPoints[n]; got == nil || got.X != p.x || got.Y != p.y || got.Z != p.z {
			t.Fatal("planned geometry changed", n, got, p)
		}
	}
	if out.VisitId != 7 || out.ServerPositionRevision != f.world.Self.PositionRevision || out.Start.Revision != req.ExpectedPositionRevision || out.Start.X != from.x || !out.GoalReached || out.PointCount != 7 || out.PathLength != 6 {
		t.Fatal("source pose/visit or path summary changed", out)
	}
	if out.Endpoint.AgeMs != 0 || out.Endpoint.Revision != 0 || out.Endpoint.Estimated {
		t.Fatal("planned endpoint gained pose provenance")
	}
	if fields := out.PlannedPoints[0].ProtoReflect().Descriptor().Fields(); fields.Len() != 3 {
		t.Fatal("geometry point carries non-XYZ authority", fields.Len())
	}
	wire, err := proto.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	var decoded actionsv1.RouteLeg
	if err := proto.Unmarshal(wire, &decoded); err != nil || !proto.Equal(out, &decoded) {
		t.Fatal("planned geometry lost on wire", err)
	}
	// Neither planner storage nor caller-owned response storage is retained.
	y := path[1].y
	path[1].y += 50
	if out.PlannedPoints[1].Y != y {
		t.Fatal("response aliases planner backing storage")
	}
	path[1].y = y
	out.PlannedPoints[1].X += 100
	out.Start.X += 100
	out.Endpoint.X += 100
	again, err := s.PlanRouteLeg(context.Background(), req)
	if err != nil || again.PlannedPoints[1].X != path[1].x || again.Start.X != from.x || again.Endpoint.X != req.X {
		t.Fatal("caller mutation changed subsequent route", again, err)
	}
	if len(f.packets) != 0 {
		t.Fatal("geometry query sent gameplay packets")
	}
}

func TestRouteLegExactPointCountBoundary(t *testing.T) {
	for _, count := range []int{256, 257} {
		s, f, req := routeLegRig(t)
		from := playerPosition(f.world.Self)
		path := make([]position, count)
		for n := range path {
			path[n] = position{x: from.x + float32(n)*.5, y: from.y, z: from.z}
		}
		last := path[len(path)-1]
		req.X, req.Y, req.Z = last.x, last.y, last.z
		s.planLegPath = func(context.Context, string, uint32, position, position) ([]position, error) { return path, nil }
		out, err := s.PlanRouteLeg(context.Background(), req)
		if count == 256 {
			if err != nil || len(out.PlannedPoints) != count || out.PointCount != uint32(count) || !out.GoalReached || out.PlannedPoints[count-1].X != last.x {
				t.Fatal("valid 256-point physical route lost", out, err)
			}
		} else if status.Code(err) != codes.FailedPrecondition || out != nil {
			t.Fatal("257-point route admitted", out, err)
		}
	}
}

func TestRouteLegBindsActualVisitAcrossPlanning(t *testing.T) {
	for _, visits := range [][2]uint64{{7, 8}, {0, 7}, {7, 0}} {
		s, f, req := routeLegRig(t)
		f.world.VisitRevision = visits[0]
		s.planLegPath = func(_ context.Context, _ string, _ uint32, from, goal position) ([]position, error) {
			f.world.VisitRevision = visits[1] // Same map, coordinates and revisions.
			goal.x = from.x + 10
			return denseRouteLeg(from, goal), nil
		}
		if out, err := s.PlanRouteLeg(context.Background(), req); status.Code(err) != codes.FailedPrecondition || out != nil {
			t.Fatal("replaced visit admitted as same body pose", visits, out, err)
		}
	}
}
