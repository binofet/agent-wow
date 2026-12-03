package buddyworld

import worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"

// Build 12340 UpdateFields.h and Player.h define these public fields.
const (
	unitDisplayID          = 0x43
	unitNativeDisplayID    = 0x44
	unitMountDisplayID     = 0x45
	playerCustomization    = 0x99 // PLAYER_BYTES: skin, face, hair type, hair color.
	playerFacialStyle      = 0x9a // PLAYER_BYTES_2 byte zero.
	playerVisibleItemFirst = 0x11b
	playerVisibleItemSlots = 19
)

func setPlayerAppearanceBaseline(p *observed) {
	// Normal CREATE packets omit zero-valued fields. Those zeroes are valid
	// character customizations and indicate that no mount is displayed.
	p.known[unitMountDisplayID] = true
	p.known[playerCustomization] = true
	p.known[playerFacialStyle] = true
	p.appearancePlayerFlagsKnown = true
	for slot := range p.visibleItems {
		p.visibleItemKnown[slot] = [2]bool{true, true}
	}
}

func clearPlayerAppearance(p *observed) {
	p.appearanceGenderKnown = false
	p.appearancePlayerFlagsKnown = false
	p.visibleItems = [playerVisibleItemSlots][2]uint32{}
	p.visibleItemKnown = [playerVisibleItemSlots][2]bool{}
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
	if p.appearancePlayerFlagsKnown && p.known[playerFlags] {
		v := p.fields[playerFlags]
		appearance.PlayerFlags = &v
	}
	for slot, value := range p.visibleItems {
		known := p.visibleItemKnown[slot]
		if !known[0] && !known[1] {
			continue
		}
		item := &worldv1.PlayerVisibleItem{Slot: uint32(slot)}
		if known[0] {
			v := value[0]
			item.EntryId = &v
		}
		if known[1] {
			v := value[1]
			item.PackedEnchantment = &v
		}
		appearance.VisibleItems = append(appearance.VisibleItems, item)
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
		!appearance.CustomizationKnown && !appearance.GenderKnown && len(appearance.VisibleItems) == 0 && appearance.PlayerFlags == nil {
		return nil
	}
	return appearance
}

func visiblePlayerItemField(field int) bool {
	return field >= playerVisibleItemFirst && field < playerVisibleItemFirst+playerVisibleItemSlots*2
}
