package modrt

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	moddisc "github.com/agent-wow/agent-wow/pkg/modules/discovery"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/types/known/emptypb"
)

// A different caller can obtain the actual trade token from encounter_observation.
// Releasing it does not advance either of the packet counters at the writer.
func TestCurrentTradeLeaseAtSocket(t *testing.T) {
	registry, err := moddisc.Load(filepath.Join("..", "..", "..", "modules"))
	if err != nil {
		t.Fatal(err)
	}
	trader, ok := registry.Lookup("buddy-trade")
	if !ok {
		t.Fatal("missing maintained Trade definition")
	}
	for _, group := range []uint64{0, 77} {
		for _, releaseFirst := range []bool{false, true} {
			name := "ordinary"
			if group != 0 {
				name = "party gift"
			}
			if releaseFirst {
				name += " released after final observation"
			}
			t.Run(name, func(t *testing.T) {
				m, native, cb := friendlyEncounterManager(t)
				m.instances["buddy-trade"] = &instance{definition: trader, healthy: true}
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				if _, err := native.Status(ctx, &emptypb.Empty{}); err != nil {
					t.Fatal(err)
				}
				lease, err := native.AcquireInteraction(ctx, &actionsv1.InteractionRequest{Owner: "trade"})
				if err != nil || lease.GetToken() == "" {
					t.Fatal("trade lease", err)
				}
				m.worldPackets, m.tradeWindows = 20, 6
				scope := &modv1.TransportScope{ConnectionId: "physical", SelfGuid: friendlyEncounterSelf, VisitBound: true, VisitRevision: cb.world.VisitRevision, MotionRevision: 3}
				proof := modcb.PartyGiftWindow{World: 20, Windows: 6, Group: group, Partner: 27}
				out := proof.WithLeaseRequest(ctx, lease.Token)
				md, _ := metadata.FromOutgoingContext(out)
				in := metadata.NewIncomingContext(ctx, md)
				if releaseFirst {
					if _, err := native.ReleaseInteraction(ctx, &actionsv1.InteractionRelease{Owner: "trade", Token: lease.Token}); err != nil {
						t.Fatal("release failed", err)
					}
				}
				writes := 0
				m.session.SendScopedPacket = func(call context.Context, op uint32, p []byte, got *modv1.TransportScope) error {
					if op != opcode.CMSGSetTradeItem || !modsession.PartyGiftCurrent(call) || !modsession.HasTradeLeaseGuard(call) || modsession.WriteOriginFromContext(call).Module != "buddy-trade" {
						t.Fatal("wrong write or stale physical window", op)
					}
					writes++
					return nil
				}
				err = m.moduleScopedPacketWriter(friendlyEncounterSession, "buddy-trade")(in, opcode.CMSGSetTradeItem, []byte{0, 255, 25}, scope)
				if releaseFirst {
					if !modcb.PacketWasNotDispatched(err) || writes != 0 {
						t.Fatalf("trade wrote after completed release: writes=%d err=%v", writes, err)
					}
				} else if err != nil || writes != 1 {
					t.Fatalf("current lease: writes=%d err=%v", writes, err)
				}
			})
		}
	}
}
