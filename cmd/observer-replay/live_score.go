package main

import (
	"encoding/binary"
	"maps"
	"slices"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// Every battleground in Map.dbc (instance type 3) and its zone in AreaTable.dbc.
var battlegroundZones = map[uint32]uint32{
	30:  2597, // Alterac Valley
	489: 3277, // Warsong Gulch
	529: 3358, // Arathi Basin
	566: 3820, // Eye of the Storm
	607: 4384, // Strand of the Ancients
	628: 4710, // Isle of Conquest
}

// sendMatchStates gives the viewer the world states its score display reads.
func sendMatchStates(w *worldWire, prev map[uint32]int32, f liveFrame) error {
	zone := battlegroundZones[f.pose.MapID]
	if zone == 0 || f.states == nil {
		return nil
	}
	pair := func(b []byte, id uint32) []byte {
		b = binary.LittleEndian.AppendUint32(b, id)
		return binary.LittleEndian.AppendUint32(b, uint32(f.states[id]))
	}
	if prev == nil {
		b := binary.LittleEndian.AppendUint32(nil, f.pose.MapID)
		b = binary.LittleEndian.AppendUint32(b, zone)
		b = binary.LittleEndian.AppendUint32(b, 0) // No subarea supplied by SPC1.
		b = binary.LittleEndian.AppendUint16(b, uint16(len(f.states)))
		for _, id := range slices.Sorted(maps.Keys(f.states)) {
			b = pair(b, id)
		}
		return w.write(opcode.SMSGInitWorldStates, b)
	}
	if maps.Equal(prev, f.states) {
		return nil
	}
	changed := make(map[uint32]bool)
	for id, n := range f.states {
		if prev[id] != n {
			changed[id] = true
		}
	}
	// bg states omits zero-valued keys, including a returned flag or a reset score.
	for id, n := range prev {
		if f.states[id] != n {
			changed[id] = true
		}
	}
	for _, id := range slices.Sorted(maps.Keys(changed)) {
		if err := w.write(opcode.SMSGUpdateWorldState, pair(nil, id)); err != nil {
			return err
		}
	}
	return nil
}
