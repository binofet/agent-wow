package buddyactions

import (
	"encoding/base64"
	"encoding/binary"
	"testing"
)

// Live WSG 16 Dec: both Horde and Alliance warriors and rogues, all with
// heirloom weapons, never started melee. The realm's item query response for
// Bloodied Arcanite Reaper (42943) has a damage row of min 1, max 0 (its damage
// scales from ScalingStatValue 1032), and the parser voided the weapon
// proof for it, so meleeKnown stayed false. This is the exact response
// captured from the realm on Grukmar's session.
const bloodiedArcaniteReaperQuery = "v6cAAAIAAAABAAAA/////0Jsb29kaWVkIEFyY2FuaXRlIFJlYXBlcgAAAABgXQAABwAAAAAQAAgAAAAAAAAAAAAAAAARAAAA//////////8BAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAQAAAAAAAAABAAAABwAAAA0AAAABAAAACAQAAAAAgD8AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAADYDgAAAAAAAAAAAAAAAAAAAAAAAAAAAAD/////AAAAAP////8AAAAAAAAAAAAAAAD/////AAAAAP////8AAAAAAAAAAAAAAAD/////AAAAAP////8AAAAAAAAAAAAAAAD/////AAAAAP////8AAAAAAAAAAAAAAAD/////AAAAAP////8BAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAQAAAAEAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAP////8AAAAAAAAAAAAAAAAAAAAA"

func TestHeirloomWeaponQueryIsAValidWeaponProof(t *testing.T) {
	raw, err := base64.StdEncoding.DecodeString(bloodiedArcaniteReaperQuery)
	if err != nil {
		t.Fatal(err)
	}
	p, err := decodeWeaponQuery(raw)
	if err != nil || !p.valid {
		t.Fatalf("a heirloom two-hand axe must be a valid weapon proof: %+v %v", p, err)
	}
	if p.entry != 42943 || p.class != 2 || p.subclass != 1 || p.inventory != 17 {
		t.Fatalf("wrong proof: %+v", p)
	}
	if p.damageKnown {
		t.Fatalf("a scaling weapon's template damage is not known damage: %+v", p)
	}
	// The same inverted range on an unscaled item stays malformed (the
	// mutation buddy-inventory's scaled_weapon_template_test.go uses).
	unscaled := append([]byte(nil), raw...)
	binary.LittleEndian.PutUint32(unscaled[140:], 0)
	if p, err := decodeWeaponQuery(unscaled); err == nil || p.valid {
		t.Fatalf("an inverted damage range on an unscaled item was accepted: %+v", p)
	}
}
