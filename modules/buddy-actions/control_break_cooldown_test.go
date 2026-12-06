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

func rejectedControlFixture(t *testing.T, item bool) (*Service, *fakeSession, *actionsv1.BreakControlRequest, func(time.Duration)) {
	t.Helper()
	s, f, advance := buffRig(t, 1, humanBreakSpell)
	activateEncounterWriter(t, s, f)
	f.world.Self.UnitFlags |= fleeingUnitFlag
	applyTestFear(s, 7399)
	r := exactFearRequest(s, humanBreakSpell)
	if item {
		f.world.SelfEquipmentKnown = true
		f.world.SelfEquipment = []*worldv1.EquipmentSlotState{{Slot: 12, SlotKnown: true, ItemGuid: 0x4000000000000091, Entry: 18854, MetadataKnown: true, StackCount: 1}}
		r.SpellId, r.ItemGuid, r.ItemSlot = pvpBreakSpell, f.world.SelfEquipment[0].ItemGuid, 12
	}
	return s, f, r, advance
}
func rejectControlPacket(t *testing.T, s *Service, count byte, spell uint32) {
	t.Helper()
	p := binary.LittleEndian.AppendUint32([]byte{count}, spell)
	p = append(p, 47)
	if _, err := s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGCastFailed, Payload: p}); err != nil {
		t.Fatal(err)
	}
}
func observeControlCooldown(t *testing.T, s *Service, spell, category, ms uint32) {
	t.Helper()
	p := binary.LittleEndian.AppendUint32([]byte{0, 1, 0}, humanBreakSpell)
	p = append(p, 0, 0, 1, 0)
	p = binary.LittleEndian.AppendUint32(p, spell)
	p = binary.LittleEndian.AppendUint16(p, 0)
	p = binary.LittleEndian.AppendUint16(p, uint16(category))
	p = binary.LittleEndian.AppendUint32(p, ms)
	p = binary.LittleEndian.AppendUint32(p, ms)
	if _, err := s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGInitialSpells, Payload: p}); err != nil {
		t.Fatal(err)
	}
}
func TestControlBreakPressDoesNotInventCooldownOrLoseRejection(t *testing.T) {
	for _, item := range []bool{false, true} {
		t.Run(map[bool]string{false: "spell", true: "item"}[item], func(t *testing.T) {
			s, f, r, _ := rejectedControlFixture(t, item)
			gcd := s.now().Add(1500 * time.Millisecond)
			s.nextHeal, s.nextAssist = gcd, gcd
			assertTypedPressAndServerRejection(t, s, f, r.SpellId, func() (*actionsv1.State, error) { return s.BreakControl(context.Background(), r) })
			if s.nextHeal != gcd || s.nextAssist != gcd || !s.spellReady[r.SpellId].IsZero() || len(s.categoryReady) != 0 {
				t.Fatal("press changed unrelated observations or invented a native cooldown", s.spellReady, s.categoryReady)
			}
			assertTypedPressAndServerRejection(t, s, f, r.SpellId, func() (*actionsv1.State, error) { return s.BreakControl(context.Background(), r) })
		})
	}
}
func TestControlBreakPressPreservesObservedServerCooldown(t *testing.T) {
	for _, item := range []bool{false, true} {
		t.Run(map[bool]string{false: "spell", true: "item"}[item], func(t *testing.T) {
			s, f, r, _ := rejectedControlFixture(t, item)
			observeControlCooldown(t, s, r.SpellId, 1182, 30000)
			observed := s.now().Add(30 * time.Second)
			if !s.serverSpellReady[r.SpellId].Equal(observed) {
				t.Fatal("server cooldown observation missing")
			}
			assertTypedPressAndServerRejection(t, s, f, r.SpellId, func() (*actionsv1.State, error) { return s.BreakControl(context.Background(), r) })
			if !s.serverSpellReady[r.SpellId].Equal(observed) {
				t.Fatal("press or rejection erased server cooldown", s.serverSpellReady)
			}
		})
	}
}
func TestControlBreakUnknownRejectsForeignAttributionAndKeepsDistinctPresses(t *testing.T) {
	for _, mode := range []string{"foreign_caster", "foreign_source", "wrong_count", "wrong_spell", "aura_refresh"} {
		t.Run(mode, func(t *testing.T) {
			s, f, r, _ := rejectedControlFixture(t, false)
			f.failSend = true
			first, err := s.BreakControl(context.Background(), r)
			if err != nil || first.GetLastSpellOperation().GetPhase() != "transport_unconfirmed_no_retry" {
				t.Fatal(first, err)
			}
			original := s.castPresses[0]
			count := s.castCount
			switch mode {
			case "foreign_caster":
				p := append(packedGUID(9), count)
				p = binary.LittleEndian.AppendUint32(p, r.SpellId)
				p = append(p, 47)
				s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGSpellFailure, Payload: p})
			case "foreign_source":
				p := smiteEvent(true, count, s.selfGUID)
				_, _, _, off, _ := castEvent(p)
				binary.LittleEndian.PutUint32(p[off-4:], r.SpellId)
				p[1] = 9
				s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGSpellGo, Payload: p})
			case "wrong_count":
				rejectControlPacket(t, s, count+1, r.SpellId)
			case "wrong_spell":
				rejectControlPacket(t, s, count, r.SpellId+1)
			case "aura_refresh":
				applyTestFear(s, 7399)
			}
			if original.view.ServerCastGo || original.view.ServerFailureKnown || original.view.EffectObserved || original.view.Phase != "transport_unconfirmed_no_retry" {
				t.Fatal("unrelated observation settled old UNKNOWN", original.view.String())
			}
			f.failSend = false
			assertTypedPressAndServerRejection(t, s, f, r.SpellId, func() (*actionsv1.State, error) { return s.BreakControl(context.Background(), r) })
			if original.view.Phase != "transport_unconfirmed_no_retry" || len(s.castPresses) != 2 {
				t.Fatal("new press overwrote old UNKNOWN", original.view.String())
			}
		})
	}
}
