package buddyactions

import (
	"context"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// Yard-spaced samples on a straight run are not corners. Stopping at each one
// capped travel at one sample per checkpoint, under half a ghost's speed.
func TestStraightRunIsNotACorner(t *testing.T) {
	a, b := position{x: 0, y: 0, z: 0}, position{x: 1, y: 0, z: 0}
	if !straightThrough(a, b, position{x: 2, y: 0.01, z: 0}) {
		t.Fatal("a straight continuation was treated as a corner")
	}
	if straightThrough(a, b, position{x: 2, y: 0.2, z: 0}) {
		t.Fatal("an 11 degree turn was walked through")
	}
	if straightThrough(a, b, position{x: 2, y: 0, z: 0.3}) {
		t.Fatal("a change of slope was walked through")
	}
	if straightThrough(a, b, b) {
		t.Fatal("a repeated sample has no heading")
	}
}

// The first version of the straight-run rule compared the already moved
// position with its own target and so still stopped at every sample: a live
// ghost kept walking 4.9 yd/s at a 10.5 yd/s run speed. Drive the real step.
func TestMovingStepCoversItsFullDistanceAlongAStraightSampledRoute(t *testing.T) {
	s, f, advance := rig(t)
	path := make([]position, 0, 12)
	for x := float32(1); x <= 12; x++ {
		path = append(path, position{x: x})
	}
	s.pos, s.posKnown, s.posAt, s.state.Moving = position{}, true, s.now(), true
	s.posMap, s.positionRevision = f.world.Self.MapId, f.world.Self.PositionRevision
	advance(200 * time.Millisecond)
	index := 0
	speed := float64(f.world.Self.RunSpeed)
	want := float32(speed * 0.2)
	if ok, why := s.navigationStepResultLocked(context.Background(), path, &index, finite, speed, true); !ok {
		t.Fatal("step refused: ", why, s.stateLocked())
	}
	if countOpcode(f, opcode.MSGMoveHeartbeat) != 1 || s.pos.x < want-0.05 || s.pos.x > want+0.05 || want < 1.2 {
		t.Fatal("a 0.2 s step must cover speed x 0.2 s of a straight yard-sampled route, got ", s.pos.x, " want ", want, index)
	}
	// A real corner still ends the packet at the corner sample.
	corner := []position{{x: s.pos.x + 1}, {x: s.pos.x + 1, y: 5}}
	advance(200 * time.Millisecond)
	index = 0
	start := s.pos.x
	if ok, why := s.navigationStepResultLocked(context.Background(), corner, &index, finite, speed, true); !ok {
		t.Fatal("corner step refused: ", why)
	}
	if s.pos.x != start+1 || s.pos.y != 0 || index != 1 {
		t.Fatal("the packet cut the corner: ", s.pos, index)
	}
}
