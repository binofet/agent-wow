package modrt

import (
	"context"
	"encoding/binary"
	"path/filepath"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/metadata"
)

func TestGossipInputUsesActualActionsContractAndOrderedMenu(t *testing.T) {
	reg := packagedPolicySpellRegistry(t)
	def, _ := reg.Lookup(actionsModule)
	for name, fullMethod := range map[string]string{
		"gossip_observation": actionsv1.BuddyGossip_GossipObservation_FullMethodName,
		"gossip_interact":    actionsv1.BuddyGossip_GossipInteract_FullMethodName,
	} {
		method, ok := def.RPC(name)
		if !ok || method.Path() != fullMethod || def.Manifest().ScriptAPI[name].Description == "" {
			t.Fatal(name, method.Path())
		}
	}
	m := New(reg, nil, nil)
	t.Cleanup(m.cancel)
	m.dir = t.TempDir()
	m.session.Identity.CharacterGUID = 99
	sid := filepath.Base(m.dir)
	scope := &modv1.TransportScope{ConnectionId: "test", SelfGuid: 99, VisitBound: true, VisitRevision: 9, MotionRevision: 5}
	npc := binary.LittleEndian.AppendUint64(nil, 0xf130000625000045)
	selected := binary.LittleEndian.AppendUint64(append([]byte(nil), npc...), 0)
	menu := func(sequence uint64) context.Context {
		out := modcb.WithGossipWindow(context.Background(), 1, sequence)
		md, _ := metadata.FromOutgoingContext(out)
		return metadata.NewIncomingContext(context.Background(), md)
	}
	publish := func(op uint16) {
		t.Helper()
		if err := m.PublishObserved(op, nil, scope); err != nil {
			t.Fatal(err)
		}
	}
	late := false
	writes := 0
	m.session.SendScopedPacket = func(ctx context.Context, _ uint32, _ []byte, _ *modv1.TransportScope) error {
		if late {
			late = false
			publish(opcode.SMSGGossipComplete)
		}
		if !modsession.FlightpathWorldCurrent(ctx) {
			return modcb.PacketNotDispatchedError("the observed NPC or menu has changed")
		}
		writes++
		return nil
	}
	publish(opcode.SMSGLoginVerifyWorld)
	send := m.moduleScopedPacketWriter(sid, actionsModule)
	if err := send(menu(0), opcode.CMSGGossipHello, npc, scope); err != nil {
		t.Fatal(err)
	}
	publish(opcode.SMSGGossipMessage)
	if err := send(menu(1), opcode.CMSGGossipSelectOption, selected, scope); err != nil {
		t.Fatal(err)
	}
	late = true
	for _, err := range []error{
		send(menu(1), opcode.CMSGGossipSelectOption, selected, scope),
		send(menu(1), opcode.CMSGGossipSelectOption, selected, scope),
		send(context.Background(), opcode.CMSGGossipHello, npc, scope),
		m.modulePacketWriter(sid, actionsModule)(menu(2), opcode.CMSGGossipHello, npc),
		m.moduleScopedPacketWriter(sid, "buddy-world")(menu(2), opcode.CMSGGossipHello, npc, scope),
		m.moduleScopedPacketWriter("other", actionsModule)(menu(2), opcode.CMSGGossipHello, npc, scope),
	} {
		if !modcb.PacketWasNotDispatched(err) {
			t.Fatal(err)
		}
	}
	if writes != 2 {
		t.Fatal(writes)
	}
}
