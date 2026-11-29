package modrt

import (
	"context"
	"testing"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/metadata"
)

func TestGuildSetupRequiresCurrentAuthenticatedModule(t *testing.T) {
	m := New(nil, nil, nil)
	t.Cleanup(m.cancel)
	m.dir = "/session"
	m.session.Identity.CharacterGUID = 9
	calls := 0
	m.session.SendScopedPacket = func(ctx context.Context, _ uint32, _ []byte, _ *modv1.TransportScope) error {
		if modsession.WriteOriginFromContext(ctx).Module != "buddy-guild" {
			t.Fatal("wrong source")
		}
		calls++
		return nil
	}
	scope := &modv1.TransportScope{ConnectionId: "own", SelfGuid: 9, VisitBound: true, VisitRevision: 2}
	md, _ := metadata.FromOutgoingContext(modcb.WithGuildSetup(context.Background(), [32]byte{1}))
	ctx := metadata.NewIncomingContext(context.Background(), md)
	write := m.moduleScopedPacketWriter("session", "buddy-guild")
	if err := write(ctx, opcode.CMSGGuildRank, nil, scope); err != nil || calls != 1 {
		t.Fatal("current guild module refused", err, calls)
	}
	for _, err := range []error{
		write(context.Background(), opcode.CMSGGuildRank, nil, scope),
		m.moduleScopedPacketWriter("session", "buddy-world")(ctx, opcode.CMSGGuildBankBuyTab, nil, scope),
		m.modulePacketWriter("session", "buddy-guild")(ctx, opcode.CMSGGuildRank, nil),
	} {
		if !modcb.PacketWasNotDispatched(err) {
			t.Fatal("unbound guild write entered", err)
		}
	}
	m.preparing = true
	if err := write(ctx, opcode.CMSGGuildBankBuyTab, nil, scope); !modcb.PacketWasNotDispatched(err) || calls != 1 {
		t.Fatal("closing guild writer", err, calls)
	}
}
