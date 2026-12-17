package buddyactions

import (
	"context"
	"testing"

	"google.golang.org/protobuf/types/known/emptypb"
)

// DMW 16 Dec 18:46:50: the dead tank's own self row reported (-71,190), its
// last realm-supplied pose from ~18:08, while the body stood at (97,548). World
// keeps the raw realm baseline (own movement is never echoed); Actions overlays
// the pose it actually wrote, but only while motion is confirmed and control is
// held. A dead body's refused move or a control update dropped the overlay and
// the 40-minute-old baseline was published as current. While World's baseline
// is unchanged since that write (same map, position revision and visit), the
// written pose stays the newest knowledge: publish it, marked estimated, without
// claiming a confirmed write counter or a known movement state.
func TestOwnWrittenPoseSurvivesTransientGuardsUntilTheRealmMovesTheBody(t *testing.T) {
	for _, mode := range []string{"motion_unknown", "control_lost", "control_restoring", "raw_correction", "visit_changed"} {
		t.Run(mode, func(t *testing.T) {
			s, f, _, _, _ := writtenRevisionFixture(t)
			written := s.pos
			if written.x == f.world.Self.X && written.y == f.world.Self.Y {
				t.Fatal("fixture: the written pose equals the raw baseline")
			}
			switch mode {
			case "motion_unknown":
				s.state.MotionUnconfirmed = true
			case "control_lost":
				s.clientControlLost = true
			case "control_restoring":
				s.clientControlRestoring = true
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
			own := out.Players["1"]
			if own == nil || !own.PositionKnown {
				t.Fatal("own row missing", out)
			}
			switch mode {
			case "raw_correction", "visit_changed":
				// The realm moved the body or a new visit began: its pose wins.
				if own.X != f.world.Self.X || own.Y != f.world.Self.Y || own.PositionEstimated {
					t.Fatalf("realm pose not adopted: %+v", own)
				}
			default:
				if own.X != written.x || own.Y != written.y {
					t.Fatalf("published the stale raw baseline (%.1f,%.1f) instead of the written pose (%.1f,%.1f)", own.X, own.Y, written.x, written.y)
				}
				if !own.PositionEstimated || own.WrittenPositionRevision != 0 || own.MovementKnown {
					t.Fatalf("transient pose claimed a confirmed write or movement state: %+v", own)
				}
			}
		})
	}
}
