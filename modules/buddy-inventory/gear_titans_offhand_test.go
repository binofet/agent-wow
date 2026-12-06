package buddyinventory

import (
	"context"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	inventoryv1 "github.com/agent-wow/agent-wow/modules/buddy-inventory/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"testing"
)

type gearGripPeer struct {
	*fakeInventory
	book  *actionsv1.SpellToolkitState
	reads int
}

func (f *gearGripPeer) InvokeModule(ctx context.Context, r *modv1.InvokeModuleRequest, opts ...grpc.CallOption) (*modv1.InvokeModuleResponse, error) {
	if r.Module == "buddy-actions" && r.Method == "spell_toolkit" {
		f.mu.Lock()
		f.reads++
		out := proto.Clone(f.book)
		f.mu.Unlock()
		value, err := anypb.New(out)
		return &modv1.InvokeModuleResponse{Result: value}, err
	}
	return f.fakeInventory.InvokeModule(ctx, r, opts...)
}
func titanOffhandFixture(t *testing.T) (*Service, *gearGripPeer, *inventoryv1.EquipGearRequest) {
	t.Helper()
	s, f, r := fixtureWeapon(t, false)
	f.w.SelfSkills[1] = &worldv1.SkillState{Slot: 1, SkillId: 55, Value: 1, MaxValue: 300}
	f.w.SelfSkills[2] = &worldv1.SkillState{Slot: 2, SkillId: dualWieldSkill, Value: 1, MaxValue: 300}
	candidate := s.metadata[r.Source.Entry]
	candidate.subclass, candidate.inventoryType = 8, 17
	s.metadata[r.Source.Entry] = candidate
	old := s.metadata[f.w.SelfEquipment[15].Entry]
	old.subclass, old.inventoryType = 8, 17
	s.metadata[f.w.SelfEquipment[15].Entry] = old
	f.w.SelfEquipment[16] = &worldv1.EquipmentSlotState{Slot: 16, SlotKnown: true}
	peer := &gearGripPeer{fakeInventory: f, book: &actionsv1.SpellToolkitState{SessionId: "body", SelfGuid: s.selfGUID, SpellbookKnown: true, SpellbookRevision: 1, Spells: []*actionsv1.KnownSpell{{SpellId: 46917}}}}
	s.session = peer
	st := stateInventory(t, s)
	r.RequestId, r.EquipmentSlot, r.ExpectedEquippedItemGuid, r.ExpectedOffhandItemGuid, r.RequireConservativeUpgrade = "offhand-twohand", 16, 0, 0, false
	r.ExpectedRevision, r.ExpectedInventoryRevision, r.ExpectedEquipmentRevision = st.Revision, st.InventoryRevision, st.EquipmentRevision
	return s, peer, r
}
func TestTitansGripEmptyOffhandIsObservedAndActuallyEquipped(t *testing.T) {
	s, f, r := titanOffhandFixture(t)
	beforeMain := proto.Clone(f.w.SelfEquipment[15])
	if f.reads == 0 || s.titanGrip != gripPresent {
		t.Fatal("empty offhand skipped relevant current passive observation")
	}
	v, e := validateWorld(f.w, s.selfGUID)
	if e != nil {
		t.Fatal(e)
	}
	eq, _ := equipmentView(v)
	rows := gearPlacements(f.w, s.metadata[r.Source.Entry], eq, s.metadata, s.titanGrip, f.w.InventoryBags[0].Slots[2])
	if len(rows) != 2 || rows[1].EquipmentSlot != 16 || !rows[1].MechanicalExecutable {
		t.Fatal("legal second hand absent", rows)
	}
	f.afterSend = func(p *modv1.SendPacketRequest) {
		if p.Opcode != opcode.CMSGAutoequipItemSlot {
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		item := f.w.InventoryBags[0].Slots[2]
		f.w.SelfEquipment[16] = &worldv1.EquipmentSlotState{Slot: 16, SlotKnown: true, ItemGuid: item.ItemGuid, Entry: item.Entry, StackCount: 1, MetadataKnown: true, DurabilityKnown: item.DurabilityKnown, Durability: item.Durability, MaxDurability: item.MaxDurability, EnhancementsKnown: item.EnhancementsKnown, HasEnhancements: item.HasEnhancements, EnhancementDetails: item.EnhancementDetails}
		f.w.InventoryBags[0].Slots[2] = &worldv1.BackpackSlot{Slot: 2}
		f.w.InventoryRevision++
		f.w.SelfEquipmentRevision++
	}
	if _, e = s.EquipGear(context.Background(), r); e != nil {
		t.Fatal(e)
	}
	op := waitInventory(t, s).Operation
	if op.Status != "CONFIRMED" || !op.InventoryConfirmed || !op.EquipmentConfirmed || op.DisplacedOffhandItemGuid != 0 || !proto.Equal(beforeMain, f.w.SelfEquipment[15]) || len(f.packets) != 1 || f.packets[0].Payload[8] != 16 {
		t.Fatal("offhand effect not exact", op, f.packets)
	}
}
func TestTitansGripOffhandRefusesMissingProofAndFinalPassiveLoss(t *testing.T) {
	for _, name := range []string{"missing_skill", "missing_grip", "foreign_grip", "staff_main", "staff_incoming", "final_grip_loss"} {
		t.Run(name, func(t *testing.T) {
			s, f, r := titanOffhandFixture(t)
			switch name {
			case "missing_skill":
				f.w.SelfSkills[2].SkillId, f.w.SelfSkills[2].Value, f.w.SelfSkills[2].MaxValue = 0, 0, 0
			case "missing_grip":
				f.book.Spells = nil
			case "foreign_grip":
				f.book.SessionId = "foreign"
			case "staff_main":
				m := s.metadata[f.w.SelfEquipment[15].Entry]
				m.subclass = 10
				s.metadata[f.w.SelfEquipment[15].Entry] = m
			case "staff_incoming":
				m := s.metadata[r.Source.Entry]
				m.subclass = 10
				s.metadata[r.Source.Entry] = m
			case "final_grip_loss":
				f.afterRenew = func() { f.mu.Lock(); defer f.mu.Unlock(); f.book.Spells = nil }
			}
			if name != "final_grip_loss" {
				st := stateInventory(t, s)
				r.ExpectedRevision = st.Revision
			}
			_, _ = s.EquipGear(context.Background(), r)
			op := waitInventory(t, s).Operation
			if len(f.packets) != 0 || op == nil || op.Status != "BLOCKED" || op.TransportWritten {
				t.Fatal("missing current hand proof wrote", name, op, f.packets)
			}
		})
	}
}
func TestTitansGripCompatibleTwohandMainAllowsShieldAndHeldItem(t *testing.T) {
	s, f, _ := titanOffhandFixture(t)
	v, _ := validateWorld(f.w, s.selfGUID)
	eq, _ := equipmentView(v)
	f.w.SelfSkills[3] = &worldv1.SkillState{Slot: 3, SkillId: shieldSkill, Value: 1, MaxValue: 300}
	for _, inv := range []uint32{14, 23} {
		sub := uint32(0)
		if inv == 14 {
			sub = 6
		}
		m := itemMetadata{known: true, entry: 50311, class: 4, subclass: sub, inventoryType: inv, allowableClass: ^uint32(0), allowableRace: ^uint32(0)}
		p := gearPlacements(f.w, m, eq, s.metadata, gripPresent, nil)[0]
		if !p.MechanicalExecutable {
			t.Fatal("compatible observed mainhand denied", p)
		}
		if p := gearPlacements(f.w, m, eq, s.metadata, gripUnknown, nil)[0]; p.MechanicalExecutable {
			t.Fatal("unknown passive admitted offhand", p)
		}
	}
}
