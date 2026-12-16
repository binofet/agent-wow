package buddyactions

import (
	"context"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/buddynav"
)

// DMW 15 Dec: Lua's 2000 ms pull steps were refused as "local physics
// returned an invalid finite trajectory" (139 of 149 long steps, none
// written). The planner samples every 50 ms up to 2500 ms, but MoveBody
// still capped a trajectory at 24 samples, i.e. 1150 ms.
func TestBodyMovementWritesTheFullLongPress(t *testing.T) {
	for _, ms := range []uint32{1200, 2000, 2500} {
		s, f, _, ctx, advance := targetMovementFixture(t)
		s.bodyMotionPlan = func(_ context.Context, _ string, _ uint32, start buddynav.Point, _, _ float64, d time.Duration, _ bool) ([]buddynav.BodyMotionSample, error) {
			points := []buddynav.BodyMotionSample{{Point: start}}
			for at := 50 * time.Millisecond; at <= d; at += 50 * time.Millisecond {
				q := start
				q.X += float32(7 * at.Seconds())
				points = append(points, buddynav.BodyMotionSample{At: at, Point: q})
			}
			return points, nil
		}
		s.bodyMotionWait = func(_ context.Context, d time.Duration) error { advance(d); return nil }
		out, err := s.MoveBody(ctx, &actionsv1.BodyMovementRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, VisitId: 1, SequenceId: 7, DurationMs: ms})
		if err != nil {
			t.Fatal(ms, err)
		}
		if out.BodyMovement.Phase != "body_input_written" || !out.BodyMovement.TransportWritten || len(f.packets) == 0 {
			t.Fatalf("%d ms press refused: %v", ms, out.BodyMovement)
		}
	}
	if buddynav.BodyInputSampleLimit < 2+2500/50 {
		t.Fatal("limit below a full 2500 ms press", buddynav.BodyInputSampleLimit)
	}
}
