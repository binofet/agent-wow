package buddyworld

import (
	"context"
	"math"
	"time"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementflags"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

func (s *Service) observeKnockbackLocked(ctx context.Context, packet *modv1.WorldPacket, p observed, next *observations) {
	bound := scopeMatchesSelf(packet.TransportScope, p, next.visitRevision)
	rootedOrigin := bound && p.movementFlags&0x800 != 0 &&
		(s.state.players[0].movementKnown || s.knockbackControlRevision != 0 && sameMotionVisit(s.knockback.GetTransportScope(), packet.TransportScope))
	root := false
	if bound && s.knockback.GetOpcode() == opcode.SMSGMoveKnockBack &&
		(packet.Opcode == opcode.SMSGForceMoveRoot || packet.Opcode == opcode.SMSGForceMoveUnroot) && sameMotionVisit(s.knockback.TransportScope, packet.TransportScope) {
		guid, n := movementinfo.CanonicalMover(packet.Payload)
		root = guid == p.guid && guid != 0 && n+4 == len(packet.Payload) && packet.TransportScope.MotionRevision > s.knockback.TransportScope.MotionRevision
	}
	if !bound || p.receivedMotionInvalid && !root || p.receivedPosition || p.receivedOwnCreate || p.known[unitHealth] && p.fields[unitHealth] == 0 {
		s.knockback = nil
		s.knockbackControlRevision = 0
	} else if root {
		// ROOT changes a mode, not the received trajectory or its endpoint.
		// Only a later physical terminal frame matching that mode can settle it.
		s.knockbackControlRevision = packet.TransportScope.MotionRevision
	}
	if bound && p.receivedMovement && p.positionKnown && p.known[unitHealth] && p.fields[unitHealth] > 0 && p.receivedMovementInfo.AllFinite() {
		wire, err := movementinfo.MoverFrame(p.guid, p.receivedMovementInfo)
		if err == nil {
			_ = grpc.SetTrailer(ctx, metadata.Pairs(modcb.KnockbackPoseTrailer, string(wire)))
		}
	}
	if bound && packet.Opcode == opcode.MSGMoveTeleportAck && p.receivedMovement && p.positionKnown && !p.positionInferred {
		placement, ok := movementinfo.ReadStandingPlacement(packet.Payload)
		_, _, alive := p.life()
		if ok && placement.Mover == p.guid && placement.Position == p.receivedMovementInfo && alive &&
			p.known[unitFlags] && p.fields[unitFlags]&(movementflags.UnsafeUnitFlags|movementflags.CannotSwim) == 0 && p.fields[0x3c]&movementflags.ForcedOrFeign == 0 && p.passenger == nil {
			// Static terrain cannot establish contact with a visible moving deck.
			for _, object := range next.gameObjects {
				if object.present && object.mapKnown && object.mapID == p.mapID && movingTransportGUID(object.guid) {
					return
				}
			}
			s.knockback = proto.Clone(packet).(*modv1.WorldPacket)
			s.knockbackControlRevision = 0
			_ = grpc.SetTrailer(ctx, metadata.Pairs(modcb.StandingPlacementTrailer, "1"))
		}
	}
	if bound && packet.Opcode == opcode.SMSGMoveKnockBack {
		if k, err := movementinfo.DecodeKnockback(packet.Payload); err == nil && k.Mover == p.guid {
			s.knockback = proto.Clone(packet).(*modv1.WorldPacket)
			s.knockbackControlRevision = 0
			if rootedOrigin {
				s.knockbackControlRevision = packet.TransportScope.MotionRevision
			}
		}
	}
}

// Only a known socket write for this received order can restore the client's
// pose. Keep its provenance distinct from the last realm MovementInfo.
func (s *Service) settleKnockback(ctx context.Context) {
	s.mu.Lock()
	order, client, controlRevision := s.knockback, s.session, s.knockbackControlRevision
	s.mu.Unlock()
	if order == nil || client == nil {
		return
	}
	clock, err := client.GetClock(ctx, &emptypb.Empty{})
	if err != nil || clock == nil {
		return
	}
	r, err := modcb.ReadKnockbackReport(ctx, client, order)
	if err != nil || !sameMotionVisit(order.TransportScope, r.TransportScope) || r.TransportScope.MotionRevision <= order.TransportScope.MotionRevision {
		return
	}
	i, ok := movementinfo.OwnFrame(r.Payload, order.TransportScope.SelfGuid)
	water := i
	water.Flags &^= 0x800
	if !ok || !(r.Opcode == opcode.MSGMoveFallLand && i.Flags&^uint32(0x800) == 0 || r.Opcode == opcode.MSGMoveStartSwim && water.BodyWaterEntry(false)) {
		return
	}
	// MovementInfo and GetClock use the same wrapping session clock. A late
	// first snapshot must retain the measured contact's age.
	elapsed := clock.ClientTimeMs - i.Time
	if elapsed > math.MaxInt32 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p := &s.state.players[0]
	if ctx.Err() != nil || s.knockback != order || s.knockbackControlRevision != controlRevision || p.known[unitHealth] && p.fields[unitHealth] == 0 || !scopeMatchesSelf(r.TransportScope, *p, s.state.visitRevision) {
		return
	}
	if controlRevision == 0 && i.Flags&0x800 != 0 || controlRevision != 0 && (r.TransportScope.MotionRevision <= controlRevision || i.Flags&0x800 != p.movementFlags&0x800) {
		return
	}
	if order.Opcode == opcode.MSGMoveTeleportAck {
		raw := s.state.ownMovement
		_, _, alive := p.life()
		if !alive || !p.positionKnown || p.positionInferred || !raw.known || raw.sourceOpcode != order.Opcode || !proto.Equal(raw.scope, order.TransportScope) {
			return
		}
	} else if p.positionKnown {
		return
	}
	now := s.now()
	p.x, p.y, p.z, p.orientation = i.X, i.Y, i.Z, i.Orientation
	p.positionKnown, p.positionInferred, p.movementKnown = true, true, true
	p.inference = "knockback_ack"
	p.movementFlags, p.extraFlags, p.movementTime = i.Flags, uint32(i.ExtraFlags), i.Time
	p.positionRevision++
	p.positionAt = now.Add(-time.Duration(elapsed) * time.Millisecond)
	if p.observedAt.Before(p.positionAt) {
		p.observedAt = p.positionAt
	}
	s.knockback = nil
	s.knockbackControlRevision = 0
}
