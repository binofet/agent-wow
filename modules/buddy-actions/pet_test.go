package buddyactions

import (
	"bytes"
	"context"
	"encoding/binary"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

const testPet = uint64(0xf14000045e000017)

// serverPetSpells builds the realm's SMSG_PET_SPELLS for a summoned succubus:
// bar slots 0-2 commands, 3-6 spells, 7-9 react states, then the spell list
// and one cooldown, as Player::PetSpellInitialize writes it.
func serverPetSpells(guid uint64) []byte {
	p := binary.LittleEndian.AppendUint64(nil, guid)
	if guid == 0 {
		return p
	}
	p = binary.LittleEndian.AppendUint16(p, 17) // succubus
	p = binary.LittleEndian.AppendUint32(p, 0)  // duration
	p = append(p, 1, 1)                         // defensive, follow
	p = binary.LittleEndian.AppendUint16(p, 0)
	for _, slot := range []uint32{
		2 | 0x07<<24, 1 | 0x07<<24, 0 | 0x07<<24,
		11780 | 0xC1<<24, 6358 | 0x81<<24, 11785 | 0x81<<24, 7870 | 0x81<<24,
		2 | 0x06<<24, 1 | 0x06<<24, 0 | 0x06<<24,
	} {
		p = binary.LittleEndian.AppendUint32(p, slot)
	}
	p = append(p, 2)
	p = binary.LittleEndian.AppendUint32(p, 11780|0xC1<<24)
	p = binary.LittleEndian.AppendUint32(p, 6358|0x81<<24)
	p = append(p, 1)
	p = binary.LittleEndian.AppendUint32(p, 11780)
	p = binary.LittleEndian.AppendUint16(p, 0)
	p = binary.LittleEndian.AppendUint32(p, 9000)
	return binary.LittleEndian.AppendUint32(p, 0)
}

func TestPetBarObservationAndExactPetPresses(t *testing.T) {
	s, f, _ := summoningFixture(t)
	ctx := context.Background()
	press := func(kind string, value uint32, target uint64, enabled bool) (*actionsv1.PetActionResponse, error) {
		return s.PetAction(ctx, &actionsv1.PetActionRequest{SessionId: s.sessionID, SelfGuid: 1, VisitId: 1, PetGuid: testPet, Kind: kind, Value: value, TargetGuid: target, Enabled: enabled})
	}
	// No pet bar yet: the identity is unknown, so nothing is written.
	if _, err := press("command", 1, 0, false); err == nil || len(f.packets) != 0 {
		t.Fatal("pressed for an unobserved pet", err)
	}
	s.OnPacket(ctx, &modv1.WorldPacket{Opcode: opcode.SMSGPetSpells, Payload: serverPetSpells(testPet)})
	s.mu.Lock()
	obs := s.petObservationLocked(s.now())
	s.mu.Unlock()
	if !obs.Known || obs.PetGuid != testPet || obs.Family != 17 || obs.ReactState != 1 || obs.CommandState != 1 || len(obs.Spells) != 4 {
		t.Fatalf("pet bar %+v", obs)
	}
	if obs.Spells[0].SpellId != 11780 || !obs.Spells[0].Autocast || obs.Spells[0].CooldownMsAtBar != 9000 ||
		obs.Spells[1].SpellId != 6358 || obs.Spells[1].Autocast {
		t.Fatalf("pet spells %+v", obs.Spells)
	}
	enemy := uint64(0xf130002c37000001)
	type want struct {
		code    uint32
		payload []byte
	}
	act := func(data uint32, target uint64) []byte {
		p := binary.LittleEndian.AppendUint64(nil, testPet)
		p = binary.LittleEndian.AppendUint32(p, data)
		return binary.LittleEndian.AppendUint64(p, target)
	}
	cases := []struct {
		kind    string
		value   uint32
		target  uint64
		enabled bool
		want    want
	}{
		{"command", 2, enemy, false, want{opcode.CMSGPetAction, act(0x07000002, enemy)}},
		{"command", 1, 0, false, want{opcode.CMSGPetAction, act(0x07000001, 0)}},
		{"reaction", 0, 0, false, want{opcode.CMSGPetAction, act(0x06000000, 0)}},
		{"spell", 6358, enemy, false, want{opcode.CMSGPetAction, act(0xC1000000|6358, enemy)}},
		{"autocast", 6358, 0, false, want{opcode.CMSGPetSpellAutocast, append(binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint64(nil, testPet), 6358), 0)}},
	}
	for i, c := range cases {
		r, err := press(c.kind, c.value, c.target, c.enabled)
		if err != nil || !r.TransportWritten || r.Sequence != uint64(i+1) || len(f.packets) != i+1 {
			t.Fatal(c.kind, r, err)
		}
		got := f.packets[i]
		if got.Opcode != c.want.code || !bytes.Equal(got.Payload, c.want.payload) || got.TransportScope.GetVisitRevision() != 9 {
			t.Fatalf("%s packet %x", c.kind, got.Payload)
		}
	}
	// Repeated presses of the same button are each written (no gameplay veto).
	if r, err := press("spell", 6358, enemy, false); err != nil || !r.TransportWritten {
		t.Fatal("repeat press refused", err)
	}
	n := len(f.packets)
	for name, r := range map[string]*actionsv1.PetActionRequest{
		"attack_without_target": {Kind: "command", Value: 2},
		"follow_with_target":    {Kind: "command", Value: 1, TargetGuid: enemy},
		"unknown_kind":          {Kind: "dismiss", Value: 3},
		"zero_spell":            {Kind: "spell"},
		"other_pet":             {Kind: "command", Value: 1, PetGuid: testPet + 1},
		"old_visit":             {Kind: "command", Value: 1, VisitId: 2},
	} {
		if r.PetGuid == 0 {
			r.PetGuid = testPet
		}
		if r.VisitId == 0 {
			r.VisitId = 1
		}
		r.SessionId, r.SelfGuid = s.sessionID, 1
		if _, err := s.PetAction(ctx, r); err == nil {
			t.Fatal("accepted", name)
		}
	}
	if len(f.packets) != n {
		t.Fatal("refused press still wrote")
	}
	// Failures and feedback are observations for Lua.
	s.OnPacket(ctx, &modv1.WorldPacket{Opcode: opcode.SMSGPetCastFailed, Payload: append(binary.LittleEndian.AppendUint32([]byte{0}, 6358), 12)})
	s.OnPacket(ctx, &modv1.WorldPacket{Opcode: opcode.SMSGPetActionFeedback, Payload: []byte{2}})
	s.mu.Lock()
	obs = s.petObservationLocked(s.now())
	s.mu.Unlock()
	if obs.LastCastFailure.GetSpellId() != 6358 || obs.LastCastFailure.GetResult() != 12 || obs.LastFeedback != 2 || obs.LastAction.GetValue() != 6358 {
		t.Fatalf("failure/feedback %+v", obs)
	}
	// The realm's empty bar removes the pet; old presses are now stale identity.
	s.OnPacket(ctx, &modv1.WorldPacket{Opcode: opcode.SMSGPetSpells, Payload: serverPetSpells(0)})
	if _, err := press("command", 1, 0, false); err == nil {
		t.Fatal("pressed for a removed pet")
	}
	s.mu.Lock()
	obs = s.petObservationLocked(s.now())
	s.mu.Unlock()
	if !obs.Known || obs.PetGuid != 0 || len(obs.Spells) != 0 {
		t.Fatalf("removed pet %+v", obs)
	}
	// Truncated frames are counted, not guessed.
	before := s.state.MalformedPackets
	s.OnPacket(ctx, &modv1.WorldPacket{Opcode: opcode.SMSGPetSpells, Payload: serverPetSpells(testPet)[:30]})
	if s.state.MalformedPackets != before+1 {
		t.Fatal("truncated pet bar accepted")
	}
}
