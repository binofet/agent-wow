package main

import (
	"encoding/binary"
	"maps"
	"slices"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// Wrath battleground map IDs and their corresponding AreaTable zone IDs.
func sendMatchStates(w *worldWire, prev map[uint32]int32, f liveFrame) error {
	zone := map[uint32]uint32{489: 3277, 529: 3358, 30: 2597}[f.pose.MapID]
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
