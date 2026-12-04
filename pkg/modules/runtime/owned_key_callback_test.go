package modrt

import (
	"context"
	"encoding/binary"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/spellcast"
	"google.golang.org/grpc/metadata"
	"testing"
	"time"
)

func TestOwnedKeyCallbackRequiresItsModuleAndFinalWorldObservation(t *testing.T) {
	for _, change := range []string{"current", "wrong module", "unscoped", "world advanced", "invalid target", "missing deadline"} {
		t.Run(change, func(t *testing.T) {
			m, _, _ := friendlyEncounterManager(t)
			m.worldPackets = 12
			writes := 0
			m.session.SendScopedPacket = func(ctx context.Context, _ uint32, _ []byte, _ *modv1.TransportScope) error {
				if change == "world advanced" {
					m.mu.Lock()
					m.worldPackets++
					m.mu.Unlock()
				}
				if !modsession.HasOwnedKeyGuard(ctx) || !modsession.FlightpathWorldCurrent(ctx) {
					return modcb.PacketNotDispatchedError("world changed at physical admission")
				}
				writes++
				return nil
			}
			p := make([]byte, 24)
			p[0], p[1] = 255, 92
			binary.LittleEndian.PutUint32(p[3:], 3366)
			binary.LittleEndian.PutUint64(p[7:], 0x4000000000000011)
			binary.LittleEndian.PutUint32(p[20:], 0x800)
			p = spellcast.AppendPackedGUID(p, uint64(0xf110)<<48|177221<<24|1)
			ctx := modcb.WithOwnedKeyItem(context.Background(), 12)
			md, _ := metadata.FromOutgoingContext(ctx)
			ctx = metadata.NewIncomingContext(context.Background(), md)
			if change != "missing deadline" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, time.Second)
				defer cancel()
			}
			scope := &modv1.TransportScope{ConnectionId: "physical", SelfGuid: 22, VisitBound: true, VisitRevision: 1, MotionRevision: 2, SplineRevision: 1}
			module := actionsModule
			if change == "wrong module" {
				module = "buddy-quest-items"
			}
			if change == "invalid target" {
				p = append(p, 0)
			}
			var err error
			if change == "unscoped" {
				err = m.modulePacketWriter(friendlyEncounterSession, module)(ctx, opcode.CMSGUseItem, p)
			} else {
				err = m.moduleScopedPacketWriter(friendlyEncounterSession, module)(ctx, opcode.CMSGUseItem, p, scope)
			}
			if change == "current" {
				if err != nil || writes != 1 {
					t.Fatal(err, writes)
				}
			} else if !modcb.PacketWasNotDispatched(err) || writes != 0 {
				t.Fatal("wrong owned-key callback wrote", change, err, writes)
			}
		})
	}
}
