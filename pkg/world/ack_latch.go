package world

import (
	"fmt"
	"time"
)

// A realm movement order (speed, can-fly, water-walk) is answered from a
// measured own frame. When no frame can be proven the order stays queued, and
// while it is queued bodyProofLocked refuses every gameplay movement. Nothing
// then writes a new frame, so the order can never be answered: the body stands
// still until the connection is replaced (live 2026-12-12 and 2026-12-13,
// "own_movement_rate_ack_pending report_pose=own_restricted_field").
//
// A real client is authoritative for its own position and answers these orders
// at once. The latch therefore heals itself in two bounded steps:
//
//  1. after ackResyncAfter a speed order is answered from the latest own frame
//     this visit actually wrote or received, without the stationary pose proof;
//  2. after ackLatchRelease an order that still cannot be answered stops
//     fencing gameplay movement. It stays queued and is answered from the next
//     frame the body writes.
//
// Both are reported as facts in rateAckDiagnostic and the session log.
const (
	ackResyncAfter  = 2 * time.Second
	ackLatchRelease = 5 * time.Second
)

type ackLatch struct {
	since    time.Time
	released bool
}

type ackLatches struct {
	rate, canFly, waterWalk ackLatch
	resyncs                 uint64
	releases                uint64
	clock                   func() time.Time
}

func (l *ackLatches) now() time.Time {
	if l.clock != nil {
		return l.clock()
	}
	return time.Now()
}

func (l *ackLatch) observe(pending bool, now time.Time) (changed, newlyReleased bool) {
	if !pending {
		changed = l.released
		*l = ackLatch{}
		return changed, false
	}
	if l.since.IsZero() {
		l.since = now
	}
	if !l.released && now.Sub(l.since) >= ackLatchRelease {
		l.released = true
		return true, true
	}
	return false, false
}

func (l *ackLatch) resyncDue(now time.Time) bool {
	return !l.since.IsZero() && now.Sub(l.since) >= ackResyncAfter
}

// Call from the physical owner loop after each flush. The returned delay is
// the next moment a held order changes state without any inbound packet.
func (e *engine) observeAckLatches() (time.Duration, bool) {
	now := e.latches.now()
	changed := false
	for _, row := range []struct {
		latch   *ackLatch
		pending bool
		name    string
	}{
		{&e.latches.rate, len(e.rates.pending) != 0, "movement_rate"},
		{&e.latches.canFly, len(e.canFly.pending) != 0, "can_fly"},
		{&e.latches.waterWalk, len(e.waterWalk.pending) != 0, "water_walk"},
	} {
		c, released := row.latch.observe(row.pending, now)
		changed = changed || c
		if released {
			e.latches.releases++
			if e.s != nil && e.s.logger != nil {
				e.s.logger.Warn("realm movement order still unanswered; gameplay movement is no longer held for it",
					"order", row.name, "held", now.Sub(row.latch.since).String(), "rate_ack", e.rateAckDiagnostic())
			}
		}
	}
	if changed {
		e.publishTransportScope()
	}
	e.publishMovementHealth(now)
	var next time.Duration
	wait := false
	for _, l := range []*ackLatch{&e.latches.rate, &e.latches.canFly, &e.latches.waterWalk} {
		if l.since.IsZero() || l.released {
			continue
		}
		due := l.since.Add(ackLatchRelease)
		if l == &e.latches.rate && !l.resyncDue(now) {
			due = l.since.Add(ackResyncAfter)
		}
		if d := due.Sub(now); !wait || d < next {
			next, wait = d, true
		}
	}
	if wait && next < time.Millisecond {
		next = time.Millisecond
	}
	return next, wait
}

func (l *ackLatches) diagnostic() string {
	if l.resyncs == 0 && l.releases == 0 {
		return ""
	}
	return fmt.Sprintf(" resynced=%d released=%d", l.resyncs, l.releases)
}
