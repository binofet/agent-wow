package buddyworld

import (
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"testing"
)

func visibleSlot(t *testing.T, a *worldv1.PlayerAppearance, slot uint32) *worldv1.PlayerVisibleItem {
	t.Helper()
	if a == nil {
		t.Fatal("missing public appearance")
	}
	for _, v := range a.VisibleItems {
		if v.Slot == slot {
			return v
		}
	}
	t.Fatalf("missing slot %d", slot)
	return nil
}

func TestObservedPublicVisibleItemsSelfOwnerNearbyAndUpdates(t *testing.T) {
	s := NewService(1)
	packet(t, s, opcode.SMSGLoginVerifyWorld, login())
	const slot = 15
	const field = playerVisibleItemFirst + 2*slot
	const packed = uint32(1900 | 283<<16)
	fields := vitalFields()
	fields[field] = 19019
	fields[field+1] = packed
	fields[playerFlags] = 0xc00
	packet(t, s, opcode.SMSGUpdateObject, createFixture(1, fields))
	packet(t, s, opcode.SMSGUpdateObject, createFixture(3, fields))
	r := packet(t, s, opcode.SMSGUpdateObject, objectFixture(4, 4, fields))
	for _, p := range []*worldv1.PlayerState{r.Self, r.Owner, nearbyByGUID(t, r, 4)} {
		item := visibleSlot(t, p.Appearance, slot)
		if item.EntryId == nil || *item.EntryId != 19019 || item.PackedEnchantment == nil || *item.PackedEnchantment != packed {
			t.Fatal("lost public slot words", item)
		}
		empty := visibleSlot(t, p.Appearance, 0)
		if empty.EntryId == nil || *empty.EntryId != 0 || empty.PackedEnchantment == nil || *empty.PackedEnchantment != 0 {
			t.Fatal("CREATE zero baseline lost", empty)
		}
		if p.Appearance.PlayerFlags == nil || *p.Appearance.PlayerFlags != 0xc00 {
			t.Fatal("public hide flags lost", p)
		}
	}
	if s.state.nearbyPlayers[4].equipmentKnown || s.state.nearbyPlayers[4].equipment != [19]uint64{} {
		t.Fatal("visible gear granted private equipment state")
	}
	r = packet(t, s, opcode.SMSGUpdateObject, deltaFixture(4, map[int]uint32{field: 0}))
	item := visibleSlot(t, nearbyByGUID(t, r, 4).Appearance, slot)
	if item.EntryId == nil || *item.EntryId != 0 || item.GetPackedEnchantment() != packed {
		t.Fatal("entry-only delta overwrote enchant", item)
	}
	bad := append(deltaFixture(4, map[int]uint32{field: 1, field + 1: 0}), 0xff)
	r = packet(t, s, opcode.SMSGUpdateObject, bad)
	item = visibleSlot(t, nearbyByGUID(t, r, 4).Appearance, slot)
	if item.GetEntryId() != 0 || item.GetPackedEnchantment() != packed {
		t.Fatal("malformed visible delta committed", item)
	}
	r = packet(t, s, opcode.SMSGUpdateObject, deltaFixture(4, map[int]uint32{field + 1: 0, unitHealth: 0, playerFlags: 0}))
	p := nearbyByGUID(t, r, 4)
	item = visibleSlot(t, p.Appearance, slot)
	if p.Health != 0 || item.PackedEnchantment == nil || *item.PackedEnchantment != 0 || p.Appearance.PlayerFlags == nil || *p.Appearance.PlayerFlags != 0 {
		t.Fatal("death/known zero lost", p)
	}
	r = packet(t, s, opcode.SMSGNewWorld, login())
	if r.Self.Appearance != nil || r.Owner.Appearance != nil || len(r.NearbyPlayers) != 0 {
		t.Fatal("visit retained visible items")
	}
}

func TestVisibleItemUnknownPresenceIsIndependent(t *testing.T) {
	p := observed{guid: 1, present: true}
	if a := playerAppearance(p, false); a != nil {
		t.Fatal("invented appearance", a)
	}
	p.visibleItems[15][1] = 1 << 16
	p.visibleItemKnown[15][1] = true
	a := playerAppearance(p, false)
	item := visibleSlot(t, a, 15)
	if item.EntryId != nil || item.PackedEnchantment == nil || *item.PackedEnchantment != 1<<16 || a.PlayerFlags != nil {
		t.Fatal("unknown fields became zero facts", a)
	}
	clearPlayerAppearance(&p)
	if a := playerAppearance(p, false); a != nil {
		t.Fatal("clear retained public gear", a)
	}
}
