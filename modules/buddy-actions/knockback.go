package buddyactions

import (
	"context"
	"log"
	"math"
	"time"

	"github.com/agent-wow/agent-wow/pkg/buddynav"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
)

// The session owns the order/ACK and its clock. Actions supplies only the
// first physical contact measured with this module's mounted client geometry.
func (s *Service) measureKnockback(ctx context.Context, packet *modv1.WorldPacket) {
	s.mu.Lock()
	dir, controlUnavailable := s.navDataDir, s.clientControlLost || s.clientControlRestoring
	s.mu.Unlock()
	self := packet.GetTransportScope().GetSelfGuid()
	if self == 0 || self != s.selfGUID || dir == "" {
		return
	}
	launch, err := modcb.ReadKnockbackReport(ctx, s.session, packet)
	if err != nil || !proto.Equal(launch.TransportScope, packet.TransportScope) {
		return
	}
	var i movementinfo.Info
	var plan buddynav.KnockbackContact
	if packet.Opcode == opcode.MSGMoveTeleportAck {
		p, ok := movementinfo.ReadStandingPlacement(packet.Payload)
		if controlUnavailable || !ok || p.Mover != self || launch.Opcode != opcode.MSGMoveTeleportAck || !p.AcknowledgedBy(launch.Payload) {
			return
		}
		i = p.Position
		plan.Path, err = buddynav.PlanBodyGravityContext(ctx, dir, packet.TransportScope.MapId, buddynav.Point{X: i.X, Y: i.Y, Z: i.Z}, float64(i.Orientation), 0, 0)
	} else {
		k, decodeErr := movementinfo.DecodeKnockback(packet.Payload)
		if decodeErr != nil || k.Mover != self || launch.Opcode != opcode.CMSGMoveKnockBackAck {
			return
		}
		var ok bool
		i, ok = k.ReadAcknowledgement(launch.Payload)
		if !ok {
			return
		}
		plan, err = buddynav.PlanKnockbackContactContext(ctx, dir, packet.TransportScope.MapId, buddynav.Point{X: i.X, Y: i.Y, Z: i.Z}, math.Atan2(float64(k.Sin), float64(k.Cos)), float64(k.Horizontal), -float64(k.Vertical))
		if err != nil {
			log.Printf("knockback contact withheld: %s", buddynav.KnockbackContactRefusal(err))
			return
		}
	}
	points := plan.Path
	if err != nil || len(points) < 2 {
		return
	}
	last := points[len(points)-1]
	elapsed := (last.At + time.Millisecond - 1).Milliseconds()
	if elapsed <= 0 || elapsed > math.MaxUint32 {
		return
	}
	contact := movementinfo.Info{X: last.Point.X, Y: last.Point.Y, Z: last.Point.Z, Orientation: i.Orientation, Time: uint32(elapsed)}
	if last.Swimming {
		contact.Flags = movementinfo.SwimmingFlag
		contact.PitchPresent = true
	}
	var wire []byte
	if plan.Impact != nil {
		wire, err = movementinfo.MeasuredSlidingKnockbackContact(self, contact, *plan.Impact)
	} else {
		wire, err = movementinfo.MeasuredKnockbackContact(self, contact, plan.HorizontalStopped, uint32(plan.HorizontalStopAt/time.Millisecond))
	}
	if err == nil {
		_ = grpc.SetTrailer(ctx, metadata.Pairs(modcb.KnockbackContactTrailer, string(wire)))
	}
}
