package buddyactions

import (
	"context"
	"encoding/binary"
	"strings"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/metadata"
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

// Live: Arlen pressed Desperate Prayer through the ordinary heal press path.
// The press handler consumed its own count-bound GO before the cooldown
// mirror ran, so the spent rank stayed "available" and Lua re-pressed it
// into NOT_READY for its whole two-minute cooldown instead of Flash Heal.
func TestPressedSpellGoStillStartsObservedCooldown(t *testing.T) {
	const desperatePrayer = 19242
	s, f, _ := buffRig(t, 5, desperatePrayer)
	self := f.world.Self
	self.Health = self.MaxHealth / 2
	r := s.learnedContractsLocked()[desperatePrayer]
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("agentwow-policy-spell", strings.Repeat("a", 64)))
	result, err := s.CastHeal(ctx, &actionsv1.CastHealRequest{
		SessionId: s.sessionID, SelfGuid: s.selfGUID, TargetGuid: s.selfGUID, SpellId: desperatePrayer,
	})
	if err != nil || !result.GetCastPending() || countPackets(f, opcode.CMSGCastSpell) != 1 {
		t.Fatalf("press = %v, %v", result, err)
	}
	goPacket := ownSelfGo(s, s.selfGUID, desperatePrayer)
	_, n, _ := readGUID(goPacket)
	_, m, _ := readGUID(goPacket[n:])
	goPacket[n+m] = s.castCount
	if _, err := s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGSpellGo, Payload: goPacket}); err != nil {
		t.Fatal(err)
	}
	if st := state(t, s); st.ServerCastGo == 0 && st.GetLastSpellOperation().GetServerCastGo() == false {
		t.Fatalf("GO was not bound to the press: %v", st)
	}
	if !s.spellOnCooldownLocked(r) || s.healRankAvailableLocked(self, r) {
		t.Fatal("pressed cast GO did not make the cooldown rank unavailable")
	}
}
