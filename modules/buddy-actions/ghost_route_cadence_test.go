package buddyactions

import (
	"context"
	"encoding/binary"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/behavior"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func writtenMoveX(t *testing.T, f *fakeSession, op uint32) []float32 {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	var xs []float32
	for _, p := range f.packets {
		if p.Opcode != op {
			continue
		}
		b := p.Payload
		i := 1
		for m := b[0]; m != 0; m &= m - 1 {
			i++
		}
		xs = append(xs, math.Float32frombits(binary.LittleEndian.Uint32(b[i+10:])))
	}
	return xs
}

// Live Dire Maul: the captain's Lua pressed approach_corpse about every
// 1.25s. Each leg wrote START, the 1s lease expired and STOP was written at the
// unchanged graveyard pose, so the ghost never left the graveyard while the
// route counted hundreds of "verified" legs. The pressed leg must advance
// between presses and STOP at the walked pose.
func TestGhostRouteAdvancesWhenLuaPressesSlowerThanCheckpointBound(t *testing.T) {
	s, f, advance := recoveryRig(t)
	tickDeathLua(t, s)
	ghostAt(f, 0)
	tickDeathLua(t, s)
	recoveryObserve(t, s, opcode.MSGCorpseQuery, corpseQueryFixture(0, 0, position{x: 60}))
	recoveryObserve(t, s, opcode.SMSGCorpseReclaimDelay, binary.LittleEndian.AppendUint32(nil, 0))
	raw, _ := recoveryPolicies.Load(s)
	vm := raw.(*behavior.Session)
	tuned := strings.Replace(deathPolicySource(t), "route_retry_ms=1000", "route_retry_ms=0", 1)
	if _, err := vm.Reload(context.Background(), tuned, vm.Status().Revision); err != nil {
		t.Fatal(err)
	}
	for range 6 {
		tickDeathLua(t, s)
		for range 5 { // 1.25s of native ticks before the next Lua press
			advance(250 * time.Millisecond)
			s.Tick(context.Background())
		}
	}
	stops := writtenMoveX(t, f, opcode.MSGMoveStop)
	if len(stops) == 0 || stops[len(stops)-1] < 15 || s.pos.x < 15 || stops[0] <= 0 {
		t.Fatal("slow Lua cadence left the ghost at its start pose", s.pos, stops, s.stateLocked())
	}
	for _, x := range writtenMoveX(t, f, opcode.MSGMoveHeartbeat) {
		if x < 0 || x > 60 {
			t.Fatal("checkpoint left the verified route", x)
		}
	}
}
