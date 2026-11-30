package buddyinventory

import (
	"context"
	"encoding/binary"
	"testing"

	inventoryv1 "github.com/agent-wow/agent-wow/modules/buddy-inventory/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

func socketFixture(t *testing.T) (*Service, *fakeInventory, *inventoryv1.SocketGemsRequest) {
	t.Helper()
	s, f := fixtureGear(t, false)
	f.a.SessionId, f.a.SelfGuid = "body", 6
	f.w.VisitRevision = 7
	f.w.Self.ClassId, f.w.Self.Level = 2, 60
	f.w.SelfMotionAuthority = &worldv1.OwnMotionAuthority{TransportScope: &modv1.TransportScope{ConnectionId: "socket-body", SelfGuid: 6, VisitBound: true, VisitRevision: 7}}
	gemRaw := metadataFixture(40123, 3, 4, 0, 0)
	prefix := 16 + len("Fixture") + 4
	binary.LittleEndian.PutUint32(gemRaw[prefix+7*4:], ^uint32(0))
	binary.LittleEndian.PutUint32(gemRaw[prefix+8*4:], ^uint32(0))
	binary.LittleEndian.PutUint32(gemRaw[prefix+19*4:], 1)
	binary.LittleEndian.PutUint32(gemRaw[len(gemRaw)-29*4+23*4:], 1299)
	gem, err := parseItemMetadata(gemRaw)
	if err != nil {
		t.Fatal(err)
	}
	if gem.stackable != 1 || gem.gemProperties != 1299 {
		t.Fatal("actual singleton gem query lost", gem)
	}
	s.metadata[40123], s.queried[40123] = gem, true
	targetRaw := metadataFixture(24083, 4, 3, 0, 0)
	for i, color := range []uint32{2, 8, 8} {
		binary.LittleEndian.PutUint32(targetRaw[len(targetRaw)-29*4+(16+2*i)*4:], color)
	}
	target, err := parseItemMetadata(targetRaw)
	if err != nil {
		t.Fatal(err)
	}
	s.metadata[24083], s.queried[24083] = target, true
	f.w.SelfEquipment[6] = &worldv1.EquipmentSlotState{Slot: 6, SlotKnown: true, ItemGuid: 0x400000000000ee00, Entry: 24083, StackCount: 1, MetadataKnown: true,
		EnhancementsKnown: true, HasEnhancements: true, EnhancementDetails: &worldv1.ItemEnhancementState{IdKnownMask: 4095, Enchantments: []*worldv1.ItemEnchantmentSlot{{Id: 2748}}}}
	q := &inventoryv1.SocketGemsRequest{SessionId: "body", SelfGuid: 6, RequestId: "socket-three", VisitRevision: 7, EquipmentSlot: 6,
		EquippedItemGuid: f.w.SelfEquipment[6].ItemGuid, EquippedEntry: 24083, ExpectedSocketEnchantmentIds: make([]uint32, 3)}
	for i := uint32(0); i < 3; i++ {
		x := &worldv1.BackpackSlot{Slot: i, ItemGuid: 0x400000000000ff00 + uint64(i), Entry: 40123, StackCount: 1, MetadataKnown: true}
		f.w.InventoryBags[0].Slots[i] = x
		q.Gems = append(q.Gems, &inventoryv1.SocketGem{SocketIndex: i, Source: ref(x)})
	}
	st := stateInventory(t, s)
	q.ExpectedRevision, q.ExpectedInventoryRevision, q.ExpectedEquipmentRevision = st.Revision, st.InventoryRevision, st.EquipmentRevision
	return s, f, q
}

type unsentSocketFixture struct {
	*fakeInventory
	entered, release chan struct{}
}

func (f *unsentSocketFixture) SendPacket(ctx context.Context, p *modv1.SendPacketRequest, opts ...grpc.CallOption) (*emptypb.Empty, error) {
	if p.Opcode != opcode.CMSGSocketGems {
		return f.fakeInventory.SendPacket(ctx, p, opts...)
	}
	close(f.entered)
	<-f.release
	return nil, modcb.PacketNotDispatchedError("final socket visit changed")
}

func TestSocketKnownUnsentCannotAcquireLaterUnrelatedEffects(t *testing.T) {
	s, f, q := socketFixture(t)
	sink := &unsentSocketFixture{fakeInventory: f, entered: make(chan struct{}), release: make(chan struct{})}
	s.session = sink
	if _, err := s.SocketGems(context.Background(), q); err != nil {
		t.Fatal(err)
	}
	<-sink.entered
	close(sink.release)
	st := waitInventory(t, s)
	if st.Operation.Status != "BLOCKED" || st.Operation.TransportWritten || st.TransportWrites != 0 {
		t.Fatal(st.Operation)
	}
	applySocketFixture(f, q, true, true)
	st = stateInventory(t, s)
	if st.Operation.Socketing.EffectConfirmed || st.Operation.Status != "BLOCKED" {
		t.Fatal("known-unsent operation acquired later effect", st.Operation)
	}
}

func TestSocketBoundaryAndServerErrorNeverMakeUnknownReplayable(t *testing.T) {
	for _, boundary := range []bool{false, true} {
		t.Run(map[bool]string{false: "matching_error", true: "visit_changed"}[boundary], func(t *testing.T) {
			s, f, q := socketFixture(t)
			written := make(chan struct{})
			f.sendError = true
			f.afterSend = func(p *modv1.SendPacketRequest) {
				if p.Opcode == opcode.CMSGSocketGems {
					close(written)
				}
			}
			if _, err := s.SocketGems(context.Background(), q); err != nil {
				t.Fatal(err)
			}
			<-written
			if boundary {
				s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGTransferPending})
			} else {
				body := binary.LittleEndian.AppendUint64([]byte{4}, q.EquippedItemGuid)
				body = binary.LittleEndian.AppendUint64(body, 0)
				body = append(body, 0)
				s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGInventoryChangeFailure, Payload: body})
				s.mu.Lock()
				s.active.cancel()
				s.mu.Unlock()
			}
			st := waitInventory(t, s)
			if st.Operation.Status != "OUTCOME_UNCONFIRMED" || st.Operation.Socketing.EffectConfirmed || !boundary && !st.Operation.ServerErrorObserved {
				t.Fatal(st.Operation)
			}
			if boundary {
				applySocketFixture(f, q, true, true)
				if got := stateInventory(t, s).Operation; got.Status != "OUTCOME_UNCONFIRMED" || got.Socketing.EffectConfirmed {
					t.Fatal("retired visit acquired effect", got)
				}
			}
			if _, err := s.SocketGems(context.Background(), q); err != nil {
				t.Fatal("same ID must return retained original", err)
			}
			next := proto.Clone(q).(*inventoryv1.SocketGemsRequest)
			next.RequestId = "never-retry"
			next.ExpectedRevision = stateInventory(t, s).Revision
			if _, err := s.SocketGems(context.Background(), next); err == nil {
				t.Fatal("new ID bypassed unknown")
			}
		})
	}
}

func applySocketFixture(f *fakeInventory, q *inventoryv1.SocketGemsRequest, remove, enhance bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if remove {
		for _, g := range q.Gems {
			f.w.InventoryBags[0].Slots[g.Source.Slot] = &worldv1.BackpackSlot{Slot: g.Source.Slot}
		}
		f.w.InventoryRevision++
	}
	if enhance {
		for _, g := range q.Gems {
			f.w.SelfEquipment[q.EquipmentSlot].EnhancementDetails.Enchantments = append(f.w.SelfEquipment[q.EquipmentSlot].EnhancementDetails.Enchantments, &worldv1.ItemEnchantmentSlot{Slot: 2 + g.SocketIndex, Id: 3526})
		}
		f.w.SelfEquipmentRevision++
	}
}

func TestSocketGemsRequiresBothExactEffectsAndNeverReplays(t *testing.T) {
	for _, lost := range []bool{false, true} {
		t.Run(map[bool]string{false: "written", true: "ambiguous_callback"}[lost], func(t *testing.T) {
			s, f, q := socketFixture(t)
			f.sendError = lost
			f.afterSend = func(p *modv1.SendPacketRequest) {
				if p.Opcode != opcode.CMSGSocketGems {
					return
				}
				if len(p.Payload) != 32 || binary.LittleEndian.Uint64(p.Payload) != q.EquippedItemGuid || p.TransportScope.GetConnectionId() != "socket-body" {
					t.Errorf("ordinary socket packet/scope %v", p)
				}
				for _, g := range q.Gems {
					if binary.LittleEndian.Uint64(p.Payload[8+8*g.SocketIndex:]) != g.Source.ItemGuid {
						t.Error("wrong gem GUID")
					}
				}
				applySocketFixture(f, q, true, true)
			}
			if _, err := s.SocketGems(context.Background(), q); err != nil {
				t.Fatal(err)
			}
			st := waitInventory(t, s)
			if st.Operation.Status != "CONFIRMED" || !st.Operation.Socketing.EffectConfirmed || !st.Operation.InventoryConfirmed || !st.Operation.EquipmentConfirmed || st.Operation.TransportWritten == lost || !st.Operation.LeaseReleased {
				t.Fatal(st.Operation)
			}
			if _, err := s.SocketGems(context.Background(), q); err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			n := 0
			for _, p := range f.packets {
				if p.Opcode == opcode.CMSGSocketGems {
					n++
				}
			}
			if n != 1 {
				t.Fatal("replayed", n)
			}
		})
	}
}

func TestSocketGemsPartialEvidenceRetainsUnknownUntilExactLateResult(t *testing.T) {
	for _, first := range []string{"gems_removed", "sockets_changed"} {
		t.Run(first, func(t *testing.T) {
			s, f, q := socketFixture(t)
			written := make(chan struct{})
			f.sendError = true
			f.afterSend = func(p *modv1.SendPacketRequest) {
				if p.Opcode == opcode.CMSGSocketGems {
					applySocketFixture(f, q, first == "gems_removed", first == "sockets_changed")
					close(written)
				}
			}
			if _, err := s.SocketGems(context.Background(), q); err != nil {
				t.Fatal(err)
			}
			<-written
			s.mu.Lock()
			s.active.cancel()
			s.mu.Unlock()
			st := waitInventory(t, s)
			if st.Operation.Status != "OUTCOME_UNCONFIRMED" || st.Operation.Socketing.EffectConfirmed {
				t.Fatal(st.Operation)
			}
			changed := proto.Clone(q).(*inventoryv1.SocketGemsRequest)
			changed.RequestId = "not-a-retry"
			changed.ExpectedRevision = st.Revision
			if _, err := s.SocketGems(context.Background(), changed); err == nil {
				t.Fatal("new ID bypassed unknown")
			}
			applySocketFixture(f, q, first != "gems_removed", first != "sockets_changed")
			st = stateInventory(t, s)
			if st.Operation.Status != "CONFIRMED" || !st.Operation.Socketing.EffectConfirmed {
				t.Fatal("exact late evidence not retained", st.Operation)
			}
		})
	}
}

func TestSocketGemsRejectsChangedSourcesAndVisitBeforePhysicalWrite(t *testing.T) {
	for _, fault := range []string{"gem_changed", "target_changed", "socket_changed", "unknown_socket", "meta_socket", "gem_reference", "visit_after_lease", "scope_after_lease"} {
		t.Run(fault, func(t *testing.T) {
			s, f, q := socketFixture(t)
			switch fault {
			case "gem_changed":
				q.Gems[1].Source.ItemGuid++
			case "target_changed":
				q.EquippedItemGuid++
			case "socket_changed":
				q.ExpectedSocketEnchantmentIds[1] = 123
			case "unknown_socket":
				f.w.SelfEquipment[6].EnhancementDetails.IdKnownMask = 3
			case "meta_socket":
				m := s.metadata[24083]
				m.socketColors[1] = 1
				s.metadata[24083] = m
			case "gem_reference":
				m := s.metadata[40123]
				m.gemProperties = 0
				s.metadata[40123] = m
			case "visit_after_lease":
				f.afterLease = func() { f.mu.Lock(); f.w.VisitRevision++; f.mu.Unlock() }
			case "scope_after_lease":
				f.afterLease = func() {
					f.mu.Lock()
					f.w.SelfMotionAuthority.TransportScope.ConnectionId = "replacement"
					f.mu.Unlock()
				}
			}
			st, err := s.SocketGems(context.Background(), q)
			if err == nil && st.Active {
				st = waitInventory(t, s)
			}
			if err == nil && st.Operation.Status != "BLOCKED" {
				t.Fatal(st.Operation)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			for _, p := range f.packets {
				if p.Opcode == opcode.CMSGSocketGems {
					t.Fatal("invalid source wrote", fault)
				}
			}
		})
	}
}
