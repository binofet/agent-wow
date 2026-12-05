package world

import (
	"context"
	"testing"
	"time"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/metadata"
)

func TestPartyGiftFinalSocketUsesCurrentRosterBodyAndTradeWindow(t *testing.T) {
	for _, change := range []string{"current", "world or trade window advanced", "party dissolved", "offline partner", "other group", "new visit", "own control loss", "untrusted callback", "wrong trade slot", "expired context"} {
		t.Run(change, func(t *testing.T) {
			c := &scopeWriteConn{}
			e := scopedBodyEngine(t, c)
			e.s.observeVisualPartyRoster(opcode.SMSGGroupList, visualTestGroup(t))
			scope := e.transport.snapshot()
			facts := modcb.PartyGiftWindow{World: 13, Windows: 4, Group: visualTestGroupGUID, Partner: 3}
			if change == "other group" {
				facts.Group++
			}
			md, _ := metadata.FromOutgoingContext(facts.With(context.Background()))
			ctx, stop := context.WithTimeout(metadata.NewIncomingContext(context.Background(), md), time.Second)
			defer stop()
			current := true
			if change != "untrusted callback" {
				ctx = modsession.WithPartyGiftCheck(ctx, func() bool { return current })
			}
			p := []byte{0, 19, 33}
			if change == "wrong trade slot" {
				p[0] = 6
			}
			e.beforeScopedWrite = func() error {
				switch change {
				case "world or trade window advanced":
					current = false
				case "party dissolved":
					e.s.observeVisualPartyRoster(opcode.SMSGGroupDestroyed, nil)
				case "offline partner":
					row := visualTestGroup(t)
					row[33] = 0
					e.s.observeVisualPartyRoster(opcode.SMSGGroupList, row)
				case "new visit":
					e.observeTransportScope(opcode.SMSGNewWorld, positionBody(scope.MapId, 1, 2, 3, 0))
				case "own control loss":
					e.observeTransportScope(opcode.SMSGClientControlUpdate, append(scopePackedGUID(scope.SelfGuid), 0))
				case "expired context":
					stop()
				}
				return nil
			}
			before := c.writes
			_, entered, err := e.writeContext(ctx, opcode.CMSGSetTradeItem, p, scope)
			if change == "current" {
				if err != nil || !entered || c.writes != before+1 {
					t.Fatal(entered, c.writes, before, err)
				}
			} else if !modcb.PacketWasNotDispatched(err) || entered || c.writes != before {
				t.Fatal("stale gift at final socket", entered, c.writes, before, err)
			}
		})
	}
}
