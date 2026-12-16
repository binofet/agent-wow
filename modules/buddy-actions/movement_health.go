package buddyactions

import (
	"context"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
)

// readMovementHealth reads the session's own-movement diagnostic snapshot for
// the encounter observation. Unavailable is reported as known=false, never as
// a healthy body.
func (s *Service) readMovementHealth(ctx context.Context) *actionsv1.SelfMovementHealth {
	if s.session == nil {
		return nil
	}
	call, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	h, err := modcb.ReadMovementHealth(call, s.session)
	if err != nil || !h.Known {
		return nil
	}
	return movementHealthView(h)
}

func movementHealthView(h modcb.MovementHealth) *actionsv1.SelfMovementHealth {
	out := &actionsv1.SelfMovementHealth{Known: true, AckSource: h.AckSource, AckResyncs: h.AckResyncs, AckReleases: h.AckReleases,
		OwnFlagsKnown: h.OwnFlagsKnown, OwnFlags: h.OwnFlags, OwnFrameSource: h.OwnFrameSource, OwnFalling: h.OwnFalling,
		OwnFallingMs: h.OwnFallingMs, KnockbackUnlanded: h.KnockbackUnlanded}
	for _, o := range h.Orders {
		out.HeldOrders = append(out.HeldOrders, &actionsv1.HeldMovementOrder{Kind: o.Kind, Pending: uint32(o.Pending), HeldMs: o.HeldMs, Released: o.Released})
	}
	return out
}
