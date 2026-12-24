package main

import (
	"encoding/binary"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// LiveActionVisuals is the subset of observed player animation state present in
// buddy-world.snapshot. A missing field conveys no change.
type LiveActionVisuals struct {
	UnitFlagsKnown     bool
	UnitFlags          uint32
	ChannelSpellKnown  bool
	ChannelSpellID     uint32
	ChannelObjectKnown bool
	ChannelObjectGUID  uint64 `json:"channelObjectGuid,string"`
}

// These fields describe visual state. Movement authority stays with the local
// spectator and the actual cast or attack packets are separate observations.
const viewerVisualUnitFlags = 0x00000400 | 0x00080000 // UNIT_FLAG_LOOTING | UNIT_FLAG_IN_COMBAT

// The stock interface opens its raid groups once, as it enters the world, and
// blocks that in combat. RaidFrame.lua asks for raid info in the same event.
// Until then combat is not yet known to the client, never reported as over.
func (v LiveActionVisuals) whileLoading(world *worldWire) LiveActionVisuals {
	if v.UnitFlags&0x00080000 != 0 && !world.worldLoaded.Load() {
		v.UnitFlagsKnown = false
	}
	return v
}

func (next LiveActionVisuals) sendChanges(world *worldWire, guid uint64, previous LiveActionVisuals) error {
	if body := next.updateFields(guid, previous); body != nil {
		if err := world.write(opcode.SMSGUpdateObject, body); err != nil {
			return err
		}
	}
	if guid != 0 && guid>>48 == 0 && previous.ChannelSpellKnown && previous.ChannelSpellID != 0 &&
		next.ChannelSpellKnown && next.ChannelSpellID == 0 {
		// The world snapshot has no cast timing. A known stop still maps to
		// the server's normal zero-duration channel update.
		return world.write(opcode.MSGChannelUpdate, binary.LittleEndian.AppendUint32(packedGUID(guid), 0))
	}
	return nil
}

func (next LiveActionVisuals) updateFields(guid uint64, previous LiveActionVisuals) []byte {
	if guid == 0 || guid>>48 != 0 {
		return nil
	}
	var fields []viewUpdateField
	if next.ChannelObjectKnown && (!previous.ChannelObjectKnown || next.ChannelObjectGUID != previous.ChannelObjectGUID) {
		fields = append(fields, viewUpdateField{0x14, uint32(next.ChannelObjectGUID)}, viewUpdateField{0x15, uint32(next.ChannelObjectGUID >> 32)})
	}
	if next.ChannelSpellKnown && (!previous.ChannelSpellKnown || next.ChannelSpellID != previous.ChannelSpellID) {
		fields = append(fields, viewUpdateField{0x16, next.ChannelSpellID})
	}
	flags := next.UnitFlags & viewerVisualUnitFlags
	if next.UnitFlagsKnown && (!previous.UnitFlagsKnown || flags != previous.UnitFlags&viewerVisualUnitFlags) {
		fields = append(fields, viewUpdateField{0x3b, flags})
	}
	if len(fields) == 0 {
		return nil
	}
	body := binary.LittleEndian.AppendUint32(nil, 1)
	body = append(body, 0) // VALUES update block
	body = append(body, packedGUID(guid)...)
	return appendViewFields(body, fields)
}
