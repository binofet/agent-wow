package buddyworld

import (
	"context"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"testing"
)

func TestOwnKeyringUsesActualPrivateSlotsAndCurrentOwnedItem(t *testing.T) {
	s := NewIndependentService(1)
	packet(t, s, opcode.SMSGLoginVerifyWorld, login())
	fields := vitalFields()
	fields[playerKeyringFirst+12] = uint32(carriedItemGUID & 0xffffffff)
	fields[playerKeyringFirst+13] = uint32(carriedItemGUID >> 32)
	packet(t, s, opcode.SMSGUpdateObject, createFixture(1, fields))
	q := &worldv1.OwnKeyringRequest{SelfGuid: 1, VisitRevision: s.state.visitRevision}
	r, err := s.Read(context.Background(), q)
	if err != nil || r.Known {
		t.Fatal("missing item metadata invented key", r, err)
	}
	packet(t, s, opcode.SMSGUpdateObject, objectFixture(carriedItemGUID, 1, map[int]uint32{3: 18249, 6: 1, 0xe: 1}))
	r, err = s.Read(context.Background(), q)
	if err != nil || !r.Known || len(r.Slots) != 32 || r.Slots[6].ItemGuid != carriedItemGUID || r.Slots[6].Bag != 255 || r.Slots[6].Slot != 6 || r.Slots[6].Entry != 18249 {
		t.Fatal("actual keyring slot lost", r, err)
	}
	for n := uint64(1000); n < 1000+maxItems+10; n++ {
		packet(t, s, opcode.SMSGUpdateObject, objectFixture(uint64(0x4000)<<48|n, 1, map[int]uint32{3: 159, 6: 1, 0xe: 1}))
	}
	r, err = s.Read(context.Background(), q)
	if err != nil || !r.Known || r.Slots[6].ItemGuid != carriedItemGUID || len(s.state.items) > maxItems {
		t.Fatal("bounded cache discarded the observed carried key", r, err)
	}
	revision := r.InventoryRevision
	packet(t, s, opcode.SMSGUpdateObject, deltaFixture(1, map[int]uint32{playerKeyringFirst + 12: 0, playerKeyringFirst + 13: 0}))
	r, err = s.Read(context.Background(), q)
	if err != nil || !r.Known || r.InventoryRevision <= revision || r.Slots[6].ItemGuid != 0 {
		t.Fatal("key removal not observed atomically", r, err)
	}
	if _, err = s.Read(context.Background(), &worldv1.OwnKeyringRequest{SelfGuid: 3, VisitRevision: q.VisitRevision}); err == nil {
		t.Fatal("foreign keyring admitted")
	}
}
func TestOwnKeyringPartialAndForeignFieldsDoNotCreateOwnership(t *testing.T) {
	s := NewIndependentService(1)
	packet(t, s, opcode.SMSGLoginVerifyWorld, login())
	packet(t, s, opcode.SMSGUpdateObject, deltaFixture(1, map[int]uint32{playerKeyringFirst: 1}))
	if s.state.keyringView().baseline {
		t.Fatal("partial update invented baseline")
	}
	packet(t, s, opcode.SMSGUpdateObject, createFixture(3, map[int]uint32{playerKeyringFirst: 1}))
	if s.state.players[0].keyringKnown {
		t.Fatal("foreign CREATE supplied own keys")
	}
}
