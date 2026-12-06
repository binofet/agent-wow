package world

import (
	"context"
	"encoding/binary"
	"time"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

type knockbackRootKey struct{}

// This is one received protocol order owned by the original forced impulse.
// It supplies neither a gameplay pose nor a new landing measurement.
type knockbackRootControl struct {
	op          uint16
	body        []byte
	scope       *modv1.TransportScope
	at          time.Time
	entered     bool
	writtenFrom *modv1.TransportScope
	landing     *modv1.WorldPacket
}

// The owner retains the exact successful terminal write, never a measured-only
// contact or a report from an earlier/replaced impulse. No pose clock is reset.
func (e *engine) knockbackLandingCurrent(k *knockbackMotion) bool {
	if e.impulse != k || !k.finished || k.landed == nil || !proto.Equal(e.ownMovementReport, k.landed) || !sameBodyScope(k.landed.TransportScope, e.transport.scope) {
		return false
	}
	e.s.mu.RLock()
	defer e.s.mu.RUnlock()
	r := e.s.motionReports(k.source)
	return r.order == k.source && r.land == k.landed
}

func (e *engine) knockbackRootSource(op uint16, body []byte, at time.Time) *knockbackMotion {
	if op != opcode.SMSGForceMoveRoot && op != opcode.SMSGForceMoveUnroot {
		return nil
	}
	k := e.impulse
	if k == nil || k.finished && !e.knockbackLandingCurrent(k) || k.root != nil || k.firstFallFrame || k.source.GetOpcode() != opcode.SMSGMoveKnockBack || at.IsZero() || k.receivedAt.IsZero() || at.Before(k.receivedAt) || e.rates.entered || e.rates.overflow || e.transport.exhausted || e.taxiBody.active() {
		return nil
	}
	guid, n := movementinfo.CanonicalMover(body)
	order, err := movementinfo.DecodeKnockback(k.source.Payload)
	if err != nil || guid == 0 || guid != k.source.TransportScope.SelfGuid || n+4 != len(body) || int32(binary.LittleEndian.Uint32(body[n:])-order.Counter) <= 0 {
		return nil
	}
	ctx := modsession.WithSelfBodyInput(context.Background())
	if !e.s.protocolKnockbackPoseCurrent(ctx, k.lastScope, e.transport.scope) {
		return nil
	}
	return k
}

func (e *engine) knockbackRootCurrent(k *knockbackMotion, r *knockbackRootControl, requested *modv1.TransportScope) bool {
	if e.impulse != k || k.finished != (r.landing != nil) || r.landing != nil && (!e.knockbackLandingCurrent(k) || r.landing != k.landed) || k.root != r || r.entered || k.contact == nil || e.transport.exhausted || e.rates.entered || e.rates.overflow || e.taxiBody.active() || !proto.Equal(requested, r.scope) {
		return false
	}
	return e.s.protocolKnockbackPoseCurrent(modsession.WithSelfBodyInput(context.Background()), r.scope, e.transport.scope)
}

func (e *engine) writeKnockbackRoot(k *knockbackMotion) error {
	r := k.root
	if r == nil || r.entered || k.contact == nil {
		return nil
	}
	if !e.knockbackRootCurrent(k, r, r.scope) {
		return nil
	}
	// The received clock and the launch share the session's wrapping clock.
	// Advancing the already measured impulse is not a received position sample.
	clock := uint32(r.at.Sub(e.s.started) / time.Millisecond)
	delta := clock - k.launch.Time
	// A queued order can predate a later physical heartbeat. Its mode change
	// must not rewind that heartbeat's phase or turn its pose into a new sample.
	age := max(time.Since(k.start).Truncate(time.Millisecond), k.lastAge)
	if delta <= 1<<31-1 {
		age = max(age, time.Duration(delta)*time.Millisecond)
	}
	age = min(age, time.Duration(k.contact.Time)*time.Millisecond)
	i := k.airborne(age)
	if r.landing != nil {
		var ok bool
		i, ok = movementinfo.OwnFrame(r.landing.Payload, r.scope.SelfGuid)
		if !ok {
			return nil
		}
	}
	i.Flags &^= 0x1ff
	replyOp := uint32(opcode.CMSGForceMoveRootAck)
	if r.op == opcode.SMSGForceMoveRoot {
		i.Flags |= 0x800
	} else {
		i.Flags &^= 0x800
		replyOp = opcode.CMSGForceMoveUnrootAck
	}
	i.Time = k.launch.Time + uint32(age.Milliseconds())
	if r.landing != nil {
		i.Time = e.timestamp()
	}
	wire, err := movementinfo.MoverFrame(r.scope.SelfGuid, i)
	if err != nil {
		return err
	}
	_, n := movementinfo.CanonicalMover(wire)
	info := wire[n:]
	reply := append(append([]byte(nil), r.body...), info...)
	ctx := context.WithValue(context.Background(), knockbackRootKey{}, r)
	_, _, err = e.writeContext(ctx, replyOp, reply, r.scope)
	if err != nil {
		if modcb.PacketWasNotDispatched(err) {
			return nil
		}
		return err // entered stays latched, including a partial/unknown write
	}
	e.rootControlWritten(r.op, r.writtenFrom, info)
	k.lastScope, k.lastAge, k.rooted = e.transport.snapshot(), age, r.op == opcode.SMSGForceMoveRoot
	if plainMovementInfo(info) {
		e.movement.info = append([]byte(nil), info...)
	}
	k.root = nil
	return nil
}
