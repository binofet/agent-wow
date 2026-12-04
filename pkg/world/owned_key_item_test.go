package world

import (
	"context"
	"encoding/binary"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/spellcast"
	"google.golang.org/grpc/metadata"
	"testing"
	"time"
)

func TestOwnedKeyFinalSocketRequiresCurrentStationarySourceAndObservedInventory(t *testing.T) {
	for _, change := range []string{"current", "world advanced", "own control", "new visit", "root order", "unmarked", "old direct marker", "canceled guard", "lease expires during drain", "bad packed target"} {
		t.Run(change, func(t *testing.T) {
			c := &scopeWriteConn{}
			e := scopedBodyEngine(t, c)
			if _, _, err := e.writeContext(context.Background(), opcode.MSGMoveStop, ownReportPacket(t, 0)); err != nil {
				t.Fatal(err)
			}
			scope := e.transport.snapshot()
			p := make([]byte, 24)
			p[0], p[1], p[2] = 255, 92, 1
			binary.LittleEndian.PutUint32(p[3:], 3366)
			binary.LittleEndian.PutUint64(p[7:], 0x4000000000000011)
			binary.LittleEndian.PutUint32(p[20:], 0x800)
			p = spellcast.AppendPackedGUID(p, uint64(0xf110)<<48|177221<<24|1)
			outgoing := modcb.WithOwnedKeyItem(context.Background(), 12)
			md, _ := metadata.FromOutgoingContext(outgoing)
			ctx := metadata.NewIncomingContext(context.Background(), md)
			var end context.CancelFunc
			ctx, end = context.WithTimeout(ctx, time.Second)
			defer end()
			current := true
			ctx = modsession.WithFlightpathWorldCheck(ctx, func() bool { return current })
			if change != "old direct marker" {
				ctx = modsession.WithOwnedKeyGuard(ctx)
			}
			if change == "canceled guard" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			if change == "unmarked" {
				ctx = context.Background()
			}
			if change == "bad packed target" {
				p = append(p, 0)
			}
			if change == "lease expires during drain" {
				var deadlineEnd context.CancelFunc
				ctx, deadlineEnd = context.WithTimeout(ctx, 5*time.Millisecond)
				defer deadlineEnd()
			}
			e.beforeScopedWrite = func() error {
				switch change {
				case "lease expires during drain":
					<-ctx.Done()
				case "world advanced":
					current = false
				case "own control":
					e.observeTransportScope(opcode.SMSGClientControlUpdate, append(scopePackedGUID(99), 0))
				case "new visit":
					e.observeTransportScope(opcode.SMSGNewWorld, positionBody(scope.MapId, 1, 2, 3, .5))
				case "root order":
					e.transport.observe(opcode.SMSGForceMoveRoot, append(scopePackedGUID(99), 1, 0, 0, 0))
				}
				return nil
			}
			before := c.writes
			_, entered, err := e.writeContext(ctx, opcode.CMSGUseItem, p, scope)
			if change == "current" {
				if err != nil || !entered || c.writes != before+1 {
					t.Fatal(err, entered, c.writes)
				}
			} else if !modcb.PacketWasNotDispatched(err) || entered || c.writes != before {
				t.Fatal("unsafe key write", change, err, entered, c.writes)
			}
		})
	}
}
