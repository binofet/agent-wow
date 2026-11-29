package buddyquestitems

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	qv1 "github.com/agent-wow/agent-wow/modules/buddy-quest-items/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/emptypb"
)

// Uses the normal module callbacks with a real build-12340 item/target pair.
// The action does not require the holiday quest or an out-of-combat owner.
type objectItemTestSession struct {
	*fixture
	afterQuery     func()
	beforeSnapshot func()
	beforeReturn   func()
	writes         []*modv1.SendPacketRequest
	writeErr       error
	templateEntry  uint32
	templateSpell  uint32
	talents        *actionsv1.TalentStateResponse
}

func (f *objectItemTestSession) InvokeModule(ctx context.Context, in *modv1.InvokeModuleRequest, opts ...grpc.CallOption) (*modv1.InvokeModuleResponse, error) {
	if in.Module == "buddy-actions" && in.Method == "talent_state" && f.talents != nil {
		var q actionsv1.TalentStateRequest
		if err := in.Request.UnmarshalTo(&q); err != nil || q.SessionId != "body" || q.SelfGuid != 4 {
			return nil, errors.New("incorrect talent body")
		}
		body, err := anypb.New(f.talents)
		return &modv1.InvokeModuleResponse{Result: body}, err
	}
	if in.Module == "buddy-world" && in.Method == "snapshot" {
		var query worldv1.SnapshotRequest
		if err := in.Request.UnmarshalTo(&query); err != nil || query.CreatureEntry != 0 || query.GameObjectEntry != 0 && query.GameObjectEntry != 148418 {
			return nil, errors.New("incorrect current object lookup")
		}
		if f.beforeSnapshot != nil {
			f.beforeSnapshot()
		}
		body, err := anypb.New(f.w)
		return &modv1.InvokeModuleResponse{Result: body}, err
	}
	return f.fixture.InvokeModule(ctx, in, opts...)
}
func (f *objectItemTestSession) SendPacket(ctx context.Context, in *modv1.SendPacketRequest, opts ...grpc.CallOption) (*emptypb.Empty, error) {
	switch in.Opcode {
	case opcode.CMSGItemQuerySingle:
		if !bytes.Equal(in.Payload, u32(f.templateEntry)) {
			return nil, errors.New("incorrect template query")
		}
		p := bucketFixture()
		binary.LittleEndian.PutUint32(p, f.templateEntry)
		at := 16 + len("Water Bucket") + 4 + 22*4 + 8 + 24 + 28 + 12
		binary.LittleEndian.PutUint32(p[at:], f.templateSpell)
		f.emit(opcode.SMSGItemQuerySingleResponse, p)
		if f.afterQuery != nil {
			f.afterQuery()
		}
	case opcode.CMSGUseItem:
		f.writes = append(f.writes, proto.Clone(in).(*modv1.SendPacketRequest))
		if f.beforeReturn != nil {
			f.beforeReturn()
		}
		return &emptypb.Empty{}, f.writeErr
	default:
		return nil, errors.New("unexpected packet")
	}
	return &emptypb.Empty{}, nil
}
func objectItemRig(t *testing.T) (*Service, *objectItemTestSession, *qv1.UseItemOnObjectRequest) {
	t.Helper()
	s, f := rig(t)
	q := &qv1.UseItemOnObjectRequest{SessionId: "body", RequestId: "use_one", SelfGuid: 4, VisitRevision: 2,
		Source: &qv1.ItemBinding{Bag: 0, Slot: 5, ItemGuid: itemGUID, Entry: 10460, Count: 1}, ExpectedInventoryRevision: f.w.InventoryRevision,
		SpellId: 12253, ObjectGuid: 17370386252808847370, ObjectEntry: 148418, ExpectedObjectPositionRevision: 7}
	f.w.VisitRevision = 2
	f.w.Self.MapId = 109
	f.w.Self.UnitFlags = 0x80008
	f.w.SelfQuestLogKnown = false
	f.w.SelfQuestLog = nil
	f.a.SessionId, f.a.SelfGuid = "body", 4
	f.a.AutoAttacking = true
	f.w.SelfMotionAuthority = &worldv1.OwnMotionAuthority{SelfGuid: 4, VisitRevision: 2, TransportScope: &modv1.TransportScope{SelfGuid: 4, ConnectionId: "socket", MapId: 109, VisitBound: true, VisitRevision: 9}}
	f.w.RequestedGameObjects = []*worldv1.GameObjectState{{Guid: q.ObjectGuid, Entry: q.ObjectEntry, MapId: 109, MapKnown: true, Present: true, PositionKnown: true, PositionRevision: 7, TypeKnown: true, GameObjectType: 10, FlagsKnown: true, Flags: 32, StateKnown: true, State: 1}}
	f.w.InventoryBags[0].Slots[5] = &worldv1.BackpackSlot{Slot: 5, ItemGuid: itemGUID, Entry: 10460, StackCount: 1, MetadataKnown: true}
	session := &objectItemTestSession{fixture: f, templateEntry: q.Source.Entry, templateSpell: q.SpellId}
	s.session = session
	return s, session, q
}
func TestOwnedItemOnObservedGameObjectThroughNormalModule(t *testing.T) {
	t.Run("combat use and separate scoped realm and inventory receipts", func(t *testing.T) {
		s, f, q := objectItemRig(t)
		ctx := context.Background()
		r, err := s.UseItemOnObject(ctx, q)
		if err != nil || !r.GetTransportWritten() || r.OwnCastGoObserved || r.InventoryConsumedObserved || len(f.writes) != 1 {
			t.Fatal(r, err, len(f.writes))
		}
		pkt := f.writes[0]
		expected := []byte{255, 28, byte(r.CastCount)}
		expected = binary.LittleEndian.AppendUint32(expected, 12253)
		expected = binary.LittleEndian.AppendUint64(expected, itemGUID)
		expected = append(expected, 0, 0, 0, 0, 0)
		expected = binary.LittleEndian.AppendUint32(expected, 0x800)
		expected = append(expected, packed(q.ObjectGuid)...)
		if !bytes.Equal(pkt.Payload, expected) || pkt.TransportScope.GetVisitRevision() != 9 {
			t.Fatalf("item bytes %x / scope %v", pkt.Payload, pkt.TransportScope)
		}
		emit := func(guid uint64, scope *modv1.TransportScope) {
			body := castFixture(true, itemGUID, 4, byte(r.CastCount), 12253, nil)
			binary.LittleEndian.PutUint32(body[len(body)-4:], 0x800)
			body = append(body, packed(guid)...)
			_, _ = s.OnPacket(ctx, &modv1.WorldPacket{Opcode: opcode.SMSGSpellGo, Payload: body, TransportScope: scope})
		}
		get := func() *qv1.ItemOnObjectReceipt {
			r, err := s.ItemOnObjectReceipt(ctx, &qv1.ItemOnObjectReceiptRequest{SessionId: "body", SelfGuid: 4, RequestId: q.RequestId})
			if err != nil {
				t.Fatal(err)
			}
			return r
		}
		other := proto.Clone(pkt.TransportScope).(*modv1.TransportScope)
		other.VisitRevision++
		emit(q.ObjectGuid, other)
		emit(q.ObjectGuid+1, pkt.TransportScope)
		if get().OwnCastGoObserved {
			t.Fatal("unrelated cast was credited")
		}
		emit(q.ObjectGuid, pkt.TransportScope)
		if r = get(); !r.OwnCastGoObserved || r.InventoryConsumedObserved {
			t.Fatal(r)
		}
		again := proto.Clone(q).(*qv1.UseItemOnObjectRequest)
		again.RequestId = "new_id_same_expendable"
		if _, err := s.UseItemOnObject(ctx, again); err == nil || len(f.writes) != 1 {
			t.Fatal("spent charge could be replayed before inventory confirmation")
		}
		f.w.InventoryRevision++
		f.w.InventoryBags[0].Slots[5] = &worldv1.BackpackSlot{Slot: 5}
		if r = get(); !r.InventoryConsumedObserved || r.Phase != "own_cast_and_consumption_observed" {
			t.Fatal(r)
		}
		if r, err = s.UseItemOnObject(ctx, q); err != nil || !r.OwnCastGoObserved || len(f.writes) != 1 {
			t.Fatal(r, err, len(f.writes))
		}
	})
	t.Run("known socket refusal cannot acquire later inventory evidence", func(t *testing.T) {
		s, f, q := objectItemRig(t)
		f.writeErr = modcb.PacketNotDispatchedError("visit changed before write")
		f.beforeReturn = func() {
			f.w.InventoryRevision++
			f.w.InventoryBags[0].Slots[5] = &worldv1.BackpackSlot{Slot: 5}
			during, err := s.ItemOnObjectReceipt(context.Background(), &qv1.ItemOnObjectReceiptRequest{SessionId: "body", SelfGuid: 4, RequestId: q.RequestId})
			if err != nil || during.InventoryConsumedObserved {
				t.Fatal("credited inventory before transport returned", during, err)
			}
		}
		r, err := s.UseItemOnObject(context.Background(), q)
		if err != nil || r.Phase != "not_dispatched" || r.TransportWritten || r.WriteUnconfirmed {
			t.Fatal(r, err)
		}
		f.w.InventoryRevision++
		f.w.InventoryBags[0].Slots[5] = &worldv1.BackpackSlot{Slot: 5}
		r, err = s.ItemOnObjectReceipt(context.Background(), &qv1.ItemOnObjectReceiptRequest{SessionId: "body", SelfGuid: 4, RequestId: q.RequestId})
		if err != nil || r.InventoryConsumedObserved || r.Phase != "not_dispatched" {
			t.Fatal(r, err)
		}
	})
	t.Run("realm refusal during inventory read", func(t *testing.T) {
		s, f, q := objectItemRig(t)
		ctx := context.Background()
		r, err := s.UseItemOnObject(ctx, q)
		if err != nil || !r.TransportWritten {
			t.Fatal(r, err)
		}
		f.beforeSnapshot = func() {
			body := append([]byte{byte(r.CastCount)}, u32(q.SpellId)...)
			body = append(body, 97)
			_, _ = s.OnPacket(ctx, &modv1.WorldPacket{Opcode: opcode.SMSGCastFailed, Payload: body, TransportScope: f.writes[0].TransportScope})
			f.w.InventoryRevision++
			f.w.InventoryBags[0].Slots[5] = &worldv1.BackpackSlot{Slot: 5}
		}
		r, err = s.ItemOnObjectReceipt(ctx, &qv1.ItemOnObjectReceiptRequest{SessionId: "body", SelfGuid: 4, RequestId: q.RequestId})
		if err != nil || r.GetServerFailureCode() != 97 || r.InventoryConsumedObserved {
			t.Fatal(r, err)
		}
	})
	t.Run("slot removed during template read", func(t *testing.T) {
		s, f, q := objectItemRig(t)
		f.afterQuery = func() { f.w.InventoryBags[0].Slots[5].ItemGuid++ }
		r, err := s.UseItemOnObject(context.Background(), q)
		if err != nil || r.Phase != "not_dispatched" || r.TransportAttempted || len(f.writes) != 0 {
			t.Fatal(r, err)
		}
	})
	t.Run("uncertain write never repeats and exact rejection is retained", func(t *testing.T) {
		s, f, q := objectItemRig(t)
		ctx := context.Background()
		f.writeErr = errors.New("connection outcome unknown")
		r, err := s.UseItemOnObject(ctx, q)
		if err != nil || !r.WriteUnconfirmed || r.TransportWritten {
			t.Fatal(r, err)
		}
		if r, err = s.UseItemOnObject(ctx, q); err != nil || !r.WriteUnconfirmed || len(f.writes) != 1 {
			t.Fatal(r, err)
		}
		other := proto.Clone(q).(*qv1.UseItemOnObjectRequest)
		other.RequestId = "different"
		if _, err := s.UseItemOnObject(ctx, other); err == nil || len(f.writes) != 1 {
			t.Fatal("new ID replayed uncertain use")
		}
		body := append([]byte{byte(r.CastCount)}, u32(12253)...)
		body = append(body, 97)
		_, _ = s.OnPacket(ctx, &modv1.WorldPacket{Opcode: opcode.SMSGCastFailed, Payload: body, TransportScope: f.writes[0].TransportScope})
		r, err = s.UseItemOnObject(ctx, q)
		if err != nil || !r.WriteUnconfirmed || r.GetServerFailureCode() != 97 || r.Phase != "server_rejected" || len(f.writes) != 1 {
			t.Fatal(r, err)
		}
	})
}
