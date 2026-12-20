package main

import (
	"encoding/binary"
	"math"
)

// ViewPose is the observed world position delivered to the spectator client.
type ViewPose struct {
	MapID       uint32  `json:"mapId,omitempty"`
	X           float32 `json:"x,omitempty"`
	Y           float32 `json:"y,omitempty"`
	Z           float32 `json:"z,omitempty"`
	Orientation float32 `json:"orientation,omitempty"`
}

// ViewCharacter holds public character fields needed for the spectator avatar.
type ViewCharacter struct {
	PlayerFlags                                   uint32
	PlayerFlagsKnown                              bool
	GUID                                          uint64
	Name                                          string
	Race, Class, Gender, Level                    uint8
	Health, MaxHealth, Power, MaxPower, PowerType uint32
	Faction, DisplayID, ZoneID                    uint32
	WalkSpeed, RunSpeed                           float32
	NativeDisplayID, MountDisplayID               uint32
	Skin, Face, HairStyle, HairColor, FacialHair  uint8
	VisibleItems                                  [19]uint32
	VisibleItemsKnown                             [19]bool
	VisibleEnchantments                           [19]uint32
	VisibleEnchantmentsKnown                      [19]bool
	PowerKnown, GenderKnown                       bool
	MountDisplayKnown, CustomizationKnown         bool
}

// Native male and female model IDs from the build-12340 ChrRaces.dbc.
var nativeViewerDisplays = [12][2]uint32{
	1:  {49, 50},
	2:  {51, 52},
	3:  {53, 54},
	4:  {55, 56},
	5:  {57, 58},
	6:  {59, 60},
	7:  {1563, 1564},
	8:  {1478, 1479},
	10: {15476, 15475},
	11: {16125, 16126},
}

func liveWorldPosition(pose ViewPose) []byte {
	position := binary.LittleEndian.AppendUint32(nil, pose.MapID)
	for _, coordinate := range []float32{pose.X, pose.Y, pose.Z, pose.Orientation} {
		position = binary.LittleEndian.AppendUint32(position, math.Float32bits(coordinate))
	}
	if !validPose(position[4:]) {
		return nil
	}
	return position
}

func liveCharacterList(character ViewCharacter, pose ViewPose) []byte {
	position := liveWorldPosition(pose)
	if position == nil || !validViewerCharacter(character) || !validCharacterName(character.Name) {
		return nil
	}
	list := binary.LittleEndian.AppendUint64([]byte{1}, character.GUID)
	list = append(append(list, character.Name...), 0)
	tail := make([]byte, 261)
	tail[0], tail[1], tail[2], tail[8] = character.Race, character.Class, character.Gender, max(character.Level, 1)
	if character.CustomizationKnown {
		tail[3], tail[4], tail[5], tail[6], tail[7] = character.Skin, character.Face, character.HairStyle, character.HairColor, character.FacialHair
	}
	zone := character.ZoneID
	if zone == 0 {
		// The position is authoritative. The normal character-list screen
		// needs a valid area ID even when the observation lacks an area field.
		zone = 12 // Elwynn Forest, the Arlen spectator profile's default.
	}
	binary.LittleEndian.PutUint32(tail[9:], zone)
	copy(tail[13:29], position[:16]) // map and XYZ
	return append(list, tail...)
}

func liveSelfCreate(character ViewCharacter, pose ViewPose, at uint32) []byte {
	position := liveWorldPosition(pose)
	if position == nil || !validViewerCharacter(character) {
		return nil
	}
	native := nativeViewDisplay(character)
	display := character.DisplayID
	if display == 0 {
		display = native
	}
	if display == 0 {
		return nil
	}
	if native == 0 {
		native = display
	}
	// An update with one CREATE_OBJECT2 block, stamped as a living player
	// with a low-GUID marker and the viewing client's own player bit.
	packet := binary.LittleEndian.AppendUint32(nil, 1)
	packet = append(packet, 3)
	packet = append(packet, packedGUID(character.GUID)...)
	packet = binary.LittleEndian.AppendUint16(append(packet, 4), 0x31)
	packet = append(packet, liveMovementInfo(position[4:], at)...)
	walk, run := character.WalkSpeed, character.RunSpeed
	if !(walk > 0 && walk <= 50) {
		walk = 2.5
	}
	if !(run > 0 && run <= 50) {
		run = 7
	}
	for _, speed := range []float32{walk, run, 4.5, 4.72, 2.5, 7, 4.5, math.Pi, math.Pi} {
		packet = binary.LittleEndian.AppendUint32(packet, math.Float32bits(speed))
	}
	packet = binary.LittleEndian.AppendUint32(packet, 0x2f) // player self low-GUID marker

	if character.MaxHealth == 0 {
		character.Health, character.MaxHealth = 100, 100
	}
	fields := []viewUpdateField{
		{0x00, uint32(character.GUID)}, {0x01, uint32(character.GUID >> 32)},
		{0x02, 0x19},                // object, unit, player
		{0x04, math.Float32bits(1)}, // object scale
		{0x17, viewUnitBytes(character)},
	}
	fields = appendViewVitals(fields, character)
	fields = append(fields, []viewUpdateField{
		{0x36, uint32(max(character.Level, 1))},
		{0x37, max(character.Faction, 1)},
		{0x41, math.Float32bits(0.3)}, // bounding radius
		{0x42, math.Float32bits(1.5)}, // combat reach model scale
		{0x43, display}, {0x44, native},
	}...)
	if character.MountDisplayKnown {
		fields = append(fields, viewUpdateField{0x45, character.MountDisplayID})
	}
	fields = append(fields, viewUpdateField{0x50, math.Float32bits(1)}) // unit cast speed
	if character.PlayerFlagsKnown {
		fields = append(fields, viewUpdateField{0x96, character.PlayerFlags})
	}
	fields = appendViewCustomization(fields, character)
	return appendViewFields(packet, appendViewItems(fields, character))
}

func liveSelfValues(character ViewCharacter) []byte {
	if !validViewerCharacter(character) {
		return nil
	}
	var fields []viewUpdateField
	if character.GenderKnown {
		fields = append(fields, viewUpdateField{0x17, viewUnitBytes(character)})
	}
	fields = appendViewVitals(fields, character)
	if character.Level != 0 {
		fields = append(fields, viewUpdateField{0x36, uint32(character.Level)})
	}
	if character.DisplayID != 0 {
		fields = append(fields, viewUpdateField{0x43, character.DisplayID})
	}
	if character.NativeDisplayID != 0 {
		fields = append(fields, viewUpdateField{0x44, character.NativeDisplayID})
	}
	if character.MountDisplayKnown {
		fields = append(fields, viewUpdateField{0x45, character.MountDisplayID})
	}
	if character.PlayerFlagsKnown {
		fields = append(fields, viewUpdateField{0x96, character.PlayerFlags})
	}
	fields = appendViewCustomization(fields, character)
	fields = appendViewItems(fields, character)
	if len(fields) == 0 {
		return nil
	}
	packet := binary.LittleEndian.AppendUint32(nil, 1)
	packet = append(packet, 0) // VALUES update block
	packet = append(packet, packedGUID(character.GUID)...)
	return appendViewFields(packet, fields)
}

func nativeViewDisplay(character ViewCharacter) uint32 {
	if character.NativeDisplayID != 0 {
		return character.NativeDisplayID
	}
	if int(character.Race) < len(nativeViewerDisplays) {
		return nativeViewerDisplays[character.Race][character.Gender]
	}
	return 0
}

func viewUnitBytes(character ViewCharacter) uint32 {
	return uint32(character.Race) | uint32(character.Class)<<8 | uint32(character.Gender)<<16 | min(character.PowerType, 6)<<24
}

func appendViewCustomization(fields []viewUpdateField, character ViewCharacter) []viewUpdateField {
	if !character.CustomizationKnown {
		return fields
	}
	colors := uint32(character.Skin) | uint32(character.Face)<<8 | uint32(character.HairStyle)<<16 | uint32(character.HairColor)<<24
	return append(fields, viewUpdateField{0x99, colors}, viewUpdateField{0x9a, uint32(character.FacialHair)})
}

func liveSelfMove(character ViewCharacter, pose ViewPose, order, at uint32) []byte {
	position := liveWorldPosition(pose)
	if position == nil || !validViewerCharacter(character) {
		return nil
	}
	self := packedGUID(character.GUID)
	packet := binary.LittleEndian.AppendUint32(self, order)
	return append(packet, liveMovementInfo(position[4:], at)...)
}

func validViewerCharacter(character ViewCharacter) bool {
	return character.GUID != 0 && character.GUID>>48 == 0 && character.Race != 0 && character.Class != 0 && character.Gender <= 1
}

// liveMovementInfo serializes a stationary, ordinary ground movement block.
func liveMovementInfo(position []byte, at uint32) []byte {
	movement := make([]byte, 30)
	binary.LittleEndian.PutUint32(movement[6:], at)
	copy(movement[10:26], position)
	return movement
}

type viewUpdateField struct {
	index int
	value uint32
}

func appendViewVitals(fields []viewUpdateField, character ViewCharacter) []viewUpdateField {
	healthKnown := character.MaxHealth != 0
	powerKnown := character.PowerType <= 6 && (character.PowerKnown || character.MaxPower != 0)
	powerType := int(character.PowerType)
	if healthKnown {
		fields = append(fields, viewUpdateField{0x18, min(character.Health, character.MaxHealth)})
	}
	if powerKnown {
		fields = append(fields, viewUpdateField{0x19 + powerType, character.Power})
	}
	if healthKnown {
		fields = append(fields, viewUpdateField{0x20, character.MaxHealth})
	}
	if powerKnown {
		fields = append(fields, viewUpdateField{0x21 + powerType, character.MaxPower})
	}
	return fields
}

func appendViewItems(fields []viewUpdateField, character ViewCharacter) []viewUpdateField {
	// Public visible slot words are independent facts: zero is an observed
	// clear only when its own known bit is set.
	const firstVisibleItem = 0x11b
	for slot, entry := range character.VisibleItems {
		if entry != 0 || character.VisibleItemsKnown[slot] {
			fields = append(fields, viewUpdateField{firstVisibleItem + 2*slot, entry})
		}
		if character.VisibleEnchantmentsKnown[slot] {
			fields = append(fields, viewUpdateField{firstVisibleItem + 2*slot + 1, character.VisibleEnchantments[slot]})
		}
	}
	return fields
}

// appendViewFields writes the Wrath update mask and its values in field order.
func appendViewFields(packet []byte, fields []viewUpdateField) []byte {
	blocks := make([]uint32, fields[len(fields)-1].index/32+1)
	for _, field := range fields {
		blocks[field.index/32] |= 1 << (field.index % 32)
	}
	packet = append(packet, byte(len(blocks)))
	for _, block := range blocks {
		packet = binary.LittleEndian.AppendUint32(packet, block)
	}
	for _, field := range fields {
		packet = binary.LittleEndian.AppendUint32(packet, field.value)
	}
	return packet
}
