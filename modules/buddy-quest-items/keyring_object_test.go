package buddyquestitems

import (
	"context"
	"encoding/binary"
	"errors"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	qv1 "github.com/agent-wow/agent-wow/modules/buddy-quest-items/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"testing"
)

type keyringObjectSession struct {
	*objectItemTestSession
	keys   *worldv1.OwnKeyringResponse
	ground *actionsv1.GameObjectGroundResponse
}

func (f *keyringObjectSession) InvokeModule(ctx context.Context, q *modv1.InvokeModuleRequest, opts ...grpc.CallOption) (*modv1.InvokeModuleResponse, error) {
	var value proto.Message
	switch {
	case q.Module == "buddy-world" && q.Method == "snapshot":
		value = f.w
	case q.Module == "buddy-world" && q.Method == "own_keyring":
		value = f.keys
	case q.Module == "buddy-actions" && q.Method == modcb.OwnedKeyGuardMethod:
		request := &actionsv1.GameObjectItemGuardRequest{}
		if err := q.Request.UnmarshalTo(request); err != nil {
			return nil, err
		}
		result := &actionsv1.GameObjectItemGuardResponse{SourceScope: f.ground.SourceScope}
		if request.ExpectedWorldPacketCount != f.ground.WorldPacketCount {
			result.NotDispatched = true
			result.Reason = "changed ground proof"
		} else {
			_, err := f.objectItemTestSession.SendPacket(ctx, &modv1.SendPacketRequest{Opcode: opcode.CMSGUseItem, Payload: request.Payload, TransportScope: f.ground.SourceScope})
			if err == nil {
				result.TransportWritten = true
			} else {
				result.WriteUnconfirmed = true
			}
		}
		value = result
	default:
		return f.objectItemTestSession.InvokeModule(ctx, q, opts...)
	}
	a, e := anypb.New(value)
	return &modv1.InvokeModuleResponse{Result: a}, e
}
func keyringObjectRig(t *testing.T) (*Service, *keyringObjectSession, *qv1.UseItemOnObjectRequest) {
	s, f, q := objectItemRig(t)
	q.Source.Bag, q.Source.Slot, q.Source.Entry = 255, 6, 18249
	q.SpellId = 3366
	q.ObjectEntry = 177221
	q.ObjectGuid = uint64(0xf110)<<48 | uint64(q.ObjectEntry)<<24 | 10
	q.InteractionToken = "owned_idle"
	f.templateEntry, f.templateSpell = q.Source.Entry, q.SpellId
	f.a.InteractionOwner = "exploration"
	f.w.ObservedPackets = 7
	f.w.InventoryBags[0].Slots[5] = &worldv1.BackpackSlot{Slot: 5}
	object := f.w.RequestedGameObjects[0]
	object.Guid, object.Entry, object.GameObjectType = q.ObjectGuid, q.ObjectEntry, 0
	keys := &worldv1.OwnKeyringResponse{SelfGuid: q.SelfGuid, VisitRevision: q.VisitRevision, Known: true, InventoryRevision: q.ExpectedInventoryRevision, WorldPacketCount: 7}
	for n := uint32(0); n < 32; n++ {
		keys.Slots = append(keys.Slots, &worldv1.BackpackSlot{Bag: 255, Slot: n})
	}
	keys.Slots[6] = &worldv1.BackpackSlot{Bag: 255, Slot: 6, ItemGuid: q.Source.ItemGuid, Entry: 18249, StackCount: 1, MetadataKnown: true}
	session := &keyringObjectSession{objectItemTestSession: f, keys: keys, ground: &actionsv1.GameObjectGroundResponse{SourceScope: f.w.SelfMotionAuthority.TransportScope, Object: object, WorldPacketCount: 7}}
	s.session = session
	return s, session, q
}
func TestOwnedKeyringObjectUsesExistingWriterAndNeverRepeats(t *testing.T) {
	s, f, q := keyringObjectRig(t)
	r, e := s.UseItemOnObject(context.Background(), q)
	if e != nil || !r.GetTransportWritten() || len(f.writes) != 1 {
		t.Fatal(r, e, f.writes)
	}
	p := f.writes[0].Payload
	if p[0] != 255 || p[1] != 92 || binary.LittleEndian.Uint32(p[3:]) != 3366 || binary.LittleEndian.Uint64(p[7:]) != q.Source.ItemGuid || binary.LittleEndian.Uint32(p[20:]) != 0x800 {
		t.Fatal("key provenance or wire slot lost", p)
	}
	r, e = s.UseItemOnObject(context.Background(), q)
	if e != nil || !r.TransportWritten || len(f.writes) != 1 {
		t.Fatal("original key request replayed", r, e)
	}
}
func TestOwnedKeyringObjectRefusesUnavailableOrReplacedProof(t *testing.T) {
	for _, kind := range []string{"missing token", "unknown keys", "wrong owner", "changed inventory", "changed packet count", "wrong slot", "ground changed", "wrong use spell"} {
		t.Run(kind, func(t *testing.T) {
			s, f, q := keyringObjectRig(t)
			switch kind {
			case "missing token":
				q.InteractionToken = ""
			case "unknown keys":
				f.keys.Known = false
			case "wrong owner":
				f.keys.SelfGuid++
			case "changed inventory":
				f.keys.InventoryRevision++
			case "changed packet count":
				f.keys.WorldPacketCount++
			case "wrong slot":
				f.keys.Slots[6].Slot++
			case "wrong use spell":
				q.SpellId = 3365
			case "ground changed":
				f.ground.WorldPacketCount++
			}
			r, e := s.UseItemOnObject(context.Background(), q)
			if len(f.writes) != 0 || e == nil && r.GetPhase() != "not_dispatched" {
				t.Fatal("unsafe key use wrote", r, e)
			}
		})
	}
}

func TestOwnedKeyringObjectUnknownRetainsOriginalAndBlocksReplacement(t *testing.T) {
	s, f, q := keyringObjectRig(t)
	f.writeErr = errors.New("partial transport write")
	r, e := s.UseItemOnObject(context.Background(), q)
	if e != nil || !r.WriteUnconfirmed || r.TransportWritten || len(f.writes) != 1 {
		t.Fatal(r, e)
	}
	repeated, e := s.UseItemOnObject(context.Background(), q)
	if e != nil || !proto.Equal(r, repeated) || len(f.writes) != 1 {
		t.Fatal("unknown use replayed", repeated, e)
	}
	replacement := proto.Clone(q).(*qv1.UseItemOnObjectRequest)
	replacement.RequestId = "replacement"
	if _, e = s.UseItemOnObject(context.Background(), replacement); e == nil || len(f.writes) != 1 {
		t.Fatal("replacement bypassed original unknown", e)
	}
}
