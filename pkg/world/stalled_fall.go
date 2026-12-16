package world

import (
	"context"
	"time"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementflags"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// A body this client controls is never left falling with nothing advancing
// the fall. Every fall this client writes advances in samples well under this
// bound. A falling frame that stays the body's latest own frame for longer is
// stalled: an interrupted writer, or a reconnect whose create block carries
// the airborne frame the realm kept for this Player (live DMW 2026-12-15:
// after a jump stopped mid-air, the tank's own frames read forward+falling
// through a client restart, and every realm order and gameplay move was
// refused until a GM teleport).
//
// A real client completes such a fall and reports the landing. This writes
// that one terminal frame at the body's own latest pose. It is the same rule
// as the stalled knockback recovery and makes no gameplay choice: Lua decides
// every later step from the landed body.
const stalledFallGrace = 1500 * time.Millisecond

// MOVEMENTFLAG_FALLING.
const stalledFallingFlag = 0x1000

type stalledFall struct {
	source *modv1.WorldPacket
	since  time.Time
}

type stalledFallKey struct{}

// stalledFallSource returns the body's latest own frame when it is a plain fall
// (falling, optionally forward, passive modifiers only) that only this client
// could complete.
func (e *engine) stalledFallSource() (*modv1.WorldPacket, movementinfo.Info, bool) {
	scope := e.transport.scope
	if !e.scopedWriteAvailable(context.Background()) || !scope.GetVisitBound() || scope.GetSplineActive() ||
		e.selfControlDisabled || e.taxiBody.active() || e.pendingPlacement != nil || e.impulse != nil && !e.impulse.finished ||
		e.impulse != nil && e.impulse.landed == nil || e.rates.entered || e.rates.overflow {
		return nil, movementinfo.Info{}, false
	}
	e.s.mu.RLock()
	source := e.lastWrittenPose.packet
	if !sameBodyScope(source.GetTransportScope(), scope) {
		source = nil
	}
	if p := e.s.parsedOwnPose; sameBodyScope(p.GetTransportScope(), scope) &&
		(source == nil || p.TransportScope.MotionRevision > source.TransportScope.MotionRevision) {
		source = p
	}
	e.s.mu.RUnlock()
	if source == nil {
		return nil, movementinfo.Info{}, false
	}
	i, ok := movementinfo.OwnFrame(source.Payload, scope.GetSelfGuid())
	if !ok || !i.AllFinite() || i.TransportPresent || i.PitchPresent || i.SplineElevationPresent || i.ExtraFlags != 0 ||
		i.Flags&stalledFallingFlag == 0 || i.Flags&^(stalledFallingFlag|1|movementflags.PassiveModifiers) != 0 {
		return nil, movementinfo.Info{}, false
	}
	return source, i, true
}

// stalledFallDelay tracks the current stalled source and returns when it is
// due. A new own frame restarts the bound.
func (e *engine) stalledFallDelay(now time.Time) (time.Duration, bool) {
	source, _, ok := e.stalledFallSource()
	if !ok {
		e.fall = stalledFall{}
		return 0, false
	}
	if e.fall.source != source {
		e.fall = stalledFall{source: source, since: now}
	}
	return max(time.Millisecond, e.fall.since.Add(stalledFallGrace).Sub(now)), true
}

func (e *engine) landStalledFall() error {
	now := time.Now()
	source, i, ok := e.stalledFallSource()
	if !ok || e.fall.source != source || now.Sub(e.fall.since) < stalledFallGrace {
		return nil
	}
	elapsed := uint64(i.FallTime) + uint64(now.Sub(e.fall.since)/time.Millisecond)
	i.FallTime = uint32(min(elapsed, uint64(^uint32(0))))
	i.Flags &^= stalledFallingFlag | 1
	i.JumpPresent, i.Jump = false, movementinfo.Jump{}
	i.Time = e.timestamp()
	wire, err := movementinfo.MoverFrame(e.transport.scope.GetSelfGuid(), i)
	if err != nil {
		return err
	}
	received := source == e.s.parsedOwnPose
	ctx := context.WithValue(modsession.WithSelfBodyInput(context.Background()), stalledFallKey{}, source)
	_, _, err = e.writeContext(ctx, opcode.MSGMoveFallLand, wire, e.transport.snapshot())
	if err != nil {
		if modcb.PacketWasNotDispatched(err) {
			e.fall.since = now
			e.s.logger.Debug("stalled fall landing deferred", "reason", err.Error())
			return nil
		}
		return err
	}
	e.fall = stalledFall{}
	e.s.logger.Info("stalled fall landed", "received_source", received, "fall_ms", i.FallTime)
	if received {
		// World retains the realm's airborne frame for this body. The same
		// report that settles a knockback lets it adopt this landing.
		land := &modv1.WorldPacket{Opcode: opcode.MSGMoveFallLand, Payload: wire, TransportScope: e.transport.snapshot()}
		e.s.mu.Lock()
		e.s.knockbackReports = knockbackReports{order: source, land: land}
		e.s.mu.Unlock()
	}
	return nil
}

func (e *engine) reserveStalledFall(source *modv1.WorldPacket, requested *modv1.TransportScope) error {
	current, _, ok := e.stalledFallSource()
	if !ok || current != source || !sameBodyScope(requested, e.transport.scope) {
		return modcb.PacketNotDispatchedError("stalled fall source changed")
	}
	return nil
}
