package world

import (
	"context"
	"strings"

	"github.com/agent-wow/agent-wow/pkg/buddynav"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementflags"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

// A portal's STOP must still belong to the exact observed source visit when
// the owner loop writes it. World/Actions queues can lag a same-map entry.
// Legacy unscoped STOP remains available through its existing path.
func (e *engine) reserveGameplayPacket(ctx context.Context, op uint32, body []byte, requested *modv1.TransportScope, prior *modv1.WorldPacket) error {
	if k, ok := ctx.Value(knockbackRecoveryKey{}).(*knockbackMotion); ok {
		return e.reserveKnockbackRecovery(k, requested)
	}
	if source, ok := ctx.Value(stalledFallKey{}).(*modv1.WorldPacket); ok {
		return e.reserveStalledFall(source, requested)
	}
	if r, ok := ctx.Value(selfSplineKey{}).(*selfSplineRecovery); ok {
		if op != opcode.MSGMoveStop {
			return modcb.PacketNotDispatchedError("stalled self spline recovery writes only its terminal STOP")
		}
		return e.reserveSelfSplineRecovery(r, requested)
	}
	if r, ok := ctx.Value(knockbackRootKey{}).(*knockbackRootControl); ok {
		k := e.impulse
		if k == nil || !e.knockbackRootCurrent(k, r, requested) ||
			(op != opcode.CMSGForceMoveRootAck || r.op != opcode.SMSGForceMoveRoot) && (op != opcode.CMSGForceMoveUnrootAck || r.op != opcode.SMSGForceMoveUnroot) {
			return modcb.PacketNotDispatchedError("forced root acknowledgement source changed")
		}
		r.entered = true
		r.writtenFrom = e.transport.snapshot()
		return nil
	}
	if gift, valid, supplied := modcb.IncomingPartyGift(ctx); supplied {
		if !valid || !gift.Allows(op, body) || !sameTransferVisit(e.transport.scope, requested) ||
			gift.Partner == requested.GetSelfGuid() || e.transport.exhausted || !modsession.PartyGiftCurrent(ctx) {
			return modcb.PacketNotDispatchedError("party gift body, inventory or trade window changed")
		}
		if op != opcode.CMSGCancelTrade {
			if !modsession.HasTradeLeaseGuard(ctx) || ctx.Err() != nil {
				return modcb.PacketNotDispatchedError("current native trade interaction required")
			}
			if requested.GetMotionRevision() != e.transport.scope.GetMotionRevision() || e.taxiBody.active() {
				return modcb.PacketNotDispatchedError("trade body movement changed")
			}
		}
		if op != opcode.CMSGCancelTrade && gift.Group != 0 {
			e.s.mu.RLock()
			group := e.s.partyRoster
			online := false
			for _, member := range group.GetMembers() {
				if member.GetGuid() == gift.Partner && member.GetOnline() {
					online = true
					break
				}
			}
			e.s.mu.RUnlock()
			if !online || !group.GetInGroup() || group.GetGroupGuid() != gift.Group {
				return modcb.PacketNotDispatchedError("party gift needs the current stationary body and online party member")
			}
		}
		return nil
	}
	if _, valid, supplied := modcb.IncomingOwnedKeyItem(ctx); supplied || modcb.KeyringItemInput(op, body) {
		if _, ok := ctx.Deadline(); !ok {
			return modcb.PacketNotDispatchedError("owned item requires its actual lease deadline")
		}
		if !valid || !modsession.HasOwnedKeyGuard(ctx) || ctx.Err() != nil || requested == nil || !modcb.ValidOwnedKeyItem(op, body) || e.taxiBody.active() {
			return modcb.PacketNotDispatchedError("invalid or unscoped owned-key input")
		}
		source := e.ownMovementReport
		if source.GetOpcode() != opcode.MSGMoveStop || !proto.Equal(source.GetTransportScope(), requested) {
			if sameBodyScope(source.GetTransportScope(), requested) && source.GetTransportScope().GetMotionRevision() >= requested.MotionRevision {
				return modcb.PacketNotDispatchedError("owned key before write: newer client movement")
			}
			e.s.mu.RLock()
			source = e.s.parsedOwnPose
			e.s.mu.RUnlock()
		}
		if reason := e.stationaryNPCSourceReason(modsession.WithSettledBodySource(ctx), source, requested); reason != "" {
			return modcb.PacketNotDispatchedError("owned key before write: " + reason)
		}
		i, ok := movementinfo.OwnFrame(source.Payload, requested.SelfGuid)
		if !ok || !movementflags.GroundCompatible(i.Flags, uint32(i.ExtraFlags)) || i.Flags&0xff != 0 || i.TransportPresent {
			return modcb.PacketNotDispatchedError("owned key requires stationary ground source")
		}
		return e.transport.reserve(op, body, requested)
	}
	if op == opcode.CMSGCreatureQuery && requested != nil {
		return e.transport.reserveCreatureQuery(ctx, body, requested)
	}
	if op == opcode.CMSGMoveWaterWalkAck {
		return e.reserveWaterWalkAck(ctx, body, requested)
	}
	if op == opcode.CMSGMoveSetCanFlyAck {
		return e.reserveCanFlyAck(ctx, body, requested)
	}
	if ownsMovementMeasurementAck(op) {
		return e.reserveRateAck(ctx, op, body, requested)
	}
	if requested != nil && modcb.GuildSetupMutation(op) {
		expected, supplied := modcb.IncomingGuildSetup(ctx)
		current, known := e.transport.guildSetup.Digest(op == opcode.CMSGGuildBankBuyTab)
		if !supplied || !known || expected != current {
			return modcb.PacketNotDispatchedError("the selected guild's received setup changed before write")
		}
	}
	if e.taxiBody.active() && voluntaryTaxiBodyFrame(op) && !e.taxiBodyFrameCurrent(body) {
		return modcb.PacketNotDispatchedError("ordinary movement requires the current post-taxi body origin")
	}
	gossip := modcb.GossipInput(op)
	if gossip && (requested == nil || e.taxiBody.active() || !modcb.ValidGossipInput(op, body) || requested.TaxiArrivalQueryRevision != 0) {
		return modcb.PacketNotDispatchedError("invalid or unscoped gossip input")
	}
	if gossip || requested != nil && modcb.FlightpathGroundPacket(op, body) {
		if requested.TaxiArrivalQueryRevision != 0 {
			return e.reserveNaturalTaxiMenu(ctx, op, requested)
		}
		// The socket owner has drained ready packets. The selected stationary
		// source and the complete World observation must both still be current.
		source := e.ownMovementReport
		proof := modsession.WithSettledBodySource(ctx)
		if source.GetOpcode() != opcode.MSGMoveStop || !proto.Equal(source.GetTransportScope(), requested) {
			if (!gossip && !modcb.FlightpathQueryPacket(op, body)) || e.taxiBody.active() ||
				sameBodyScope(source.GetTransportScope(), requested) && source.TransportScope.MotionRevision >= requested.MotionRevision {
				if gossip {
					return modcb.PacketNotDispatchedError("gossip before write: newer_client_movement")
				}
				return modcb.PacketNotDispatchedError("flightmaster requires the current stationary body")
			}
			// This is the last complete self MovementInfo received and parsed by
			// World. A newer movement attempt cannot authorize reuse of this frame.
			e.s.mu.RLock()
			source = e.s.parsedOwnPose
			e.s.mu.RUnlock()
			// Each gossip HELLO or selection starts from this stationary source.
			// A positively classified change of posture preserves its position.
			if !gossip {
				proof = modsession.WithSelfBodyInput(ctx)
			}
		}
		if reason := e.stationaryNPCSourceReason(proof, source, requested); reason != "" {
			if gossip {
				return modcb.PacketNotDispatchedError("gossip before write: " + reason)
			}
			return modcb.PacketNotDispatchedError("flightmaster observation or stationary body changed before write")
		}
		i, ok := movementinfo.OwnFrame(source.Payload, requested.SelfGuid)
		if !ok || !movementflags.GroundCompatible(i.Flags, uint32(i.ExtraFlags)) || i.Flags&0xff != 0 || i.FallTime != 0 {
			if gossip {
				return modcb.PacketNotDispatchedError("gossip before write: stationary_ground_required")
			}
			return modcb.PacketNotDispatchedError("flightmaster interaction requires a stationary ground source")
		}
		return nil
	}
	if k, ok := ctx.Value(knockbackFrameKey{}).(*knockbackMotion); ok {
		if e.impulse != k || k.finished || (k.source.GetOpcode() == opcode.MSGMoveTeleportAck && !e.placementBodyAvailable(k)) || e.rates.entered || e.rates.overflow || requested == nil || !proto.Equal(requested, k.lastScope) || !e.s.protocolKnockbackPoseCurrent(ctx, requested, e.transport.scope) {
			return modcb.PacketNotDispatchedError("knockback movement source changed")
		}
		return nil
	}
	jumpTail := voluntaryTaxiBodyFrame(op) || op == opcode.MSGMoveStop
	jumpTail = jumpTail && e.ownJumpTail(op, body)
	if jumpTail {
		ctx = withOwnJumpTail(ctx)
	}
	if voluntaryTaxiBodyFrame(op) {
		// A latch released by ack_latch.go no longer refuses the body's own
		// frames: one of them is what finally answers the queued order.
		if len(e.waterWalk.pending) != 0 && !e.latches.waterWalk.released {
			return modcb.PacketNotDispatchedError("realm water-walking mode requires its current body acknowledgement")
		}
		if len(e.canFly.pending) != 0 && !e.latches.canFly.released {
			return modcb.PacketNotDispatchedError("realm can-fly clear requires its current body acknowledgement")
		}
	}
	// A launched jump's own tail is exempt only from the rate latch and the
	// rate input check: the rate order is answered from the landed frame.
	// Water-walk and can-fly orders still hold it (Grommash, 860 review).
	if voluntaryTaxiBodyFrame(op) && !jumpTail {
		if len(e.rates.pending) != 0 && !e.latches.rate.released {
			return modcb.PacketNotDispatchedError("realm movement rate requires its current body acknowledgement; " + e.rateAckDiagnostic())
		}
		if len(e.rates.current) != 0 && op != opcode.MSGMoveStop {
			if i, valid := movementinfo.OwnFrame(body, e.transport.scope.GetSelfGuid()); valid && !e.rates.permitsInput(i, requested) {
				return modcb.PacketNotDispatchedError("selected movement requires its current enabled realm rate")
			}
		}
	}
	if k := e.impulse; k != nil && !k.finished && strings.HasPrefix(opcode.WorldName(op), "MSG_MOVE_") && op != opcode.MSGMoveTeleportAck && op != opcode.MSGMoveWorldportAck && (e.s.bodyProof(modsession.WithSelfBodyInput(ctx), k.lastScope, e.transport.scope) == "" || k.contact != nil && e.s.protocolKnockbackPoseCurrent(modsession.WithSelfBodyInput(ctx), k.lastScope, e.transport.scope)) {
		return modcb.PacketNotDispatchedError("server knockback owns the moving body")
	}
	qualified := modsession.IsBodyInput(ctx) && requested != nil
	if qualified {
		if reason := e.s.bodyProof(ctx, requested, e.transport.scope); reason != "" {
			return modcb.PacketNotDispatchedError("body input before write: " + reason)
		}
		requested = e.transport.scope
	}
	route := modsession.IsRouteBodyInput(ctx)
	if selected, bound := modsession.RouteHull(ctx); bound {
		observed, ok := e.s.currentRouteHull(selected.GUID, requested)
		frame, complete := movementinfo.OwnFrame(body, requested.GetSelfGuid())
		if !route || !qualified || !ok || !complete || !selected.Valid() || selected.Birth != observed.Birth ||
			selected.Packets < observed.Packets || frame.TransportPresent && frame.Transport.GUID != selected.GUID {
			return modcb.PacketNotDispatchedError("selected moving hull changed or left the current visit")
		}
	}
	if route {
		if modsession.FlightpathObservationChanged(ctx) {
			return modcb.PacketNotDispatchedError("selected flightmaster observation changed before approach")
		}
		if !qualified || !buddynav.RouteBodyFrame(op, body, requested.SelfGuid) {
			return modcb.PacketNotDispatchedError("invalid normal route body frame")
		}
		if err := e.transport.reserveBodySource(requested); err != nil {
			return err
		}
		if op != opcode.MSGMoveStop {
			return nil
		}
	}
	if qualified && bodyMovementScopeOpcode(op) {
		return e.transport.reserveBodyMovement(op, body, requested, true)
	}
	if op == opcode.MSGMoveStop && requested != nil {
		return e.transport.reserveMovementStop(body, requested, prior, qualified && prior != nil && e.s.bodyProof(ctx, prior.TransportScope, e.transport.scope) == "", route)
	}
	if requested != nil && op == opcode.CMSGAttackstop {
		start := modsession.MeleeStartFromContext(ctx)
		if start.Revision == 0 || start.TargetGUID == 0 || start != e.transport.meleeStart {
			return modcb.PacketNotDispatchedError("the original physical melee request is absent or superseded")
		}
	}
	return e.transport.reserve(op, body, requested)
}

func (e *engine) stationaryNPCSourceReason(ctx context.Context, source *modv1.WorldPacket, requested *modv1.TransportScope) string {
	if source == nil || !proto.Equal(source.TransportScope, requested) {
		return "stationary_source_changed"
	}
	if e.transport.exhausted {
		return "transport_exhausted"
	}
	if e.impulse != nil && !e.impulse.finished {
		return "impulse_active"
	}
	// Read the exact same proof and its bounded producer under one lock.
	// The producer is diagnostic only; it never supplies input authority.
	e.s.mu.RLock()
	reason, _ := e.s.bodyProofLocked(ctx, requested, e.transport.scope)
	producer := e.s.bodyProofProducerDiagnosticLocked(ctx, requested, e.transport.scope, reason)
	e.s.mu.RUnlock()
	if label, _, _ := strings.Cut(reason, " "); label != "" {
		return label + producer
	}
	if !modsession.FlightpathWorldCurrent(ctx) {
		return "world_or_menu_changed"
	}
	return ""
}

func (t *transportScopeState) reserveMovementStop(payload []byte, requested *modv1.TransportScope, prior *modv1.WorldPacket, qualifiedEntry, route bool) error {
	current := t.scope
	if current == nil || t.exhausted || current.ConnectionId == "" || current.SelfGuid == 0 || !current.VisitBound ||
		current.VisitRevision == 0 || current.MotionRevision == 0 || !proto.Equal(requested, current) {
		return modcb.PacketNotDispatchedError("ground STOP transport scope is absent or no longer current")
	}
	c := teleportCursor{body: payload}
	if c.guid() != current.SelfGuid || c.bad {
		return modcb.PacketNotDispatchedError("ground STOP mover does not match the current body")
	}
	info, n, err := movementinfo.DecodePrefix(payload[c.offset:])
	if err != nil || n != len(payload)-c.offset || !info.AllFinite() || info.Flags&0xff != 0 {
		return modcb.PacketNotDispatchedError("ground STOP requires a complete finite stationary ground MovementInfo")
	}
	// STOP releases input in the current domain. A ship-to-shore or
	// ship-to-water route must write its actual detached checkpoint first.
	if route && !info.TransportPresent && prior != nil && (qualifiedEntry || proto.Equal(prior.TransportScope, current)) &&
		buddynav.TransportBodyFrame(prior.Opcode, prior.Payload, current.SelfGuid) {
		return modcb.PacketNotDispatchedError("route STOP cannot detach its current passenger body")
	}
	if !movementflags.GroundCompatible(info.Flags, uint32(info.ExtraFlags)) {
		if info.TransportPresent {
			if !route || !buddynav.TransportBodyFrame(opcode.MSGMoveStop, payload, current.SelfGuid) {
				return modcb.PacketNotDispatchedError("passenger STOP requires its measured current ship frame")
			}
			return reservePassengerStop(info, current, prior, qualifiedEntry)
		}
		// A measured landing stops at its actual entry. A native surface route
		// can also stop at its latest complete swimming checkpoint.
		if !info.BodyWaterEntry(false) || prior == nil || !qualifiedEntry && !proto.Equal(prior.TransportScope, current) {
			return modcb.PacketNotDispatchedError("water STOP requires a current written water position")
		}
		entry, ok := movementinfo.OwnFrame(prior.Payload, current.SelfGuid)
		entered := prior.Opcode == opcode.MSGMoveStartSwim && (entry.BodyWaterEntry(true) || entry.BodyWaterEntry(false))
		routeCheckpoint := route && (prior.Opcode == opcode.MSGMoveHeartbeat || prior.Opcode == opcode.MSGMoveStartForward || prior.Opcode == opcode.MSGMoveStartSwim) &&
			entry.Flags == movementinfo.SwimmingFlag|1 && buddynav.RouteBodyFrame(prior.Opcode, prior.Payload, current.SelfGuid)
		if !ok || !entered && !routeCheckpoint || entry.X != info.X || entry.Y != info.Y || entry.Z != info.Z || entry.Orientation != info.Orientation {
			return modcb.PacketNotDispatchedError("water STOP differs from the written water position")
		}
	}
	// A successful STOP advances MotionRevision before its report is published.
	// An ambiguous transport result closes the owner loop; this is no retry
	// permission for an unresolved Actions movement operation.
	return nil
}

func reservePassengerStop(stop movementinfo.Info, current *modv1.TransportScope, prior *modv1.WorldPacket, qualifiedPrior bool) error {
	source := prior.GetTransportScope()
	if !sameBodyScope(source, current) || source.MotionRevision == 0 || source.MotionRevision > current.MotionRevision ||
		source.MotionRevision < current.MotionRevision && !qualifiedPrior {
		return modcb.PacketNotDispatchedError("passenger STOP requires its current written body source")
	}
	previous, ok := movementinfo.OwnFrame(prior.Payload, current.SelfGuid)
	if !ok || previous.JumpPresent || !buddynav.TransportBodyFrame(prior.Opcode, prior.Payload, current.SelfGuid) {
		return modcb.PacketNotDispatchedError("passenger STOP requires a grounded passenger checkpoint")
	}
	// Releasing forward preserves the complete local pose even while the hull
	// moves. Both clocks are uint32 millisecond counters and can wrap.
	local := stop.Transport
	local.Time = previous.Transport.Time
	if local != previous.Transport || int32(stop.Transport.Time-previous.Transport.Time) < 0 || int32(stop.Time-previous.Time) < 0 {
		return modcb.PacketNotDispatchedError("passenger STOP changed the written local pose or rewound its clock")
	}
	// At the same ship clock this local pose has the same rigid transform.
	// At a later clock the route has measured the hull's new world pose.
	if stop.Transport.Time == previous.Transport.Time &&
		(stop.X != previous.X || stop.Y != previous.Y || stop.Z != previous.Z || stop.Orientation != previous.Orientation) {
		return modcb.PacketNotDispatchedError("passenger STOP changed world pose at the same ship clock")
	}
	return nil
}
