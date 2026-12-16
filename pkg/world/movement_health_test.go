package world

import (
	"testing"
	"time"

	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
)

// DMW row 14 (tank, 15 Dec 20:23): a force speed change arrived while the
// body's newest own frame was an airborne jump. The order could not be
// answered (source jump_present), the latch released it after 5 s, and the
// body kept flags 0x1001 with nothing in Lua's observation saying why. The
// health snapshot now names each fact, and publishing changes none of them.
func TestMovementHealthReportsTheHeldOrderAndTheStuckFall(t *testing.T) {
	c, conn, pos, now := wedgedRateOrder(t)
	airborne := pos
	airborne.Flags, airborne.FallTime, airborne.JumpPresent = 0x1001, 250, true
	airborne.Jump = movementinfo.Jump{Velocity: -7.9, SinAngle: 0, CosAngle: 1, XYSpeed: 7}
	wire, err := movementinfo.MoverFrame(99, airborne)
	if err != nil {
		t.Fatal(err)
	}
	scope := c.e.transport.snapshot()
	c.e.lastWrittenPose = writtenPose{packet: &modv1.WorldPacket{Payload: wire, TransportScope: cloneTransportScope(scope)}, at: *now}
	c.e.s.mu.Lock()
	c.e.s.parsedOwnPose = nil
	c.e.s.mu.Unlock()
	count := len(conn.frames)
	for _, step := range []time.Duration{0, ackResyncAfter, ackLatchRelease - ackResyncAfter} {
		*now = now.Add(step)
		if err := c.e.flushMovementRates(); err != nil {
			t.Fatal(err)
		}
	}
	h := c.e.s.MovementHealth()
	if !h.Known || len(h.Orders) != 1 || h.Orders[0].Kind != "movement_rate" || h.Orders[0].Pending != 1 || !h.Orders[0].Released ||
		h.Orders[0].HeldMs != uint64(ackLatchRelease/time.Millisecond) {
		t.Fatalf("held order not reported: %+v", h)
	}
	if h.AckSource == "" || h.AckReleases != 1 {
		t.Fatalf("why the order is unanswered was not reported: %+v (%s)", h, c.e.rateAckDiagnostic())
	}
	if !h.OwnFlagsKnown || h.OwnFlags != 0x1001 || !h.OwnFalling || h.OwnFrameSource != "written" ||
		h.OwnFallingMs != uint64(ackLatchRelease/time.Millisecond) {
		t.Fatalf("stuck fall not reported: %+v", h)
	}
	if h.VisitRevision != scope.VisitRevision || h.KnockbackUnlanded {
		t.Fatalf("scope facts: %+v", h)
	}
	// Between owner-loop publications the ages keep running on read.
	*now = now.Add(700 * time.Millisecond)
	if later := c.e.s.MovementHealth(); later.Orders[0].HeldMs != h.Orders[0].HeldMs+700 || later.OwnFallingMs != h.OwnFallingMs+700 {
		t.Fatalf("ages froze between publications: %+v", later)
	}
	// Observation only: nothing was answered, released early or written.
	if len(conn.frames) != count || len(c.e.rates.pending) != 1 {
		t.Fatal("publishing health changed the order", c.e.rateAckDiagnostic())
	}
	// The order is answered from a new grounded frame; health then clears.
	pos.X++
	ground, _ := movementinfo.MoverFrame(99, pos)
	c.e.lastWrittenPose = writtenPose{packet: &modv1.WorldPacket{Payload: ground, TransportScope: cloneTransportScope(scope)}, at: *now}
	*now = now.Add(time.Millisecond)
	if err := c.e.flushMovementRates(); err != nil {
		t.Fatal(err)
	}
	h = c.e.s.MovementHealth()
	if len(c.e.rates.pending) == 0 && (len(h.Orders) != 0 || h.AckSource != "") {
		t.Fatalf("answered order still reported: %+v", h)
	}
	if h.OwnFalling || h.OwnFallingMs != 0 || h.OwnFlags != 0 {
		t.Fatalf("grounded frame still reported falling: %+v", h)
	}
}
