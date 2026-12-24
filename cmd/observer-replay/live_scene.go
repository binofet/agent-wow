package main

import (
	"encoding/binary"
	"errors"
	"math"
	"sort"
	"time"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// liveObservedUnit is an allowlist of recipient-visible World fields. No model
// is selected from an entry ID or substituted when appearance is unavailable.
type liveObservedUnit struct {
	CharacterName string `json:"characterName,omitempty"`
	ViewPose
	GUID              uint64          `json:"guid,string"`
	Present           bool            `json:"present,omitempty"`
	MapKnown          bool            `json:"mapKnown,omitempty"`
	PositionKnown     bool            `json:"positionKnown,omitempty"`
	RaceID            uint32          `json:"raceId,omitempty"`
	ClassID           uint32          `json:"classId,omitempty"`
	Level             uint32          `json:"level,omitempty"`
	Entry             uint32          `json:"entry,omitempty"`
	HealthKnown       bool            `json:"healthKnown,omitempty"`
	Health            uint32          `json:"health,omitempty"`
	MaxHealth         uint32          `json:"maxHealth,omitempty"`
	PowerKnown        bool            `json:"powerKnown,omitempty"`
	Power             uint32          `json:"power,omitempty"`
	MaxPower          uint32          `json:"maxPower,omitempty"`
	PowerType         uint32          `json:"powerType,omitempty"`
	FactionTemplate   uint32          `json:"factionTemplate,omitempty"`
	UnitFlagsKnown    bool            `json:"unitFlagsKnown,omitempty"`
	DynamicFlagsKnown bool            `json:"dynamicFlagsKnown,omitempty"`
	UnitFlags         uint32          `json:"unitFlags,omitempty"`
	DynamicFlags      uint32          `json:"dynamicFlags,omitempty"`
	Appearance        *liveAppearance `json:"appearance,omitempty"`
	DisplayID         *uint32         `json:"displayId,omitempty"`
	NativeDisplayID   *uint32         `json:"nativeDisplayId,omitempty"`
	MountDisplayID    *uint32         `json:"mountDisplayId,omitempty"`
	Scale             *float32        `json:"scale,omitempty"`
	UnitBytes1        *uint32         `json:"unitBytes1,omitempty"`
	ChannelSpellKnown bool            `json:"channelSpellKnown,omitempty"`
	ChannelSpellID    uint32          `json:"channelSpellId,omitempty"`
	ChannelObjectGUID uint64          `json:"channelObjectGuid,string,omitempty"`
	Auras             []liveAuraRow   `json:"auras,omitempty"`
}

type liveVisibleItem struct {
	Slot              uint32  `json:"slot,omitempty"`
	EntryID           *uint32 `json:"entryId,omitempty"`
	PackedEnchantment *uint32 `json:"packedEnchantment,omitempty"`
}

type liveAppearance struct {
	PlayerFlags        *uint32           `json:"playerFlags,omitempty"`
	VisibleItems       []liveVisibleItem `json:"visibleItems,omitempty"`
	GenderKnown        bool              `json:"genderKnown,omitempty"`
	MountDisplayKnown  bool              `json:"mountDisplayKnown,omitempty"`
	CustomizationKnown bool              `json:"customizationKnown,omitempty"`
	Gender             uint32            `json:"gender,omitempty"`
	DisplayID          uint32            `json:"displayId,omitempty"`
	NativeDisplayID    uint32            `json:"nativeDisplayId,omitempty"`
	MountDisplayID     uint32            `json:"mountDisplayId,omitempty"`
	Skin               uint8             `json:"skin,omitempty"`
	Face               uint8             `json:"face,omitempty"`
	HairStyle          uint8             `json:"hairStyle,omitempty"`
	HairColor          uint8             `json:"hairColor,omitempty"`
	FacialHair         uint8             `json:"facialHair,omitempty"`
}

type liveSceneUnit struct {
	pose                                  ViewPose
	character                             ViewCharacter
	player                                bool
	entry                                 uint32
	healthKnown, flagsKnown, dynamicKnown bool
	flags, dynamic                        uint32
	scale                                 float32
	bytes1                                *uint32
	channelKnown                          bool
	channelSpell                          uint32
	channelObject                         uint64
	auras                                 []liveAuraRow
}

func (p liveObservedUnit) visibleOn(mapID uint32, self uint64, player bool) bool {
	if p.GUID == self || p.GUID == 0 || !p.Present || !p.MapKnown || !p.PositionKnown || p.MapID != mapID || liveWorldPosition(p.ViewPose) == nil {
		return false
	}
	if !player {
		return p.GUID>>48 == 0xf130 && p.DisplayID != nil && *p.DisplayID != 0
	}
	return p.GUID>>48 == 0 && p.Appearance != nil && p.Appearance.GenderKnown && p.Appearance.Gender <= 1 &&
		p.RaceID > 0 && p.RaceID <= 255 && p.ClassID > 0 && p.ClassID <= 255
}

func (s liveSnapshot) scene(mapID uint32, self uint64) map[uint64]liveSceneUnit {
	result := make(map[uint64]liveSceneUnit)
	add := func(p liveObservedUnit, player bool) {
		if !p.visibleOn(mapID, self, player) {
			return
		}
		c := ViewCharacter{GUID: p.GUID, Race: uint8(p.RaceID), Class: uint8(p.ClassID), Level: uint8(min(p.Level, 255)), Health: p.Health, MaxHealth: p.MaxHealth, Power: p.Power, MaxPower: p.MaxPower, PowerType: p.PowerType, PowerKnown: p.PowerKnown, Faction: p.FactionTemplate}
		if player {
			a := p.Appearance
			c.Gender, c.GenderKnown = uint8(a.Gender), true
			c.DisplayID, c.NativeDisplayID = a.DisplayID, a.NativeDisplayID
			c.MountDisplayID, c.MountDisplayKnown = a.MountDisplayID, a.MountDisplayKnown
			c.CustomizationKnown = a.CustomizationKnown
			c.Skin, c.Face, c.HairStyle, c.HairColor, c.FacialHair = a.Skin, a.Face, a.HairStyle, a.HairColor, a.FacialHair
			c = withObservedVisibleItems(c, a)
		} else {
			c.DisplayID = *p.DisplayID
			if p.NativeDisplayID != nil {
				c.NativeDisplayID = *p.NativeDisplayID
			}
			if p.MountDisplayID != nil {
				c.MountDisplayKnown = true
				c.MountDisplayID = *p.MountDisplayID
			}
		}
		if !p.HealthKnown {
			c.Health, c.MaxHealth = 0, 0
		}
		scale := float32(1)
		if p.Scale != nil && *p.Scale > 0 && !math.IsNaN(float64(*p.Scale)) && !math.IsInf(float64(*p.Scale), 0) {
			scale = *p.Scale
		}
		result[p.GUID] = liveSceneUnit{pose: p.ViewPose, character: c, player: player, entry: p.Entry, healthKnown: p.HealthKnown, flagsKnown: p.UnitFlagsKnown, dynamicKnown: p.DynamicFlagsKnown, flags: p.UnitFlags, dynamic: p.DynamicFlags, scale: scale, bytes1: p.UnitBytes1, channelKnown: p.ChannelSpellKnown, channelSpell: p.ChannelSpellID, channelObject: p.ChannelObjectGUID, auras: validAuras(p.Auras)}
	}
	add(s.Owner, true)
	for _, p := range s.NearbyPlayers {
		add(p, true)
	}
	for _, p := range s.NearbyCreatures {
		add(p, false)
	}
	return result
}

func (u liveSceneUnit) fields() []viewUpdateField {
	c := u.character
	fields := []viewUpdateField{{0, uint32(c.GUID)}, {1, uint32(c.GUID >> 32)}, {2, 9}, {4, math.Float32bits(u.scale)}}
	if u.player {
		fields[2].value = 0x19
		fields = append(fields, viewUpdateField{0x17, viewUnitBytes(c)})
	}
	if !u.player {
		fields = append(fields, viewUpdateField{3, u.entry})
	}
	fields = appendViewVitals(fields, c)
	if c.Level != 0 {
		fields = append(fields, viewUpdateField{0x36, uint32(c.Level)})
	}
	if c.Faction != 0 {
		fields = append(fields, viewUpdateField{0x37, c.Faction})
	}
	if u.channelKnown {
		fields = append(fields, viewUpdateField{0x14, uint32(u.channelObject)}, viewUpdateField{0x15, uint32(u.channelObject >> 32)}, viewUpdateField{0x16, u.channelSpell})
	}
	if u.flagsKnown {
		fields = append(fields, viewUpdateField{0x3b, u.flags})
	}
	if u.bytes1 != nil {
		fields = append(fields, viewUpdateField{0x4a, *u.bytes1})
	}
	if u.dynamicKnown {
		fields = append(fields, viewUpdateField{0x4f, u.dynamic})
	}
	display := c.DisplayID
	if display == 0 && u.player {
		display = nativeViewDisplay(c)
	}
	fields = append(fields, viewUpdateField{0x43, display})
	if c.NativeDisplayID != 0 {
		fields = append(fields, viewUpdateField{0x44, c.NativeDisplayID})
	}
	if c.MountDisplayKnown {
		fields = append(fields, viewUpdateField{0x45, c.MountDisplayID})
	}
	if u.player {
		if c.PlayerFlagsKnown {
			fields = append(fields, viewUpdateField{0x96, c.PlayerFlags})
		}
		fields = appendViewCustomization(fields, c)
		fields = appendViewItems(fields, c)
	}
	sort.Slice(fields, func(i, j int) bool { return fields[i].index < fields[j].index })
	return fields
}

func (u liveSceneUnit) create(at uint32) []byte {
	if u.character.GUID == 0 || liveWorldPosition(u.pose) == nil {
		return nil
	}
	body := binary.LittleEndian.AppendUint32(nil, 1)
	create, typ, flags := byte(2), byte(3), uint16(0x20)
	if u.player {
		// AzerothCore BuildCreateUpdateBlockForPlayer uses CREATE_OBJECT2
		// for players with LIVING | STATIONARY_POSITION. LIVING supplies
		// the position once, and only the viewing player gets SELF.
		create, typ, flags = 3, 4, 0x60
	}
	body = append(body, create)
	body = append(body, packedGUID(u.character.GUID)...)
	body = binary.LittleEndian.AppendUint16(append(body, typ), flags)
	position := liveWorldPosition(u.pose)
	body = append(body, liveMovementInfo(position[4:], at)...)
	for _, speed := range []float32{2.5, 7, 4.5, 4.72, 2.5, 7, 4.5, math.Pi, math.Pi} {
		body = binary.LittleEndian.AppendUint32(body, math.Float32bits(speed))
	}
	return appendViewFields(body, u.fields())
}

func (u liveSceneUnit) values() []byte {
	body := binary.LittleEndian.AppendUint32(nil, 1)
	body = append(append(body, 0), packedGUID(u.character.GUID)...)
	return appendViewFields(body, u.fields())
}

// Scene reconciliation is bounded by World's public snapshot lists. A row no
// longer exposed is removed, including truncation, instead of retained as fact.
func sendLiveScene(world *worldWire, previous, next map[uint64]liveSceneUnit, sequence *liveSequence) error {
	ids := make([]uint64, 0, len(previous)+len(next))
	for id := range previous {
		ids = append(ids, id)
	}
	for id := range next {
		if _, ok := previous[id]; !ok {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	at := uint32(time.Since(sequence.started).Milliseconds())
	for _, id := range ids {
		old, had := previous[id]
		u, has := next[id]
		if !has || had && old.player != u.player {
			if err := world.write(opcode.SMSGDestroyObject, append(binary.LittleEndian.AppendUint64(nil, id), 0)); err != nil {
				return err
			}
			had = false
		}
		if !has {
			continue
		}
		if u.player && (!had || old.character.VisibleItems != u.character.VisibleItems) {
			if err := world.sendPeerEquipment(u.character, old.character); err != nil {
				return err
			}
		}
		if !had {
			body := u.create(at)
			if body == nil {
				return errors.New("invalid live scene unit pose")
			}
			if err := world.write(opcode.SMSGUpdateObject, body); err != nil {
				return err
			}
			if err := sendUnitAuras(world, u); err != nil {
				return err
			}
			continue
		}
		if u.pose != old.pose {
			// A server-driven spline is valid for players and creatures alike. Large
			// discontinuities use remove/create, never a forced SELF movement message.
			dx, dy, dz := u.pose.X-old.pose.X, u.pose.Y-old.pose.Y, u.pose.Z-old.pose.Z
			if dx*dx+dy*dy+dz*dz > maxViewerSplineDistance*maxViewerSplineDistance {
				if err := world.write(opcode.SMSGDestroyObject, append(binary.LittleEndian.AppendUint64(nil, id), 0)); err != nil {
					return err
				}
				body := u.create(at)
				if body == nil {
					return errors.New("invalid live scene unit pose")
				}
				if err := world.write(opcode.SMSGUpdateObject, body); err != nil {
					return err
				}
				if err := sendUnitAuras(world, u); err != nil {
					return err
				}
				continue
			}
			packet := liveFacingSplineGUID(id, old.pose, u.pose, sequence.splineID)
			if err := world.write(opcode.SMSGMonsterMove, packet); err != nil {
				return err
			}
			sequence.splineID++
		}
		if !equalSceneFields(old.fields(), u.fields()) {
			if err := world.write(opcode.SMSGUpdateObject, u.values()); err != nil {
				return err
			}
		}
		if err := sendAuraChanges(world, id, old.auras, u.auras); err != nil {
			return err
		}
	}
	return nil
}

// Most units have no aura. A new object starts without any.
func sendUnitAuras(world *worldWire, u liveSceneUnit) error {
	if len(u.auras) == 0 {
		return nil
	}
	return world.write(opcode.SMSGAuraUpdateAll, auraList(u.character.GUID, u.auras))
}

func equalSceneFields(a, b []viewUpdateField) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func withObservedVisibleItems(c ViewCharacter, a *liveAppearance) ViewCharacter {
	if a == nil {
		return c
	}
	if a.PlayerFlags != nil {
		c.PlayerFlags = *a.PlayerFlags
		c.PlayerFlagsKnown = true
	}
	for _, item := range a.VisibleItems {
		if item.Slot >= 19 {
			continue
		}
		if item.EntryID != nil {
			c.VisibleItems[item.Slot] = *item.EntryID
			c.VisibleItemsKnown[item.Slot] = true
		}
		if item.PackedEnchantment != nil {
			c.VisibleEnchantments[item.Slot] = *item.PackedEnchantment
			c.VisibleEnchantmentsKnown[item.Slot] = true
		}
	}
	return c
}
