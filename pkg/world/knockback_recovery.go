package world

import (
	"context"
	"time"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// A forced flight that has neither landed nor can still advance must not leave
// the body airborne for the rest of the session. A refused frame, a held ROOT
// ACK or an absent contact measurement each end the measured continuation
// without a terminal frame; the realm then rejects every later cast and walk.
const (
	// Without a measured contact the flight's own duration is unknown. Real
	// knockbacks land well inside this bound.
	knockbackUnmeasuredRecovery = 4 * time.Second
	// Grace after a measured contact before the stalled flight is recovered.
	knockbackLandingGrace = 750 * time.Millisecond
)

type knockbackRecoveryKey struct{}

func (e *engine) armKnockbackRecovery(k *knockbackMotion) {
	if k == nil || k.finished && k.landed != nil {
		k.recoverAt = nil
		return
	}
	due := knockbackUnmeasuredRecovery
	if k.contact != nil {
		due = time.Duration(k.contact.Time)*time.Millisecond + knockbackLandingGrace
	}
	k.recoverAt = time.After(max(0, time.Until(k.start.Add(due))))
}

// The terminal frame is the measured contact when known, otherwise the proven
// ground origin the realm acknowledged at launch. It carries the latest root
// mode ordered for this body so World and the realm agree on that mode. A body
// that died in the air lands too, as a client corpse does; the realm roots it.
// This is a new terminal frame, never a replay of an unknown or refused write.
func (e *engine) recoverStalledKnockback() error {
	k := e.impulse
	if k == nil || k.source.GetOpcode() != opcode.SMSGMoveKnockBack || k.landed != nil {
		return nil
	}
	k.recoverAt = nil
	due := knockbackUnmeasuredRecovery
	if k.contact != nil {
		due = time.Duration(k.contact.Time)*time.Millisecond + knockbackLandingGrace
	}
	if age := time.Since(k.start); age < due {
		e.armKnockbackRecovery(k)
		return nil
	}
	if !k.finished && k.next != nil {
		// The measured continuation is still scheduled; let it land.
		k.recoverAt = time.After(knockbackLandingGrace)
		return nil
	}
	reason := e.knockbackRecoveryRefusal(k)
	if reason != "" {
		e.s.logger.Debug("stalled knockback landing deferred", "reason", reason)
		if reason == "client_control_disabled" || reason == "scoped_write_unavailable" {
			k.recoverAt = time.After(knockbackLandingGrace)
		}
		return nil
	}
	var i movementinfo.Info
	if k.contact != nil {
		i = *k.contact
	} else {
		i = k.launch
		i.Flags = 0
		i.JumpPresent = false
		i.Jump = movementinfo.Jump{}
	}
	elapsed := time.Since(k.start).Milliseconds()
	i.FallTime = uint32(min(elapsed, int64(^uint32(0))))
	op := uint32(opcode.MSGMoveFallLand)
	if i.PitchPresent {
		i.FallTime = 0
		op = opcode.MSGMoveStartSwim
	}
	i.Flags &^= 0x1ff | 0x800 | 0x1000 | 0x2000 | 0x4000
	if k.rootOrdered {
		i.Flags |= 0x800
	}
	i.Time = e.timestamp()
	wire, err := movementinfo.MoverFrame(k.source.TransportScope.SelfGuid, i)
	if err != nil {
		return err
	}
	k.finished, k.next = true, nil
	scope := e.transport.snapshot()
	ctx := context.WithValue(modsession.WithSelfBodyInput(context.Background()), knockbackRecoveryKey{}, k)
	_, _, err = e.writeContext(ctx, op, wire, scope)
	if err != nil {
		if modcb.PacketWasNotDispatched(err) {
			k.recoverAt = time.After(knockbackLandingGrace)
			e.s.logger.Debug("stalled knockback landing deferred", "reason", err.Error())
			return nil
		}
		return err
	}
	e.s.logger.Info("stalled knockback landed", "measured_contact", k.contact != nil, "rooted", k.rootOrdered, "age_ms", elapsed)
	k.lastScope = e.transport.snapshot()
	k.rooted = k.rootOrdered
	land := &modv1.WorldPacket{Opcode: op, Payload: wire, TransportScope: k.lastScope}
	e.s.mu.Lock()
	if r := e.s.motionReports(k.source); r.order == k.source {
		r.land = land
	}
	e.s.mu.Unlock()
	k.landed = land
	return nil
}

func (e *engine) knockbackRecoveryRefusal(k *knockbackMotion) string {
	switch {
	case !e.scopedWriteAvailable(context.Background()):
		return "scoped_write_unavailable"
	case !sameBodyScope(k.source.GetTransportScope(), e.transport.scope):
		return "body_or_visit_changed"
	case e.selfControlDisabled:
		return "client_control_disabled"
	case e.taxiBody.active() || e.transport.scope.GetSplineActive():
		return "server_spline_owns_body"
	case e.rates.entered || e.rates.overflow:
		return "rate_ack_pending"
	}
	return ""
}

// Track the facts the recovery needs from orders the core already reads.
func (e *engine) observeKnockbackRecoveryFacts(op uint16, body []byte) {
	self := e.transport.scope.GetSelfGuid()
	switch op {
	case opcode.SMSGClientControlUpdate:
		guid, n := movementinfo.CanonicalMover(body)
		if guid == self && guid != 0 && n != 0 && len(body) == n+1 && body[n] <= 1 {
			e.selfControlDisabled = body[n] == 0
			e.observeSelfSplineControl(e.selfControlDisabled)
		}
	case opcode.SMSGForceMoveRoot, opcode.SMSGForceMoveUnroot:
		guid, n := movementinfo.CanonicalMover(body)
		if k := e.impulse; k != nil && guid == self && guid != 0 && n+4 == len(body) {
			k.rootOrdered = op == opcode.SMSGForceMoveRoot
		}
	case opcode.SMSGLoginVerifyWorld, opcode.SMSGNewWorld:
		e.selfControlDisabled = false
	}
}

func (e *engine) reserveKnockbackRecovery(k *knockbackMotion, requested *modv1.TransportScope) error {
	if e.impulse != k || k.landed != nil || !k.finished || e.knockbackRecoveryRefusal(k) != "" || !sameBodyScope(requested, e.transport.scope) {
		return modcb.PacketNotDispatchedError("stalled knockback recovery source changed")
	}
	return nil
}
