package buddyactions

import (
	"bytes"
	"context"
	"encoding/binary"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

func gossipTestMenu(npc uint64) []byte {
	p := binary.LittleEndian.AppendUint64(nil, npc)
	for _, v := range []uint32{0, 301, 2, 0} {
		p = binary.LittleEndian.AppendUint32(p, v)
	}
	p = append(p, 0, 0)
	p = binary.LittleEndian.AppendUint32(p, 0)
	p = append(p, []byte("Speak.\x00\x00")...)
	p = binary.LittleEndian.AppendUint32(p, 7)
	p = append(p, 1, 1)
	p = binary.LittleEndian.AppendUint32(p, 37)
	p = append(p, []byte("Explain.\x00A phrase?\x00")...)
	p = binary.LittleEndian.AppendUint32(p, 0)
	return p
}

func TestOrdinaryGossipReceivedMenuAndOneSelectedWire(t *testing.T) {
	ctx := context.Background()
	x := walkedToFlightmaster(t)
	if _, err := x.s.ReleaseInteraction(ctx, &actionsv1.InteractionRelease{Owner: "exploration", Token: x.token}); err != nil {
		t.Fatal(err)
	}
	lease, err := x.s.AcquireIdleInteraction(ctx, &actionsv1.IdleInteractionRequest{SessionId: x.s.sessionID, SelfGuid: x.s.selfGUID, VisitId: 1, Owner: "exploration", LeaseMs: 30000})
	if err != nil {
		t.Fatal(err)
	}
	npc := x.f.lookupCreatures[x.npc]
	npc.NpcFlagsKnown, npc.NpcFlags = true, 1
	clearSight := true
	x.s.crowdControlSight = func(_ context.Context, _ string, _ uint32, from, to position) (bool, error) {
		if from != x.s.pos || to.x != npc.X {
			t.Fatalf("wrong ray %v -> %v", from, to)
		}
		return clearSight, nil
	}
	req := &actionsv1.GossipRequest{SessionId: x.s.sessionID, SelfGuid: x.s.selfGUID, VisitId: 1, Token: lease.Token, NpcGuid: x.npc}
	view := func() *actionsv1.GossipObservationResponse {
		t.Helper()
		v, err := x.s.GossipObservation(ctx, &emptypb.Empty{})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	refuse := func(r *actionsv1.GossipRequest) {
		t.Helper()
		before := len(x.f.packets)
		if _, err := x.s.GossipInteract(ctx, r); err == nil || len(x.f.packets) != before {
			t.Fatalf("unexpected dispatch %v, count %d, error %v", r, len(x.f.packets)-before, err)
		}
	}
	send := func(r *actionsv1.GossipRequest) *actionsv1.GossipObservationResponse {
		t.Helper()
		v, err := x.s.GossipInteract(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	receive := func(op uint32, p []byte) {
		t.Helper()
		_, err := x.s.OnPacket(ctx, &modv1.WorldPacket{Opcode: op, Payload: p, TransportScope: clonePortalScope(x.f.portalCoreScope)})
		if err != nil {
			t.Fatal(err)
		}
	}
	other := proto.Clone(req).(*actionsv1.GossipRequest)
	other.VisitId++
	refuse(other)
	other = proto.Clone(req).(*actionsv1.GossipRequest)
	other.Token = "foreign"
	refuse(other)
	clearSight = false
	refuse(req)
	clearSight = true
	npc.X += 8
	refuse(req)
	npc.X -= 8
	writes := len(x.f.packets)
	v := send(req)
	if !v.GetOperation().GetTransportWritten() || !v.Operation.Pending || v.Menu != nil ||
		!bytes.Equal(x.f.packets[writes].Payload, binary.LittleEndian.AppendUint64(nil, x.npc)) || x.f.packets[writes].Opcode != opcode.CMSGGossipHello || x.f.packets[writes].TransportScope == nil {
		t.Fatal(v)
	}
	send(req)
	if len(x.f.packets) != writes+1 {
		t.Fatal("replayed hello")
	}
	raw := gossipTestMenu(x.npc)
	receive(opcode.SMSGGossipMessage, raw)
	v = view()
	if v.Operation.Pending || v.Operation.Phase != "menu_observed" || v.ReceivedMenus != 1 || v.HelloWrites != 1 || len(v.GetMenu().GetOptions()) != 2 ||
		v.Menu.Options[0].OptionId != 0 || v.Menu.Options[1].OptionId != 7 || v.Menu.Options[1].BoxMoney != 37 || !v.Menu.Options[1].Coded || v.Menu.Options[1].Text != "Explain." {
		t.Fatal(v)
	}
	selectReq := proto.Clone(req).(*actionsv1.GossipRequest)
	selectReq.ExpectedRevision = v.Revision
	selectReq.Selection = &actionsv1.GossipSelection{MenuSequence: v.Menu.Sequence, MenuId: v.Menu.MenuId, OptionId: proto.Uint32(7), Code: proto.String("snow")}
	refuse(selectReq) // the prompt's cost was not accepted
	selectReq.Selection.ExpectedBoxMoney = 37
	receive(opcode.SMSGGossipMessage, raw)
	refuse(selectReq) // even a byte-identical replacement has a new sequence
	selectReq.Selection.MenuSequence = view().Menu.Sequence
	bad := proto.Clone(selectReq).(*actionsv1.GossipRequest)
	bad.Selection.OptionId = proto.Uint32(1)
	refuse(bad)
	bad = proto.Clone(selectReq).(*actionsv1.GossipRequest)
	bad.Selection.Code = proto.String("bad\x00text")
	refuse(bad)
	v = send(selectReq)
	want := binary.LittleEndian.AppendUint64(nil, x.npc)
	want = binary.LittleEndian.AppendUint32(want, 0)
	want = binary.LittleEndian.AppendUint32(want, 7)
	want = append(want, []byte("snow\x00")...)
	if len(x.f.packets) != writes+2 || x.f.packets[writes+1].Opcode != opcode.CMSGGossipSelectOption || !bytes.Equal(x.f.packets[writes+1].Payload, want) ||
		v.SelectionWrites != 1 || v.Menu != nil || !v.Operation.Pending {
		t.Fatal(v)
	}
	send(selectReq)
	receive(opcode.SMSGGossipComplete, nil)
	v = view()
	if len(x.f.packets) != writes+2 || v.Operation.Phase != "menu_closed" || v.Operation.Pending || v.ReceivedCloses != 1 || v.Menu != nil {
		t.Fatal(v)
	}
	req.ExpectedRevision = v.Revision
	x.f.failSend = true
	v = send(req)
	if !v.Operation.Pending || !v.Operation.TransportUnknown || v.Operation.TransportWritten {
		t.Fatal(v)
	}
	x.f.failSend = false
	count := len(x.f.packets)
	receive(opcode.SMSGGossipComplete, nil)
	receive(opcode.SMSGGossipMessage, append(raw, 0))
	receive(opcode.SMSGGossipMessage, raw)
	if got := send(req); !got.Operation.Pending || !got.Operation.TransportUnknown || got.ReceivedMenus != 3 || x.s.state.MalformedPackets != 1 {
		t.Fatal(got)
	}
	if len(x.f.packets) != count {
		t.Fatal("replayed uncertain interaction")
	}
	// A new distinct Lua press is admitted. The uncertain press keeps its own
	// record and is never replayed; the realm's next menu from that NPC may
	// answer either press, so it is recorded but not credited.
	next := proto.Clone(req).(*actionsv1.GossipRequest)
	next.ExpectedRevision = v.Revision
	got := send(next)
	old := got.GetSupersededOperations()
	if len(x.f.packets) != count+1 || x.f.packets[count].Opcode != opcode.CMSGGossipHello || !got.Operation.Pending || !got.Operation.TransportWritten ||
		got.SupersededUnresolved != 1 || len(old) != 1 || old[0].Phase != "superseded_unresolved" || !old[0].TransportUnknown || old[0].Pending || old[0].Revision != v.Revision {
		t.Fatal("new press refused or the uncertain press lost its own record", got)
	}
	receive(opcode.SMSGGossipMessage, raw)
	if v = view(); v.Operation.Pending || v.Operation.Phase != "menu_observed" || !v.Operation.CorrelationAmbiguous {
		t.Fatal("the next same-NPC menu was credited to the new press", v.Operation)
	}
}

// A press whose write was uncertain ends its custody at a visit change, like a
// written press: the conversation it might have opened cannot outlive the visit.
func TestUncertainGossipPressEndsAtVisitChange(t *testing.T) {
	ctx := context.Background()
	x := walkedToFlightmaster(t)
	if _, err := x.s.ReleaseInteraction(ctx, &actionsv1.InteractionRelease{Owner: "exploration", Token: x.token}); err != nil {
		t.Fatal(err)
	}
	lease, err := x.s.AcquireIdleInteraction(ctx, &actionsv1.IdleInteractionRequest{SessionId: x.s.sessionID, SelfGuid: x.s.selfGUID, VisitId: 1, Owner: "exploration", LeaseMs: 30000})
	if err != nil {
		t.Fatal(err)
	}
	npc := x.f.lookupCreatures[x.npc]
	npc.NpcFlagsKnown, npc.NpcFlags = true, 1
	x.s.crowdControlSight = func(context.Context, string, uint32, position, position) (bool, error) { return true, nil }
	x.f.failSend = true
	v, err := x.s.GossipInteract(ctx, &actionsv1.GossipRequest{SessionId: x.s.sessionID, SelfGuid: x.s.selfGUID, VisitId: 1, Token: lease.Token, NpcGuid: x.npc})
	if err != nil || !v.Operation.Pending || !v.Operation.TransportUnknown {
		t.Fatal("fixture must hold an uncertain hello", v, err)
	}
	encounterTestPacket(t, x.s, opcode.SMSGNewWorld, make([]byte, 20))
	v, _ = x.s.GossipObservation(ctx, &emptypb.Empty{})
	if v.Operation.Pending || v.Operation.Phase != "visit_ended_without_response" || !v.Operation.TransportUnknown {
		t.Fatal("an uncertain press outlived its visit", v.Operation)
	}
}
