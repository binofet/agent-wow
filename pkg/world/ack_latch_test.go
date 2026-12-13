package world

import (
	"context"
	"strings"
	"testing"
	"time"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// Live b5aabd93, 2026-12-13 10:34-10:48, tank at (90,443) map 429, out of
// combat; also 2026-12-12 14:29 at (82,436). Every go_to was accepted and
// nothing moved until the client was restarted. The task's navReason read:
//
//	idle motion current prior report unavailable: body input report:
//	own_movement_rate_ack_pending report_pose=own_restricted_field
//
// A restricted own field arrived after the stationary STOP and a speed order
// followed it. The ACK needs a proven pose; gameplay movement, which would
// supply one, is fenced by the pending ACK.
func wedgedRateOrder(t *testing.T) (*bodyContinuitySession, *rateTestConn, movementinfo.Info, *time.Time) {
	t.Helper()
	c, conn, pos := rateTestSession(t, false)
	now := time.Now()
	c.e.latches.clock = func() time.Time { return now }
	if class, _ := c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x41, 0x40000000))); class != modcb.BodyUpdateSelfField {
		t.Fatal("fixture is not the live restricted-field class:", class)
	}
	c.observe(opcode.SMSGForceRunSpeedChange, rateTestOrder(99, opcode.SMSGForceRunSpeedChange, 41, 7))
	return c, conn, pos, &now
}

func TestRateAckLatchReproducesLiveRefusalThenHeals(t *testing.T) {
	c, conn, pos, now := wedgedRateOrder(t)
	count := len(conn.frames)
	if err := c.e.flushMovementRates(); err != nil {
		t.Fatal(err)
	}
	if len(conn.frames) != count || len(c.e.rates.pending) != 1 {
		t.Fatal("the order was answered before the bounded wait", c.e.rateAckDiagnostic())
	}
	_, detail := c.e.s.bodyInputReport(modsession.WithSelfBodyInput(context.Background()), "")
	if want := "own_movement_rate_ack_pending report_pose=own_restricted_field"; !strings.HasPrefix(detail, want) {
		t.Fatalf("fixture does not reproduce the live refusal:\n got %q\nwant prefix %q", detail, want)
	}
	// Just short of the bound nothing changes: an ordinary late proof still wins.
	*now = now.Add(ackResyncAfter - time.Millisecond)
	if err := c.e.flushMovementRates(); err != nil {
		t.Fatal(err)
	}
	if len(conn.frames) != count {
		t.Fatal("resynchronised before the bound")
	}
	*now = now.Add(time.Millisecond)
	if err := c.e.flushMovementRates(); err != nil {
		t.Fatal(err)
	}
	if len(c.e.rates.pending) != 0 || len(conn.frames) != count+1 {
		t.Fatal("the rate order stayed pending past the bounded wait", c.e.rateAckDiagnostic())
	}
	// The ACK carries the last frame this body wrote, not an invented point.
	checkRateTestACK(t, conn.frames[count], 41, 7, pos)
	if c.e.latches.resyncs != 1 || !strings.Contains(c.e.rateAckDiagnostic(), "resynced=1") {
		t.Fatal("the resynchronisation was not reported as a fact", c.e.rateAckDiagnostic())
	}
	if reason := c.e.s.bodyProof(context.Background(), c.e.transport.snapshot(), c.e.transport.snapshot()); reason == "own_movement_rate_ack_pending" {
		t.Fatal("gameplay is still fenced by an answered order")
	}
	if _, detail := c.e.s.bodyInputReport(modsession.WithSelfBodyInput(context.Background()), ""); strings.Contains(detail, "ack_pending") {
		t.Fatal("body input still reports a pending ACK:", detail)
	}
}

// An order that cannot be answered at all (here: no own frame is left to
// answer from) stops fencing gameplay after the second bound. It stays queued
// and is answered from the next frame the body writes.
func TestUnanswerableRateOrderReleasesGameplayAndIsAnsweredByNextFrame(t *testing.T) {
	c, conn, pos, now := wedgedRateOrder(t)
	c.e.lastWrittenPose = writtenPose{}
	c.e.s.mu.Lock()
	c.e.s.parsedOwnPose = nil
	c.e.s.mu.Unlock()
	count := len(conn.frames)
	for _, step := range []time.Duration{0, ackResyncAfter, ackLatchRelease - ackResyncAfter - time.Millisecond} {
		*now = now.Add(step)
		if err := c.e.flushMovementRates(); err != nil {
			t.Fatal(err)
		}
		c.e.s.mu.RLock()
		pending := c.e.s.bodyUpdates.ratePending
		c.e.s.mu.RUnlock()
		if !pending || len(conn.frames) != count {
			t.Fatal("released or answered before the bound", c.e.rateAckDiagnostic())
		}
	}
	*now = now.Add(time.Millisecond)
	if err := c.e.flushMovementRates(); err != nil {
		t.Fatal(err)
	}
	c.e.s.mu.RLock()
	pending := c.e.s.bodyUpdates.ratePending
	c.e.s.mu.RUnlock()
	if pending || len(c.e.rates.pending) != 1 || c.e.latches.releases != 1 {
		t.Fatal("an unanswerable order still fences gameplay, or lost custody", c.e.rateAckDiagnostic())
	}
	scope := c.e.transport.snapshot()
	if reason := c.e.s.bodyProof(context.Background(), scope, scope); reason != "" {
		t.Fatal("released latch still refuses an otherwise current body:", reason)
	}
	// The body moves again; that written frame answers the queued order.
	pos.X++
	wire, _ := movementinfo.MoverFrame(99, pos)
	ctx := modsession.WithBodyInput(modsession.WithWriteOrigin(context.Background(), modsession.WriteOrigin{MovementAttempt: strings.Repeat("b", 64)}))
	if _, _, err := c.e.writeContext(ctx, opcode.MSGMoveStop, wire, scope); err != nil {
		t.Fatal("released latch did not admit the next movement frame:", err)
	}
	count = len(conn.frames)
	if err := c.e.flushMovementRates(); err != nil {
		t.Fatal(err)
	}
	if len(c.e.rates.pending) != 0 || len(conn.frames) != count+1 {
		t.Fatal("queued order was not answered from the new frame", c.e.rateAckDiagnostic())
	}
	checkRateTestACK(t, conn.frames[count], 41, 7, pos)
	if c.e.latches.rate.released || !c.e.latches.rate.since.IsZero() {
		t.Fatal("latch did not reset after its order was answered")
	}
}

// The owner loop must wake by the clock: the packet that would otherwise
// trigger the flush may never arrive.
func TestHeldOrderSchedulesItsOwnWake(t *testing.T) {
	c, _, _, now := wedgedRateOrder(t)
	if err := c.e.flushMovementRates(); err != nil {
		t.Fatal(err)
	}
	if d, waiting := c.e.observeAckLatches(); !waiting || d != ackResyncAfter {
		t.Fatal("no wake scheduled for the resynchronisation bound", d, waiting)
	}
	c.e.lastWrittenPose = writtenPose{}
	c.e.s.mu.Lock()
	c.e.s.parsedOwnPose = nil
	c.e.s.mu.Unlock()
	*now = now.Add(ackResyncAfter)
	if d, waiting := c.e.observeAckLatches(); !waiting || d != ackLatchRelease-ackResyncAfter {
		t.Fatal("no wake scheduled for the release bound", d, waiting)
	}
	*now = now.Add(ackLatchRelease)
	if _, waiting := c.e.observeAckLatches(); waiting {
		t.Fatal("a released latch keeps the loop waking")
	}
}
