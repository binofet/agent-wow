package buddyactions

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// A long corpse run is verified as short legs. The ghost used to stop at the
// end of every leg while the next was planned (47 stops in one live run). The
// next leg is now verified from the current leg's end and joined on while the
// ghost is still walking.
func TestGhostWalksConsecutiveVerifiedLegsWithoutStoppingBetweenThem(t *testing.T) {
	s, f, advance := recoveryRig(t)
	tickDeathLua(t, s)
	ghostAt(f, 0)
	tickDeathLua(t, s)
	recoveryObserve(t, s, opcode.MSGCorpseQuery, corpseQueryFixture(0, 0, position{x: 120}))
	s.navDataDir = "synthetic-verified-ghost-route"
	legs := 0
	s.planRecoveryPath = func(ctx context.Context, root string, mapID uint32, from, to position, arrival float64) ([]position, error) {
		legs++
		// One verified eight yard leg toward the corpse at a time.
		step := float32(math.Min(8, float64(to.x-from.x)))
		path := []position{from}
		for d := float32(1); d < step; d++ {
			path = append(path, position{x: from.x + d, y: from.y, z: from.z})
		}
		return append(path, position{x: from.x + step, y: from.y, z: from.z}), nil
	}
	for i := 0; i < 60 && s.pos.x < 60; i++ {
		tickDeathLua(t, s)
		advance(200 * time.Millisecond)
		s.Tick(context.Background())
	}
	if s.pos.x < 60 || legs < 5 {
		t.Fatal("the ghost did not walk several legs: ", s.pos, legs, s.stateLocked())
	}
	if countOpcode(f, opcode.MSGMoveStop) != 0 || countOpcode(f, opcode.MSGMoveStartForward) != 1 {
		t.Fatal("the ghost stopped between verified legs: stops ", countOpcode(f, opcode.MSGMoveStop), " starts ", countOpcode(f, opcode.MSGMoveStartForward))
	}
}
