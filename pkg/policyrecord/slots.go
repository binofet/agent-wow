package policyrecord

import (
	"sort"
	"strconv"
)

// UnitSlots is the episode unit table. Slot 0 is the body. A slot is reused
// only after its unit has been absent for SlotReleaseMs.
type UnitSlots struct {
	guids    []uint64 // 0 means free
	lastSeen []int64
	byGUID   map[uint64]int
	log      []SlotRecord
}

func NewUnitSlots(capacity int) *UnitSlots {
	if capacity <= 0 {
		capacity = DefaultUnitSlots
	}
	return &UnitSlots{guids: make([]uint64, capacity), lastSeen: make([]int64, capacity), byGUID: map[uint64]int{}}
}

// Lookup never assigns.
func (u *UnitSlots) Lookup(guid uint64) (int, bool) {
	slot, ok := u.byGUID[guid]
	return slot, ok
}

// Assign returns the unit's slot, taking the lowest free one on first sight.
// ok is false when the table is full.
func (u *UnitSlots) Assign(tick uint64, guid uint64, nowMs int64) (int, bool) {
	if guid == 0 {
		return 0, false
	}
	if slot, ok := u.byGUID[guid]; ok {
		u.lastSeen[slot] = nowMs
		return slot, true
	}
	for slot, held := range u.guids {
		if held == 0 {
			u.guids[slot], u.lastSeen[slot], u.byGUID[guid] = guid, nowMs, slot
			u.log = append(u.log, SlotRecord{T: "slot", Tick: tick, Table: "unit", Op: "assign", Slot: slot, GUID: strconv.FormatUint(guid, 10)})
			return slot, true
		}
	}
	return 0, false
}

// Sweep frees slots whose unit has been absent long enough. Slot 0 stays.
func (u *UnitSlots) Sweep(tick uint64, nowMs int64) {
	for slot := 1; slot < len(u.guids); slot++ {
		guid := u.guids[slot]
		if guid != 0 && nowMs-u.lastSeen[slot] >= SlotReleaseMs {
			u.guids[slot] = 0
			delete(u.byGUID, guid)
			u.log = append(u.log, SlotRecord{T: "slot", Tick: tick, Table: "unit", Op: "release", Slot: slot, GUID: strconv.FormatUint(guid, 10)})
		}
	}
}

// Drain returns the changes since the previous call, in order.
func (u *UnitSlots) Drain() []SlotRecord {
	out := u.log
	u.log = nil
	return out
}

// Snapshot restates every live slot, for the start of a new segment.
func (u *UnitSlots) Snapshot(tick uint64) []SlotRecord {
	var out []SlotRecord
	for slot, guid := range u.guids {
		if guid != 0 {
			out = append(out, SlotRecord{T: "slot", Tick: tick, Table: "unit", Op: "assign", Slot: slot, GUID: strconv.FormatUint(guid, 10)})
		}
	}
	return out
}

// SpellSlots numbers abilities in first-seen order and never reuses a slot.
type SpellSlots struct {
	ids  []uint32
	byID map[uint32]int
	log  []SlotRecord
}

func NewSpellSlots() *SpellSlots { return &SpellSlots{byID: map[uint32]int{}} }

func (s *SpellSlots) Lookup(id uint32) (int, bool) {
	slot, ok := s.byID[id]
	return slot, ok
}

func (s *SpellSlots) Assign(tick uint64, id uint32) int {
	if slot, ok := s.byID[id]; ok {
		return slot
	}
	slot := len(s.ids)
	s.ids, s.byID[id] = append(s.ids, id), slot
	s.log = append(s.log, SlotRecord{T: "slot", Tick: tick, Table: "spell", Op: "assign", Slot: slot, ID: id})
	return slot
}

// AssignSorted adds a batch in ascending ID order, as at episode start.
func (s *SpellSlots) AssignSorted(tick uint64, ids []uint32) {
	sorted := append([]uint32(nil), ids...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	for _, id := range sorted {
		s.Assign(tick, id)
	}
}

func (s *SpellSlots) Drain() []SlotRecord {
	out := s.log
	s.log = nil
	return out
}

func (s *SpellSlots) Snapshot(tick uint64) []SlotRecord {
	out := make([]SlotRecord, 0, len(s.ids))
	for slot, id := range s.ids {
		out = append(out, SlotRecord{T: "slot", Tick: tick, Table: "spell", Op: "assign", Slot: slot, ID: id})
	}
	return out
}

// GUID returns the unit a live slot holds.
func (u *UnitSlots) GUID(slot int) (uint64, bool) {
	if slot < 0 || slot >= len(u.guids) || u.guids[slot] == 0 {
		return 0, false
	}
	return u.guids[slot], true
}

// ID returns the spell a slot was assigned to.
func (s *SpellSlots) ID(slot int) (uint32, bool) {
	if slot < 0 || slot >= len(s.ids) {
		return 0, false
	}
	return s.ids[slot], true
}
