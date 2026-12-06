package buddyactions

import (
	"bytes"
	"context"
	"fmt"
	"github.com/agent-wow/agent-wow/pkg/spellcast"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	buddyworld "github.com/agent-wow/agent-wow/modules/buddy-world"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
)

// Preserve the real public World request boundary; the remaining snapshot is
// the same deterministic observed actor fixture used by normal CastSpell tests.
type strictGenericWorld struct {
	*fakeSession
	validator *buddyworld.Service
	queries   []*worldv1.SnapshotRequest
}

func (f *strictGenericWorld) InvokeModule(ctx context.Context, r *modv1.InvokeModuleRequest, opts ...grpc.CallOption) (*modv1.InvokeModuleResponse, error) {
	if r.Module == "buddy-world" && r.Method == "snapshot" {
		query := &worldv1.SnapshotRequest{}
		if err := r.Request.UnmarshalTo(query); err != nil {
			return nil, err
		}
		f.queries = append(f.queries, proto.Clone(query).(*worldv1.SnapshotRequest))
		if _, err := f.validator.Snapshot(ctx, query); err != nil {
			return nil, err
		}
	}
	return f.fakeSession.InvokeModule(ctx, r, opts...)
}
func strictGenericRig(t *testing.T) (*Service, *fakeSession, *strictGenericWorld) {
	t.Helper()
	s, f, _ := genericCastRig(t)
	w := &strictGenericWorld{fakeSession: f, validator: buddyworld.NewService(s.selfGUID)}
	s.session = w
	return s, f, w
}
func TestGenericLearnedPlayerBuffUsesActualWorldRequestContract(t *testing.T) {
	for _, spell := range []uint32{1243, 20217} {
		t.Run(fmt.Sprint(spell), func(t *testing.T) {
			s, f, w := strictGenericRig(t)
			s.applySpellbookLocked(map[uint32]bool{spell: true})
			request := genericRequest(s, spell)
			request.Targets = &actionsv1.SpellCastTargets{Mask: 2, ObjectGuid: 3}
			result, err := s.CastSpell(context.Background(), request)
			if err != nil || len(f.packets) != 1 || f.packets[0].Opcode != opcode.CMSGCastSpell || !result.CastPending || !result.LastSpellOperation.TransportWritten || result.LastSpellOperation.EffectObserved {
				t.Fatal("observed learned player cast refused or effect invented", result, err, f.packets)
			}
			if len(w.queries) != 0 {
				t.Fatal("player was used as NPC lookup or object coverage lost", w.queries)
			}
		})
	}
}
func TestGenericTargetSnapshotPreservesNPCObjectCorpseAndOwnedItem(t *testing.T) {
	const npc = uint64(0xf130000063000001)
	const object = uint64(0xf110000063000001)
	const corpse = uint64(0xf101000000000001)
	const item = uint64(0x4000000000000042)
	for _, kind := range []string{"npc", "gameobject", "corpse", "owned_item"} {
		t.Run(kind, func(t *testing.T) {
			s, f, w := strictGenericRig(t)
			r := genericRequest(s, 133)
			switch kind {
			case "npc":
				r.Targets = &actionsv1.SpellCastTargets{Mask: 2, ObjectGuid: npc}
				f.lookupCreatures = map[uint64]*worldv1.CreatureState{npc: {Guid: npc, Present: true, MapKnown: true, MapId: f.world.Self.MapId}}
			case "gameobject":
				r.Targets = &actionsv1.SpellCastTargets{Mask: 0x800, ObjectGuid: object}
				f.world.NearbyGatheringObjects = []*worldv1.GameObjectState{{Guid: object, Present: true, MapKnown: true, MapId: f.world.Self.MapId}}
			case "corpse":
				r.Targets = &actionsv1.SpellCastTargets{Mask: 0x200, ObjectGuid: corpse}
				f.world.PlayerCorpses = []*worldv1.CorpseState{{Guid: corpse, Present: true, MapKnown: true, MapId: f.world.Self.MapId}}
			case "owned_item":
				r.Targets = &actionsv1.SpellCastTargets{Mask: 16, ItemGuid: item}
				f.world.BackpackKnown = true
				f.world.Backpack = []*worldv1.BackpackSlot{{ItemGuid: item, Entry: 42, StackCount: 1}}
			}
			if _, err := s.CastSpell(context.Background(), r); err != nil || len(f.packets) != 1 {
				t.Fatal(kind, err, f.packets)
			}
			want, err := spellcast.Encode(f.packets[0].Payload[0], r)
			if err != nil || !bytes.Equal(want, f.packets[0].Payload) || len(w.queries) != 0 {
				t.Fatal("exact selected target changed or observation became permission", w.queries, err)
			}
		})
	}
}
func TestGenericPressDoesNotRequireWorldSnapshotAndKeepsEarlierUnknown(t *testing.T) {
	for _, kind := range []string{"absent", "visit", "body", "world_error", "unknown_write"} {
		t.Run(kind, func(t *testing.T) {
			s, f, w := strictGenericRig(t)
			r := genericRequest(s, 133)
			r.Targets = &actionsv1.SpellCastTargets{Mask: 2, ObjectGuid: 3}
			switch kind {
			case "absent":
				f.world.Owner.Present = false
			case "visit":
				f.world.VisitRevision = 2
			case "body":
				f.world.Self.Guid = 4
			case "world_error":
				f.failSnapshot = true
			case "unknown_write":
				f.failSend = true
			}
			out, err := s.CastSpell(context.Background(), r)
			if err != nil || len(f.packets) != 1 || len(w.queries) != 0 {
				t.Fatal("World read gated a well-formed press", out, err, w.queries)
			}
			old := s.supportOp
			before := proto.Clone(&old.view)
			f.failSend = false
			if _, err := s.CastSpell(context.Background(), r); err != nil || len(f.packets) != 2 || !proto.Equal(before, &old.view) {
				t.Fatal("distinct new press modified/vetoed older outcome", err)
			}
		})
	}
}
