package modrt

import (
	"context"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/metadata"
	"testing"
	"time"
)

func TestPartyGiftCallbackGuardsOriginalModuleWorldAndWindow(t *testing.T) {
	for _, change := range []string{"current", "direct Trade callback without lease", "other module", "unscoped", "window received before write", "world received before write", "no deadline", "wrong payload", "other session"} {
		t.Run(change, func(t *testing.T) {
			m, _, _ := friendlyEncounterManager(t)
			m.worldPackets, m.tradeWindows = 20, 6
			scope := &modv1.TransportScope{ConnectionId: "physical", SelfGuid: 22, VisitBound: true, VisitRevision: 9, MotionRevision: 3}
			g := modcb.PartyGiftWindow{World: 20, Windows: 6, Group: 77, Partner: 33}
			md, _ := metadata.FromOutgoingContext(g.With(context.Background()))
			ctx := metadata.NewIncomingContext(context.Background(), md)
			if change != "no deadline" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, time.Second)
				defer cancel()
			}
			writes := 0
			m.session.SendScopedPacket = func(ctx context.Context, _ uint32, _ []byte, _ *modv1.TransportScope) error {
				if change == "window received before write" {
					m.tradeWindows++
				}
				if change == "world received before write" {
					m.worldPackets++
				}
				if !modsession.HasTradeLeaseGuard(ctx) || !modsession.PartyGiftCurrent(ctx) {
					return modcb.PacketNotDispatchedError("facts changed")
				}
				writes++
				return nil
			}
			module, sid := actionsModule, friendlyEncounterSession
			if change == "other module" {
				module = "buddy-world"
			}
			if change == "direct Trade callback without lease" {
				module = "buddy-trade"
			}
			if change == "other session" {
				sid = "changed"
			}
			p := []byte{0, 19, 33}
			if change == "wrong payload" {
				p = []byte{0, 9, 33}
			}
			var err error
			if change == "unscoped" {
				err = m.modulePacketWriter(sid, module)(ctx, opcode.CMSGSetTradeItem, p)
			} else {
				err = m.moduleScopedPacketWriter(sid, module)(ctx, opcode.CMSGSetTradeItem, p, scope)
			}
			if change == "current" {
				if err != nil || writes != 1 {
					t.Fatal(writes, err)
				}
			} else if !modcb.PacketWasNotDispatched(err) || writes != 0 {
				t.Fatal("unbound gift wrote", writes, err)
			}
		})
	}
}
