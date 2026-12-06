package buddyactions

import (
	"context"
	"encoding/binary"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func applyTestFear(s *Service, spell uint32) {
	p := buffAura(s.selfGUID, 123, 5, spell, 8000)
	if spell != 0 {
		p[len(packedGUID(s.selfGUID))+5] ^= 0x10 | 0x80
	}
	s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGAuraUpdate, Payload: p})
}

func exactFearRequest(s *Service, spell uint32) *actionsv1.BreakControlRequest {
	a := s.buffAuras[s.selfGUID].slots[5]
	return &actionsv1.BreakControlRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: spell, AuraSlot: 5, AuraRevision: a.revision, AuraSpellId: a.spell}
}
func exactFearBreak(s *Service, w *worldv1.SnapshotResponse, spell uint32) bool {
	r := exactFearRequest(s, spell)
	if spell == pvpBreakSpell && len(w.SelfEquipment) > 0 {
		r.ItemGuid = w.SelfEquipment[0].ItemGuid
		r.ItemSlot = w.SelfEquipment[0].Slot
	}
	_, err := s.BreakControl(context.Background(), r)
	return err == nil
}
func TestSelectedControlBreakAlwaysWritesWithoutMovement(t *testing.T) {
	for _, spell := range []uint32{humanBreakSpell, 7744, 18499, 20589, 20594, 6346} {
		s, f, _ := buffRig(t, 1, spell)
		s.state.MotionUnconfirmed = true
		applyTestFear(s, 7399)
		request := exactFearRequest(s, spell)
		for press := 0; press < 2; press++ {
			assertTypedPressAndServerRejection(t, s, f, spell, func() (*actionsv1.State, error) { return s.BreakControl(context.Background(), request) })
		}
		if countPackets(f, opcode.MSGMoveStop) != 0 || !s.state.MotionUnconfirmed {
			t.Fatal("spell press changed motion custody", f.packets)
		}
	}
}

func TestControlBreakItemPressKeepsExactWireSourceAndServerReceipt(t *testing.T) {
	s, f, advance := buffRig(t, 9)
	const item = 0x4000000000012345
	f.world.SelfEquipmentKnown = true
	f.world.SelfEquipment = []*worldv1.EquipmentSlotState{{
		Slot: 13, SlotKnown: true, MetadataKnown: true, ItemGuid: item, Entry: 18854, StackCount: 1,
	}}
	ctx := context.Background()
	applyTestFear(s, 7399)
	if !exactFearBreak(s, f.world, pvpBreakSpell) {
		t.Fatal("Lua-selected item press vetoed before feared flag")
	}
	f.world.Self.UnitFlags |= fleeingUnitFlag
	f.world.SelfEquipment[0].Slot = 6
	if !exactFearBreak(s, f.world, pvpBreakSpell) {
		t.Fatal("Lua-selected item slot was vetoed")
	}
	f.world.SelfEquipment[0].Slot = 13
	if !exactFearBreak(s, f.world, pvpBreakSpell) || len(f.packets) != 3 {
		t.Fatal("valid trinket was not used")
	}
	p := f.packets[2]
	if p.Opcode != opcode.CMSGUseItem || len(p.Payload) != 24 || p.Payload[0] != 255 || p.Payload[1] != 13 ||
		binary.LittleEndian.Uint32(p.Payload[3:]) != pvpBreakSpell || binary.LittleEndian.Uint64(p.Payload[7:]) != item {
		t.Fatal("wrong equipped item packet", p)
	}
	receipt := append(packedGUID(item), packedGUID(s.selfGUID)...)
	receipt = append(receipt, s.castCount)
	receipt = binary.LittleEndian.AppendUint32(receipt, pvpBreakSpell)
	receipt = binary.LittleEndian.AppendUint32(receipt, 0x100)
	receipt = binary.LittleEndian.AppendUint32(receipt, 17)
	receipt = append(receipt, 1)
	receipt = binary.LittleEndian.AppendUint64(receipt, s.selfGUID)
	receipt = append(receipt, 0)
	receipt = binary.LittleEndian.AppendUint32(receipt, 0)
	foreign := append([]byte(nil), receipt...)
	foreign[1]++
	s.OnPacket(ctx, &modv1.WorldPacket{Opcode: opcode.SMSGSpellGo, Payload: foreign})
	if !s.state.CastPending || s.supportOp.view.ServerCastGo {
		t.Fatal("foreign item source fell through to generic cast settlement", s.stateLocked())
	}
	s.OnPacket(ctx, &modv1.WorldPacket{Opcode: opcode.SMSGSpellGo, Payload: receipt})
	if s.state.CastPending || !s.supportOp.view.ServerCastGo {
		t.Fatal("own implicit-self item cast did not settle")
	}
	applyTestFear(s, 0)
	advance(time.Minute)
	if s.isObservedFearLocked(s.buffAuras[s.selfGUID].slots[5]) {
		t.Fatal("removed fear still seen")
	}
	applyTestFear(s, 7399)
	if len(f.packets) != 3 {
		t.Fatal("aura observations automatically replayed an item press", f.packets)
	}
	if !exactFearBreak(s, f.world, pvpBreakSpell) || len(f.packets) != 4 {
		t.Fatal("new intentional item press suppressed", f.packets)
	}
}

func TestSelectedControlBreakDoesNotRequireNativeAuraPermission(t *testing.T) {
	s, f, advance := buffRig(t, 1, humanBreakSpell)
	applyTestFear(s, 676)
	request := exactFearRequest(s, humanBreakSpell)
	assertTypedPressAndServerRejection(t, s, f, request.SpellId, func() (*actionsv1.State, error) { return s.BreakControl(context.Background(), request) })
	applyTestFear(s, 7399)
	advance(8 * time.Second)
	assertTypedPressAndServerRejection(t, s, f, request.SpellId, func() (*actionsv1.State, error) { return s.BreakControl(context.Background(), request) })
}
