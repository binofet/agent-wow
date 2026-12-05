package buddytrade

import (
	"context"
	"math"
	"testing"

	buddyworld "github.com/agent-wow/agent-wow/modules/buddy-world"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/types/known/emptypb"
)

type giftCountSession struct {
	*fakeSession
	queued uint64
	proofs []uint64
}

func (f *giftCountSession) SendPacket(ctx context.Context, in *modv1.SendPacketRequest, opts ...grpc.CallOption) (*emptypb.Empty, error) {
	md, _ := metadata.FromOutgoingContext(ctx)
	gift, valid, supplied := modcb.IncomingPartyGift(metadata.NewIncomingContext(ctx, md))
	f.proofs = append(f.proofs, gift.World)
	if !supplied || !valid || !gift.Allows(in.Opcode, in.Payload) || gift.World != f.queued {
		return nil, modcb.PacketNotDispatchedError("party gift body, inventory or trade window changed")
	}
	return f.fakeSession.SendPacket(ctx, in, opts...)
}

func TestPartyGiftCountsEveryWorldCallbackAtFinalSend(t *testing.T) {
	ctx := context.Background()
	for _, queued := range []bool{false, true} {
		name := "drained"
		if queued {
			name = "one waiting"
		}
		t.Run(name, func(t *testing.T) {
			s, f, request := giftFixture(41, 72)
			wire := &giftCountSession{fakeSession: f}
			s.session = wire
			reader := buddyworld.NewIndependentService(41)
			consume := func(op uint32, payload []byte) {
				t.Helper()
				if _, err := reader.OnPacket(ctx, &modv1.WorldPacket{Opcode: op, Payload: payload}); err != nil {
					t.Fatal(err)
				}
				view, err := reader.Snapshot(ctx, &worldv1.SnapshotRequest{})
				if err != nil {
					t.Fatal(err)
				}
				f.world.ObservedPackets = view.ObservedPackets
				f.world.IgnoredPackets = view.IgnoredPackets
				f.world.MalformedPackets = view.MalformedPackets
				f.encounter.WorldObservationRevision = view.ObservedPackets
			}
			// Each dispatched callback increments the manager count once, whatever
			// the World parser's disposition. The fourth one may still be queued.
			wire.queued = 3
			consume(opcode.SMSGLoginVerifyWorld, make([]byte, 20))
			consume(opcode.SMSGPartyMemberStats, nil)
			consume(opcode.SMSGMonsterMove, []byte{1, 42, 0})
			if f.world.ObservedPackets != 1 || f.world.IgnoredPackets != 1 || f.world.MalformedPackets != 1 {
				t.Fatalf("World dispositions: %d/%d/%d", f.world.ObservedPackets, f.world.IgnoredPackets, f.world.MalformedPackets)
			}
			if queued {
				wire.queued++
			}
			got, err := s.WaterGift(ctx, request)
			if err != nil || got.GetPhase() != "REQUESTED" {
				t.Fatal(got, err)
			}
			if len(wire.proofs) != 1 || wire.proofs[0] != 3 {
				t.Fatalf("sent World proof %v, consumed 3 callbacks", wire.proofs)
			}
			if queued {
				if f.count(opcode.CMSGInitiateTrade) != 0 {
					t.Fatal("queued packet did not revoke previous evidence")
				}
				s.Tick(ctx)
				if len(wire.proofs) != 1 {
					t.Fatal("retried same snapshot", wire.proofs)
				}
				consume(opcode.SMSGPartyMemberStats, nil)
				s.Tick(ctx)
			}
			s.Tick(ctx)
			if f.count(opcode.CMSGInitiateTrade) != 1 || wire.proofs[len(wire.proofs)-1] != wire.queued {
				t.Fatal("current original request did not enter once", wire.proofs, s.snapshot())
			}
		})
	}
}

func TestPartyGiftRejectsSaturatedOrOverflowingWorldCount(t *testing.T) {
	for _, counts := range [][3]uint64{{1, math.MaxUint64 - 1, 0}, {2, math.MaxUint64, 0}, {2, 1, math.MaxUint64}} {
		s, f, request := giftFixture(41, 72)
		f.world.ObservedPackets, f.world.IgnoredPackets, f.world.MalformedPackets = counts[0], counts[1], counts[2]
		f.encounter.WorldObservationRevision = counts[0]
		if _, err := s.WaterGift(context.Background(), request); err == nil || len(f.packets) != 0 {
			t.Fatalf("unrepresentable count %v admitted, writes=%d", counts, len(f.packets))
		}
	}
}
