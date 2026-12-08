package buddyactions

import (
	"context"
	"encoding/binary"
	"testing"
	"time"

	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func ownSelfGo(s *Service, item uint64, spell uint32) []byte {
	p := append(packedGUID(item), packedGUID(s.selfGUID)...)
	p = append(p, 1)
	p = binary.LittleEndian.AppendUint32(p, spell)
	p = binary.LittleEndian.AppendUint32(p, 0x100)
	p = binary.LittleEndian.AppendUint32(p, 17)
	p = append(p, 1)
	p = binary.LittleEndian.AppendUint64(p, s.selfGUID)
	p = append(p, 0)
	p = binary.LittleEndian.AppendUint32(p, 0)
	return p
}

// Arlen spammed Desperate Prayer into NOT_READY because the client never
// observed its own cooldown start after the cast GO.
func TestOwnSpellGoStartsObservedSpellAndCategoryCooldown(t *testing.T) {
	const desperatePrayer = 19242
	s, f, advance := buffRig(t, 5, desperatePrayer)
	r, ok := s.learnedContractsLocked()[desperatePrayer]
	if !ok || r.CooldownMs == 0 && r.CategoryCooldownMs == 0 {
		t.Fatalf("catalog cooldown missing: %+v", r)
	}
	self := f.world.Self
	if !s.healRankAvailableLocked(self, r) {
		t.Fatal("ready spell must start available")
	}
	// Another unit's GO or an item-cast GO must not start our spell cooldown.
	s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGSpellGo, Payload: ownSelfGo(s, 0x4000000000000091, desperatePrayer)})
	if s.spellOnCooldownLocked(r) {
		t.Fatal("item-cast GO started the spell cooldown")
	}
	s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGSpellGo, Payload: ownSelfGo(s, s.selfGUID, desperatePrayer)})
	if !s.spellOnCooldownLocked(r) || s.healRankAvailableLocked(self, r) {
		t.Fatal("own cast GO did not make the cooldown spell unavailable")
	}
	advance(time.Duration(max(r.CooldownMs, r.CategoryCooldownMs))*time.Millisecond + time.Millisecond)
	if s.spellOnCooldownLocked(r) {
		t.Fatal("cooldown did not expire")
	}
}
