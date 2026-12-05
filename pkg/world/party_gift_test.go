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
	for _, change := range []string{"current", "world or trade window advanced", "party dissolved", "offline partner", "other group", "new visit", "own control loss", "untrusted callback", "absent lease guard", "wrong trade slot", "expired context"} {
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
			if change != "absent lease guard" {
				ctx = modsession.WithTradeLeaseGuard(ctx)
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

func TestPlayerTradeSocketRequiresCapturedBodyWindowAndExactFrame(t *testing.T) {
	for _, tc := range []struct {
		name    string
		op      uint32
		payload []byte
		ok      bool
	}{
		{"nonparty open", opcode.CMSGInitiateTrade, []byte{27, 0, 0, 0, 0, 0, 0, 0}, true},
		{"alien open target", opcode.CMSGInitiateTrade, []byte{28, 0, 0, 0, 0, 0, 0, 0}, false},
		{"sixth transfer slot", opcode.CMSGSetTradeItem, []byte{5, 255, 25}, true},
		{"nontraded item slot", opcode.CMSGSetTradeItem, []byte{6, 255, 25}, false},
		{"gold", opcode.CMSGSetTradeGold, []byte{9, 0, 0, 0}, true},
		{"service", opcode.CMSGCastSpell, []byte{1, 12, 7, 0, 0, 0, 0, 16, 0, 0, 1, 6}, true},
		{"incorrect service target", opcode.CMSGCastSpell, []byte{1, 12, 7, 0, 0, 0, 0, 16, 0, 0, 1, 5}, false},
		{"expired observation", opcode.CMSGAcceptTrade, nil, false},
		{"changed visit", opcode.CMSGAcceptTrade, nil, false},
		{"lost body control", opcode.CMSGAcceptTrade, nil, false},
		{"absent callback proof", opcode.CMSGAcceptTrade, nil, false},
		{"absent lease guard", opcode.CMSGAcceptTrade, nil, false},
		{"old unbound marker", opcode.CMSGAcceptTrade, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := &scopeWriteConn{}
			e := scopedBodyEngine(t, conn)
			scope := e.transport.snapshot()
			proof := modcb.PartyGiftWindow{World: 17, Windows: 2, Partner: 27}
			out := proof.WithPeerTrade(context.Background())
			if tc.name == "old unbound marker" {
				out = proof.With(context.Background())
			}
			md, _ := metadata.FromOutgoingContext(out)
			ctx, cancel := context.WithTimeout(metadata.NewIncomingContext(context.Background(), md), time.Second)
			defer cancel()
			current := true
			if tc.name != "absent callback proof" {
				ctx = modsession.WithPartyGiftCheck(ctx, func() bool { return current })
			}
			if tc.name != "absent lease guard" {
				ctx = modsession.WithTradeLeaseGuard(ctx)
			}
			e.beforeScopedWrite = func() error {
				switch tc.name {
				case "expired observation":
					current = false
				case "changed visit":
					e.observeTransportScope(opcode.SMSGNewWorld, positionBody(scope.MapId, 1, 2, 3, 0))
				case "lost body control":
					e.observeTransportScope(opcode.SMSGClientControlUpdate, append(scopePackedGUID(scope.SelfGuid), 0))
				}
				return nil
			}
			before := conn.writes
			_, entered, err := e.writeContext(ctx, tc.op, tc.payload, scope)
			if tc.ok {
				if err != nil || !entered || conn.writes != before+1 {
					t.Fatal(entered, conn.writes, err)
				}
			} else if !modcb.PacketWasNotDispatched(err) || entered || conn.writes != before {
				t.Fatal(entered, conn.writes, err)
			}
		})
	}
}
