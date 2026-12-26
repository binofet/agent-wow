package main

import (
	"cmp"
	"encoding/binary"
	"slices"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// The parts of the watched character's own interface that arrive in ordinary
// server packets: auras, the action bars, the spellbook and the group. All of
// it is observed. A part the observation does not carry is never sent.

// liveAuraRow is one visible aura: slot, flags, caster level, stacks, spell,
// caster, full duration, time left (both ms) and expiry on the source's clock.
type liveAuraRow [9]uint64

const (
	auraSlot = iota
	auraFlags
	auraLevel
	auraStacks
	auraSpell
	auraCaster
	auraMaxMS
	auraLeftMS
	auraExpiresMS
)

const (
	auraFlagCasterIsTarget = 0x08
	auraFlagDuration       = 0x20
	auraFlagAmounts        = 0x40 // effect amounts follow; none are observed
)

func (a liveAuraRow) valid() bool {
	return a[auraSlot] < 255 && a[auraFlags] <= 255 && a[auraLevel] <= 255 && a[auraStacks] <= 255 &&
		a[auraSpell] > 0 && a[auraSpell] <= 0x7fffffff
}

// Time left only runs down. The expiry says whether the aura was renewed.
func (a liveAuraRow) same(b liveAuraRow) bool {
	a[auraLeftMS], b[auraLeftMS] = 0, 0
	return a == b
}

func (a liveAuraRow) appendTo(body []byte, target uint64) []byte {
	flags := uint8(a[auraFlags]) &^ (auraFlagAmounts | auraFlagDuration | auraFlagCasterIsTarget)
	timed := a[auraFlags]&auraFlagDuration != 0 && a[auraMaxMS] > 0 && a[auraMaxMS] <= 0x7fffffff
	if timed {
		flags |= auraFlagDuration
	}
	if a[auraCaster] == target {
		flags |= auraFlagCasterIsTarget
	}
	body = binary.LittleEndian.AppendUint32(append(body, byte(a[auraSlot])), uint32(a[auraSpell]))
	body = append(body, flags, byte(a[auraLevel]), byte(a[auraStacks]))
	if a[auraCaster] != target {
		body = append(body, packedGUID(a[auraCaster])...)
	}
	if timed {
		body = binary.LittleEndian.AppendUint32(body, uint32(a[auraMaxMS]))
		body = binary.LittleEndian.AppendUint32(body, uint32(min(a[auraLeftMS], a[auraMaxMS])))
	}
	return body
}

// The first row wins when a slot repeats.
func validAuras(rows []liveAuraRow) []liveAuraRow {
	var seen [255]bool
	var result []liveAuraRow
	for _, row := range rows {
		if row.valid() && !seen[row[auraSlot]] {
			seen[row[auraSlot]] = true
			result = append(result, row)
		}
	}
	return result
}

func auraList(guid uint64, rows []liveAuraRow) []byte {
	body := packedGUID(guid)
	for _, row := range rows {
		body = row.appendTo(body, guid)
	}
	return body
}

func sendAuraChanges(world *worldWire, guid uint64, previous, next []liveAuraRow) error {
	old := make(map[uint64]liveAuraRow, len(previous))
	for _, row := range previous {
		old[row[auraSlot]] = row
	}
	var changed []liveAuraRow
	for _, row := range next {
		if before, ok := old[row[auraSlot]]; !ok || !row.same(before) {
			changed = append(changed, row)
		}
		delete(old, row[auraSlot])
	}
	for _, row := range previous {
		if _, gone := old[row[auraSlot]]; !gone {
			continue
		}
		body := binary.LittleEndian.AppendUint32(append(packedGUID(guid), byte(row[auraSlot])), 0)
		if err := world.write(opcode.SMSGAuraUpdate, body); err != nil {
			return err
		}
	}
	for _, row := range changed {
		if err := world.write(opcode.SMSGAuraUpdate, row.appendTo(packedGUID(guid), guid)); err != nil {
			return err
		}
	}
	return nil
}

const actionButtonCount = 144

// liveActionButton is a slot from 0 to 143, the wire's button type and its ID.
type liveActionButton [3]uint32

const actionButtonItem = 0x80

func actionButtons(buttons []liveActionButton) []byte {
	// State 0 is the login list. The client shows it without its own checks.
	body := make([]byte, 1+4*actionButtonCount)
	for _, b := range buttons {
		if b[0] < actionButtonCount && b[1] <= 0xff && b[2] <= 0xffffff {
			binary.LittleEndian.PutUint32(body[1+4*b[0]:], b[2]|b[1]<<24)
		}
	}
	return body
}

func initialSpells(spells []uint32) []byte {
	body := binary.LittleEndian.AppendUint16([]byte{0}, uint16(len(spells)))
	for _, spell := range spells {
		body = binary.LittleEndian.AppendUint16(binary.LittleEndian.AppendUint32(body, spell), 0)
	}
	return binary.LittleEndian.AppendUint16(body, 0) // no cooldowns observed
}

type liveGroupMember struct {
	GUID      uint64 `json:"guid,string"`
	Name      string `json:"name"`
	Race      uint8  `json:"raceId"`
	Class     uint8  `json:"classId"`
	Gender    uint8  `json:"gender"`
	Online    bool   `json:"online"`
	Subgroup  uint8  `json:"subgroup"`
	Flags     uint8  `json:"flags"`
	Level     uint32 `json:"level"`
	Health    uint32 `json:"health"`
	MaxHealth uint32 `json:"maxHealth"`
	PowerType uint8  `json:"powerType"`
	Power     uint32 `json:"power"`
	MaxPower  uint32 `json:"maxPower"`
}

type liveGroup struct {
	InGroup    bool              `json:"inGroup"`
	Raid       bool              `json:"raid"`
	Subgroup   uint8             `json:"subgroup"`
	LeaderGUID uint64            `json:"leaderGuid,string"`
	LootMethod uint8             `json:"lootMethod"`
	Members    []liveGroupMember `json:"members"` // everyone but the watched character
}

// The client draws a portrait for each named member out of view, and crashes
// on a race that does not exist. An incomplete member is never sent.
func (m liveGroupMember) character() ViewCharacter {
	return ViewCharacter{GUID: m.GUID, Name: m.Name, Race: m.Race, Class: m.Class, Gender: m.Gender}
}

func (m liveGroupMember) known() bool {
	return validViewerCharacter(m.character()) && validCharacterName(m.Name) &&
		int(m.Race) < len(nativeViewerDisplays) && nativeViewerDisplays[m.Race][0] != 0
}

func (g *liveGroup) valid(self uint64) bool {
	if g == nil || !g.InGroup {
		return g != nil
	}
	seen := map[uint64]bool{self: true}
	for _, m := range g.Members {
		if !m.known() || seen[m.GUID] || m.Subgroup > 7 {
			return false
		}
		seen[m.GUID] = true
	}
	return len(g.Members) > 0 && len(g.Members) < 40 && g.Subgroup <= 7 && seen[g.LeaderGUID]
}

func (g *liveGroup) addNames(names map[uint64]ViewCharacter) {
	if g == nil {
		return
	}
	for _, m := range g.Members {
		if _, seen := names[m.GUID]; !seen {
			names[m.GUID] = m.character()
		}
	}
}

func (g *liveGroup) list(counter uint32) []byte {
	if !g.InGroup {
		body := binary.LittleEndian.AppendUint64([]byte{0x10, 0, 0, 0}, 0)
		body = binary.LittleEndian.AppendUint32(body, counter)
		return binary.LittleEndian.AppendUint64(binary.LittleEndian.AppendUint32(body, 0), 0)
	}
	var kind byte
	if g.Raid {
		kind = 2
	}
	// The group's own ID is not observed and never displayed. The client only
	// needs a stable one of the right type.
	id := uint64(0x1f50)<<48 | g.LeaderGUID&0xffffffff
	body := binary.LittleEndian.AppendUint64([]byte{kind, g.Subgroup, 0, 0}, id)
	body = binary.LittleEndian.AppendUint32(body, counter)
	body = binary.LittleEndian.AppendUint32(body, uint32(len(g.Members)))
	for _, m := range g.Members {
		body = append(append(body, m.Name...), 0)
		body = binary.LittleEndian.AppendUint64(body, m.GUID)
		var online byte
		if m.Online {
			online = 1
		}
		body = append(body, online, m.Subgroup, m.Flags, 0)
	}
	body = binary.LittleEndian.AppendUint64(body, g.LeaderGUID)
	body = append(body, g.LootMethod)
	body = binary.LittleEndian.AppendUint64(body, 0)
	return append(body, 2, 0, 0, 0)
}

func (g *liveGroup) sameRoster(o *liveGroup) bool {
	if g.InGroup != o.InGroup || g.Raid != o.Raid || g.Subgroup != o.Subgroup || g.LeaderGUID != o.LeaderGUID ||
		g.LootMethod != o.LootMethod {
		return false
	}
	return slices.EqualFunc(g.Members, o.Members, liveGroupMember.sameRow)
}

// The group list carries only these. Health and power travel as member stats.
func (m liveGroupMember) sameRow(o liveGroupMember) bool {
	return m.GUID == o.GUID && m.Name == o.Name && m.Online == o.Online && m.Subgroup == o.Subgroup && m.Flags == o.Flags
}

func (m liveGroupMember) stats() []byte {
	var status uint16
	mask := uint32(1)
	if m.Online {
		status = 1
		if m.MaxHealth != 0 {
			mask = 0x7f
			if m.Health == 0 {
				status |= 4 // dead
			}
		}
	}
	body := binary.LittleEndian.AppendUint32(packedGUID(m.GUID), mask)
	body = binary.LittleEndian.AppendUint16(body, status)
	if mask == 1 {
		return body
	}
	body = binary.LittleEndian.AppendUint32(body, min(m.Health, m.MaxHealth))
	body = binary.LittleEndian.AppendUint32(body, m.MaxHealth)
	body = append(body, m.PowerType)
	for _, v := range []uint32{m.Power, m.MaxPower, m.Level} {
		body = binary.LittleEndian.AppendUint16(body, uint16(min(v, 0xffff)))
	}
	return body
}

// liveInterface is what the watched character's own client would be showing.
// A nil part was not observed: the last sent state stands.
type liveInterface struct {
	auras   []liveAuraRow
	buttons []liveActionButton
	spells  []uint32
	group   *liveGroup
	form    *uint8
	stand   *uint32 // UNIT_FIELD_BYTES_1: sits, sleeps, kneels, sneaks.
}

func (s liveSnapshot) ownInterface(self uint64) liveInterface {
	ui := liveInterface{auras: validAuras(s.Self.Auras), buttons: s.Self.ActionButtons, form: s.Self.ShapeshiftForm, stand: s.Self.UnitBytes1}
	if s.Self.KnownSpells != nil && len(s.Self.KnownSpells) < 4096 {
		ui.spells = slices.Clone(s.Self.KnownSpells)
		slices.Sort(ui.spells)
		ui.spells = slices.Compact(ui.spells)
	}
	if ui.buttons != nil {
		ui.buttons = slices.Clone(ui.buttons)
		slices.SortFunc(ui.buttons, func(a, b liveActionButton) int { return cmp.Compare(a[0], b[0]) })
	}
	if s.Self.Group.valid(self) {
		ui.group = s.Self.Group
	}
	return ui
}

// A server sends the spellbook and bars before the player object, at login
// and again after every map load.
func (ui liveInterface) sendBeforeSelf(world *worldWire) error {
	if ui.spells != nil {
		if err := world.write(opcode.SMSGInitialSpells, initialSpells(ui.spells)); err != nil {
			return err
		}
	}
	if ui.buttons != nil {
		return world.write(opcode.SMSGActionButtons, actionButtons(ui.buttons))
	}
	return nil
}

func (ui liveInterface) sendGroup(world *worldWire, previous *liveGroup, sequence *liveSequence) error {
	if ui.group == nil || previous == nil && !ui.group.InGroup {
		return nil
	}
	before := make(map[uint64]liveGroupMember)
	if previous != nil {
		for _, m := range previous.Members {
			before[m.GUID] = m
		}
	}
	// Names first. The client labels a frame it has no name for "Unknown".
	for _, m := range ui.group.Members {
		if before[m.GUID].character() == m.character() {
			continue
		}
		if err := world.write(opcode.SMSGNameQueryResponse, viewerNameResponse(m.character())); err != nil {
			return err
		}
	}
	if previous == nil || !ui.group.sameRoster(previous) {
		sequence.groupCounter++
		if err := world.write(opcode.SMSGGroupList, ui.group.list(sequence.groupCounter)); err != nil {
			return err
		}
	}
	if !ui.group.InGroup {
		return nil
	}
	for _, m := range ui.group.Members {
		if old, ok := before[m.GUID]; ok && old == m {
			continue
		}
		if err := world.write(opcode.SMSGPartyMemberStats, m.stats()); err != nil {
			return err
		}
	}
	return nil
}

func formValues(guid uint64, form uint8) []byte {
	body := append(binary.LittleEndian.AppendUint32(nil, 1), 0) // VALUES update block
	body = append(body, packedGUID(guid)...)
	// UNIT_FIELD_BYTES_2. The stance or form picks the main bar's page.
	return appendViewFields(body, []viewUpdateField{{0x7a, uint32(form) << 24}})
}

func (ui liveInterface) sendForm(world *worldWire, guid uint64, previous *uint8) error {
	if ui.form == nil || previous != nil && *previous == *ui.form {
		return nil
	}
	return world.write(opcode.SMSGUpdateObject, formValues(guid, *ui.form))
}

func standValues(guid uint64, bytes1 uint32) []byte {
	body := append(binary.LittleEndian.AppendUint32(nil, 1), 0) // VALUES update block
	body = append(body, packedGUID(guid)...)
	return appendViewFields(body, []viewUpdateField{{0x4a, bytes1}})
}

// A server changes the field, which others see, and tells the player's own
// client about its stand state in a message of its own.
func (ui liveInterface) sendStand(world *worldWire, guid uint64, previous *uint32) error {
	var before uint32 // A new player object stands.
	if previous != nil {
		before = *previous
	}
	if ui.stand == nil || *ui.stand == before {
		return nil
	}
	if err := world.write(opcode.SMSGUpdateObject, standValues(guid, *ui.stand)); err != nil {
		return err
	}
	const lastStandState = 9
	if state := byte(*ui.stand); state != byte(before) && state <= lastStandState {
		return world.write(opcode.SMSGStandstateUpdate, []byte{state})
	}
	return nil
}

// Send what changed since the last sample, and keep what was not observed.
func (ui *liveInterface) sendChanges(world *worldWire, guid uint64, previous liveInterface, sequence *liveSequence) error {
	if ui.spells == nil {
		ui.spells = previous.spells
	} else if previous.spells == nil {
		if err := world.write(opcode.SMSGInitialSpells, initialSpells(ui.spells)); err != nil {
			return err
		}
	} else {
		for _, spell := range previous.spells {
			if _, known := slices.BinarySearch(ui.spells, spell); !known {
				if err := world.write(opcode.SMSGRemovedSpell, binary.LittleEndian.AppendUint32(nil, spell)); err != nil {
					return err
				}
			}
		}
		for _, spell := range ui.spells {
			if _, known := slices.BinarySearch(previous.spells, spell); !known {
				body := binary.LittleEndian.AppendUint16(binary.LittleEndian.AppendUint32(nil, spell), 0)
				if err := world.write(opcode.SMSGLearnedSpell, body); err != nil {
					return err
				}
			}
		}
	}
	if ui.buttons == nil {
		ui.buttons = previous.buttons
	} else if previous.buttons == nil || !slices.Equal(ui.buttons, previous.buttons) {
		if err := world.write(opcode.SMSGActionButtons, actionButtons(ui.buttons)); err != nil {
			return err
		}
	}
	if err := ui.sendForm(world, guid, previous.form); err != nil {
		return err
	}
	if ui.form == nil {
		ui.form = previous.form
	}
	if err := ui.sendStand(world, guid, previous.stand); err != nil {
		return err
	}
	if ui.stand == nil {
		ui.stand = previous.stand
	}
	if err := sendAuraChanges(world, guid, previous.auras, ui.auras); err != nil {
		return err
	}
	if err := ui.sendGroup(world, previous.group, sequence); err != nil {
		return err
	}
	if ui.group == nil {
		ui.group = previous.group
	}
	return nil
}
