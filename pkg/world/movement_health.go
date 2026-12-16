package world

import (
	"time"

	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
)

const ownFallingFlag = 0x1000

// movementHealthState is owner-loop bookkeeping behind the published
// MovementHealth snapshot; only the physical owner loop touches it.
type movementHealthState struct {
	fallingFrame *modv1.WorldPacket
	fallingSince time.Time
}

// publishMovementHealth records the facts a policy needs to notice and repair
// its own stuck movement state (DMW rows 13 and 14, 15 Dec 2026): realm
// movement orders the client has not answered, the latest own frame's flags,
// and how long that frame has said "falling". Observation only: publishing
// never answers, releases or changes an order, a frame or a fence.
func (e *engine) publishMovementHealth(now time.Time) {
	if e.s == nil {
		return
	}
	h := modsession.MovementHealth{Known: true, AckResyncs: e.latches.resyncs, AckReleases: e.latches.releases, KnockbackUnlanded: e.impulse != nil}
	pending := false
	for _, row := range []struct {
		kind  string
		count int
		latch ackLatch
	}{
		{"movement_rate", len(e.rates.pending), e.latches.rate},
		{"can_fly", len(e.canFly.pending), e.latches.canFly},
		{"water_walk", len(e.waterWalk.pending), e.latches.waterWalk},
	} {
		if row.count == 0 {
			continue
		}
		pending = true
		o := modsession.HeldOrder{Kind: row.kind, Pending: row.count, Released: row.latch.released}
		if !row.latch.since.IsZero() && now.After(row.latch.since) {
			o.HeldMs = uint64(now.Sub(row.latch.since) / time.Millisecond)
		}
		h.Orders = append(h.Orders, o)
	}
	if pending {
		_, _, h.AckSource = e.rateBodySourceReason()
	}
	e.s.mu.Lock()
	defer e.s.mu.Unlock()
	scope := e.s.transportScopeSnapshot
	if scope != nil {
		h.VisitRevision = scope.VisitRevision
	}
	frame, source := e.latestOwnFrameLocked(scope)
	if frame != nil {
		if i, ok := movementinfo.OwnFrame(frame.Payload, scope.SelfGuid); ok {
			h.OwnFlagsKnown, h.OwnFlags, h.OwnFrameSource = true, i.Flags, source
			h.OwnFalling = i.Flags&ownFallingFlag != 0
		}
	}
	if !h.OwnFalling {
		e.health = movementHealthState{}
	} else {
		if e.health.fallingFrame != frame {
			// A new falling frame (an advancing fall) restarts nothing: the
			// body is still airborne. Only the first falling frame starts it.
			if e.health.fallingSince.IsZero() {
				e.health.fallingSince = now
			}
			e.health.fallingFrame = frame
		}
		h.OwnFallingMs = uint64(now.Sub(e.health.fallingSince) / time.Millisecond)
	}
	e.s.movementHealth, e.s.movementHealthAt, e.s.movementHealthClock = h, now, e.latches.now
}

// The newer of the last frame this visit wrote and the last own frame the
// realm sent us, in the current body scope.
func (e *engine) latestOwnFrameLocked(scope *modv1.TransportScope) (*modv1.WorldPacket, string) {
	if scope == nil || scope.SelfGuid == 0 {
		return nil, ""
	}
	written := e.lastWrittenPose.packet
	if written != nil && !sameBodyScope(written.TransportScope, scope) {
		written = nil
	}
	received := e.s.parsedOwnPose
	if received != nil && !sameBodyScope(received.TransportScope, scope) {
		received = nil
	}
	switch {
	case received != nil && (written == nil || received.TransportScope.MotionRevision >= written.TransportScope.MotionRevision):
		return received, "received"
	case written != nil:
		return written, "written"
	}
	return nil, ""
}

// MovementHealth is the latest published snapshot; Known is false before the
// owner loop has published one.
func (s *Session) MovementHealth() modsession.MovementHealth {
	s.mu.RLock()
	defer s.mu.RUnlock()
	h := s.movementHealth
	h.Orders = append([]modsession.HeldOrder(nil), h.Orders...)
	// The owner loop publishes on each latch observation; between two
	// publications the held and falling ages keep running.
	if !s.movementHealthAt.IsZero() && s.movementHealthClock != nil {
		if since := s.movementHealthClock().Sub(s.movementHealthAt); since > 0 {
			elapsed := uint64(since / time.Millisecond)
			for i := range h.Orders {
				h.Orders[i].HeldMs += elapsed
			}
			if h.OwnFalling {
				h.OwnFallingMs += elapsed
			}
		}
	}
	return h
}
