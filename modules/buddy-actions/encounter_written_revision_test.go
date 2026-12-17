package buddyactions

import (
	"context"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"google.golang.org/protobuf/types/known/emptypb"
)

func writtenRevisionFixture(t *testing.T) (*Service, *fakeSession, *actionsv1.ApproachTargetRequest, context.Context, func(time.Duration)) {
	t.Helper()
	s, f, req, ctx, advance := targetMovementFixture(t)
	f.party.Group.GroupGuid, f.party.Group.LeaderGuid = 71, 3
	f.world.RequestedCreature.X = 6
	for i := 0; i < 8; i++ {
		if _, err := s.ApproachTarget(ctx, req); err != nil {
			t.Fatal(err)
		}
		if s.targetMovement.view.Ready {
			break
		}
		advance(200 * time.Millisecond)
	}
	if !s.targetMovement.view.Ready || len(f.movementObservations) == 0 || s.posRevision == 0 {
		t.Fatal("fixture did not actually write a scoped movement frame")
	}
	return s, f, req, ctx, advance
}

func TestEncounterWrittenPositionRevisionSeparatesActualWritesFromRawWorld(t *testing.T) {
	s, f, req, ctx, advance := writtenRevisionFixture(t)
	observe := func() *actionsv1.EncounterObservationResponse {
		t.Helper()
		out, err := s.EncounterObservation(context.Background(), &emptypb.Empty{})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	first := observe().Players["1"]
	if !first.PositionEstimated || first.WrittenPositionRevision != s.posRevision || first.PositionRevision != f.world.Self.PositionRevision || observe().Players["3"].WrittenPositionRevision != 0 {
		t.Fatal("written revision replaced raw/foreign provenance", first)
	}
	packets, observations, clock := len(f.packets), len(f.movementObservations), f.clock
	if again := observe().Players["1"]; again.WrittenPositionRevision != first.WrittenPositionRevision || len(f.packets) != packets || len(f.movementObservations) != observations || f.clock != clock {
		t.Fatal("read refreshed write revision or wrote movement", again)
	}
	f.world.RequestedCreature.X += 6
	f.world.RequestedCreature.PositionRevision++
	for i := 0; i < 8 && s.posRevision == first.WrittenPositionRevision; i++ {
		advance(200 * time.Millisecond)
		if _, err := s.ApproachTarget(ctx, req); err != nil {
			t.Fatal(err)
		}
	}
	next := observe().Players["1"]
	if next.WrittenPositionRevision <= first.WrittenPositionRevision || next.PositionRevision != first.PositionRevision || !next.PositionEstimated {
		t.Fatal("later actual write did not advance separately from raw World", first, next)
	}
}

func TestEncounterWrittenPositionRevisionRequiresScopedConfirmedProjection(t *testing.T) {
	for _, mode := range []string{"motion_unknown", "control_lost", "raw_correction", "visit_changed"} {
		t.Run(mode, func(t *testing.T) {
			s, f, _, _, _ := writtenRevisionFixture(t)
			switch mode {
			case "motion_unknown":
				s.state.MotionUnconfirmed = true
			case "control_lost":
				s.clientControlLost = true
			case "raw_correction":
				f.world.Self.PositionRevision++
			case "visit_changed":
				f.world.VisitRevision++
				s.encounterVisit.revision = f.world.VisitRevision
			}
			out, err := s.EncounterObservation(context.Background(), &emptypb.Empty{})
			if err != nil {
				t.Fatal(err)
			}
			if own := out.Players["1"]; own == nil || own.WrittenPositionRevision != 0 {
				t.Fatal("unconfirmed/replaced scope inherited a write counter", out)
			}
			// An unconfirmed write or a control update keeps the written pose
			// (estimated, no write counter; see own_pose_transient_guard_test);
			// a realm correction or a new visit publishes the realm's pose.
			if own := out.Players["1"]; (mode == "raw_correction" || mode == "visit_changed") && own.PositionEstimated {
				t.Fatal("replaced scope kept the written pose", out)
			}
		})
	}
}
