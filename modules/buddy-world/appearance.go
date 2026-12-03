package buddyworld

import worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"

// Build 12340 UpdateFields.h and Player.h define these public fields.
const (
	unitDisplayID       = 0x43
	unitNativeDisplayID = 0x44
	unitMountDisplayID  = 0x45
	playerCustomization = 0x99 // PLAYER_BYTES: skin, face, hair type, hair color.
	playerFacialStyle   = 0x9a // PLAYER_BYTES_2 byte zero.
)

func setPlayerAppearanceBaseline(p *observed) {
	// Normal CREATE packets omit zero-valued fields. Those zeroes are valid
	// character customizations and indicate that no mount is displayed.
	p.known[unitMountDisplayID] = true
	p.known[playerCustomization] = true
	p.known[playerFacialStyle] = true
}

func clearPlayerAppearance(p *observed) {
	p.appearanceGenderKnown = false
	for _, field := range []int{unitDisplayID, unitNativeDisplayID, unitMountDisplayID, playerCustomization, playerFacialStyle} {
		p.fields[field], p.known[field] = 0, false
	}
}

func playerAppearance(p observed, validRaceAndClass bool) *worldv1.PlayerAppearance {
	if !p.present {
		return nil
	}
	appearance := &worldv1.PlayerAppearance{
		DisplayId: p.fields[unitDisplayID], NativeDisplayId: p.fields[unitNativeDisplayID],
		MountDisplayKnown: p.known[unitMountDisplayID], MountDisplayId: p.fields[unitMountDisplayID],
		CustomizationKnown: p.known[playerCustomization] && p.known[playerFacialStyle],
	}
	gender := p.fields[unitBytes0] >> 16 & 0xff
	if validRaceAndClass && p.appearanceGenderKnown && gender <= 1 {
		appearance.GenderKnown, appearance.Gender = true, gender
	}
	if appearance.CustomizationKnown {
		custom := p.fields[playerCustomization]
		appearance.Skin, appearance.Face = custom&0xff, custom>>8&0xff
		appearance.HairStyle, appearance.HairColor = custom>>16&0xff, custom>>24
		appearance.FacialHair = p.fields[playerFacialStyle]
	}
	if appearance.DisplayId == 0 && appearance.NativeDisplayId == 0 && !appearance.MountDisplayKnown &&
		!appearance.CustomizationKnown && !appearance.GenderKnown {
		return nil
	}
	return appearance
}
