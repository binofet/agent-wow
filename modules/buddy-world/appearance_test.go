package buddyworld

import (
	"testing"

	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func TestObservedPlayerAppearanceWireFieldsAndLifecycle(t *testing.T) {
	s := NewService(1)
	r := packet(t, s, opcode.SMSGLoginVerifyWorld, login())
	if r.Self.Appearance != nil {
		t.Fatal("login position alone supplied appearance", r.Self.Appearance)
	}
	fields := vitalFields()
	fields[0x17] = 1 | 5<<8 | 1<<16
	fields[0x43], fields[0x44], fields[0x45] = 16004, 50, 1234
	fields[0x99], fields[0x9a] = 0x04030201, 0x88776605
	packet(t, s, opcode.SMSGUpdateObject, createFixture(1, fields))
	packet(t, s, opcode.SMSGUpdateObject, createFixture(3, fields))
	r = packet(t, s, opcode.SMSGUpdateObject, objectFixture(4, 4, fields))
	for _, player := range []*worldv1.PlayerState{r.Self, r.Owner, r.NearbyPlayers[0]} {
		a := player.Appearance
		if a == nil || !a.GenderKnown || a.Gender != 1 || a.DisplayId != 16004 || a.NativeDisplayId != 50 ||
			!a.MountDisplayKnown || a.MountDisplayId != 1234 || !a.CustomizationKnown ||
			a.Skin != 1 || a.Face != 2 || a.HairStyle != 3 || a.HairColor != 4 || a.FacialHair != 5 {
			t.Fatal("appearance wire fields did not round-trip", player)
		}
	}
	bad := append(deltaFixture(1, map[int]uint32{0x43: 51}), 0xff)
	r = packet(t, s, opcode.SMSGUpdateObject, bad)
	if r.Self.Appearance.DisplayId != 16004 {
		t.Fatal("malformed frame changed display", r.Self.Appearance)
	}
	r = packet(t, s, opcode.SMSGUpdateObject, deltaFixture(1, map[int]uint32{0x43: 50, 0x45: 0, 0x99: 0, 0x9a: 0}))
	if a := r.Self.Appearance; a.DisplayId != 50 || !a.MountDisplayKnown || a.MountDisplayId != 0 || !a.CustomizationKnown || a.HairStyle != 0 || a.FacialHair != 0 {
		t.Fatal("observed zero appearance fields failed to clear", a)
	}
	r = packet(t, s, opcode.SMSGNewWorld, login())
	if r.Self.Appearance != nil || r.Owner.Appearance != nil || len(r.NearbyPlayers) != 0 {
		t.Fatal("world change kept stale appearance", r)
	}
	r = packet(t, s, opcode.SMSGUpdateObject, createFixture(1, vitalFields()))
	if a := r.Self.Appearance; a == nil || !a.GenderKnown || a.Gender != 0 || !a.CustomizationKnown || a.Skin != 0 || !a.MountDisplayKnown || a.MountDisplayId != 0 {
		t.Fatal("sparse create lost valid zero fields", a)
	}
}
