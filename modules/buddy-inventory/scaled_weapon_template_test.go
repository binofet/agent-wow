package buddyinventory

import (
	"encoding/base64"
	"encoding/binary"
	"testing"
)

// SMSG_ITEM_QUERY_SINGLE_RESPONSE for Bloodied Arcanite Reaper (42943) as an
// AzerothCore 3.3.5a realm sent it on 12 December 2026.
const scaledWeaponReply = "v6cAAAIAAAABAAAA/////0Jsb29kaWVkIEFyY2FuaXRlIFJlYXBlcgAAAABgXQAABwAAAAAQAAgAAAAAAAAAAAAAAAARAAAA//////////8BAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAQAAAAAAAAABAAAABwAAAA0AAAABAAAACAQAAAAAgD8AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAADYDgAAAAAAAAAAAAAAAAAAAAAAAAAAAAD/////AAAAAP////8AAAAAAAAAAAAAAAD/////AAAAAP////8AAAAAAAAAAAAAAAD/////AAAAAP////8AAAAAAAAAAAAAAAD/////AAAAAP////8AAAAAAAAAAAAAAAD/////AAAAAP////8BAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAQAAAAEAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAP////8AAAAAAAAAAAAAAAAAAAAA"

func TestScaledWeaponTemplateWithPlaceholderDamageIsKnown(t *testing.T) {
	payload, err := base64.StdEncoding.DecodeString(scaledWeaponReply)
	if err != nil {
		t.Fatal(err)
	}
	m, err := parseItemMetadata(payload)
	if err != nil || !m.known || m.entry != 42943 || m.class != 2 || m.scalingDistribution == 0 {
		t.Fatalf("scaled weapon = %+v, %v", m, err)
	}
	if m.damages[0].minimum != 1 || m.damages[0].maximum != 0 || m.comparisonKnown {
		t.Fatalf("placeholder damage or comparison = %+v known=%v", m.damages, m.comparisonKnown)
	}
	// The same inverted range on an unscaled item stays malformed.
	unscaled := append([]byte(nil), payload...)
	binary.LittleEndian.PutUint32(unscaled[140:], 0)
	if _, err := parseItemMetadata(unscaled); err == nil {
		t.Fatal("inverted damage range on an unscaled item was accepted")
	}
}
