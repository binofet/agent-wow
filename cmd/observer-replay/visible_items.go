package main

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/binary"
	"fmt"
	"io"
	"sync"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// Generated offline by dev/build-observer-items from pinned public templates.
// No captured messages or character data.
//
//go:embed visible_items.gz
var equipmentData []byte

var equipmentTemplates = sync.OnceValues(func() (map[uint32][]byte, error) {
	return decodeVisibleTemplates(equipmentData)
})

// Both offline tables use a length prefix and start each reply with its entry.
func decodeVisibleTemplates(compressed []byte) (map[uint32][]byte, error) {
	z, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, err
	}
	defer z.Close()
	data, err := io.ReadAll(z)
	if err != nil {
		return nil, err
	}
	result := make(map[uint32][]byte)
	for len(data) >= 4 {
		n := binary.LittleEndian.Uint32(data)
		data = data[4:]
		if n < 4 || uint64(n) > uint64(len(data)) {
			return nil, fmt.Errorf("invalid viewer template length %d", n)
		}
		id := binary.LittleEndian.Uint32(data)
		if id == 0 || id&recordedQueryMissing != 0 || result[id] != nil {
			return nil, fmt.Errorf("invalid viewer template entry %d", id)
		}
		result[id] = data[:n:n]
		data = data[n:]
	}
	if len(data) != 0 || len(result) == 0 {
		return nil, fmt.Errorf("incomplete viewer template table")
	}
	return result, nil
}

// Replace the entire connection-local set before sending the corresponding
// creates or deltas. Serialize replies with replacement, including worldports.
type visibleEquipment struct {
	mu      sync.Mutex
	entries map[uint32]struct{}
}

func (v *visibleEquipment) replace(frame liveFrame) {
	entries := make(map[uint32]struct{})
	add := func(c ViewCharacter) {
		for _, id := range c.VisibleItems {
			if id != 0 {
				entries[id] = struct{}{}
			}
		}
	}
	add(frame.actor)
	for _, b := range frame.ui.buttons {
		if b[1] == actionButtonItem {
			entries[b[2]] = struct{}{}
		}
	}
	for _, u := range frame.scene {
		if u.player {
			add(u.character)
		}
	}
	v.mu.Lock()
	v.entries = entries
	v.mu.Unlock()
}

func (w *worldWire) visibleItemQuery(body []byte) error {
	key := recordedRequestKey(opcode.CMSGItemQuerySingle, body)
	if key.id == 0 {
		return nil
	}
	id := uint32(key.id)
	w.equipment.mu.Lock()
	defer w.equipment.mu.Unlock()
	if _, ok := w.equipment.entries[id]; !ok {
		return nil
	}
	templates, err := equipmentTemplates()
	if err != nil {
		return err
	}
	reply := templates[id]
	if reply == nil {
		reply = binary.LittleEndian.AppendUint32(nil, id|recordedQueryMissing)
	}
	return w.write(opcode.SMSGItemQuerySingleResponse, reply)
}

// Peer creation carries item entries, not the display templates needed to
// dress the model. Put changed entries on the same ordered wire first.
// The observation-only allowlist is refreshed before each scene update.
func (w *worldWire) sendPeerEquipment(current, previous ViewCharacter) error {
	w.equipment.mu.Lock()
	defer w.equipment.mu.Unlock()
	sent := make(map[uint32]bool)
	for slot, id := range current.VisibleItems {
		if id == 0 || id == previous.VisibleItems[slot] || sent[id] {
			continue
		}
		if _, ok := w.equipment.entries[id]; !ok {
			continue
		}
		templates, err := equipmentTemplates()
		if err != nil {
			return err
		}
		if reply := templates[id]; reply != nil {
			if err := w.write(opcode.SMSGItemQuerySingleResponse, reply); err != nil {
				return err
			}
			sent[id] = true
		}
	}
	return nil
}
