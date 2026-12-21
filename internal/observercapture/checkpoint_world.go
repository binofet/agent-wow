package observercapture

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"math/bits"
	"slices"

	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
)

// worldCheckpoint is the private object and world-state section only. It is
// never a viewer bootstrap by itself. Party, standalone motion, effects and
// control state must come from the same cut before a join can be published.
// One writer owns it. An invalid batch poisons the section, including any
// prefix applied before the error. Never salvage that prefix on the next row.
type worldCheckpoint struct {
	session  string
	self     uint64
	sequence uint64
	atUS     int64
	invalid  bool
	visit    uint64
	mapID    uint32
	objects  map[uint64]*checkpointObject
	init     []byte
	states   map[uint32]uint32
	phase    []byte
}

type checkpointObject struct {
	sequence uint64
	index    int
	prefix   []byte // create kind, packed identifier, type
	movement []byte
	masks    []byte
	fields   map[int]uint32
}

var errCheckpointWorld = errors.New("invalid observer world checkpoint")

// apply consumes every validated capture row, including rows belonging to
// other sections. atUS is the source time on the continuous segment-zero
// timeline. Do not use wall time, playout delay or a segment-local timestamp.
func (w *worldCheckpoint) apply(session string, self uint64, p packet, atUS int64) error {
	if w.invalid || w.session == "" || session != w.session || self == 0 || self>>48 != 0 || self != w.self ||
		p.Sequence == 0 || p.Sequence != w.sequence+1 || atUS < w.atUS ||
		(w.sequence == 0) != (p.Direction == "server" && p.Opcode == opcode.SMSGLoginVerifyWorld) {
		w.invalid = true
		return errCheckpointWorld
	}
	if err := w.consume(p); err != nil {
		w.invalid = true
		return err
	}
	w.sequence, w.atUS = p.Sequence, atUS
	return nil
}

func (w *worldCheckpoint) consume(p packet) error {
	if p.Direction == "client" && MovementOpcode(p.Opcode) {
		return nil
	}
	if p.Direction != "server" || p.Opcode > math.MaxUint16 || !LiveServerOpcode(uint16(p.Opcode)) {
		return errCheckpointWorld
	}
	b := p.Payload
	le := binary.LittleEndian
	switch p.Opcode {
	case opcode.SMSGTransferPending:
		w.clearVisit()
	case opcode.SMSGLoginVerifyWorld, opcode.SMSGNewWorld:
		if !validWorldEntry(b) {
			return errCheckpointWorld
		}
		w.clearVisit()
		w.visit, w.mapID = p.Sequence, le.Uint32(b)
		w.objects = make(map[uint64]*checkpointObject)
	case opcode.SMSGUpdateObject, opcode.SMSGCompressedUpdateObject:
		if w.visit == 0 {
			return errCheckpointWorld
		}
		blocks, err := movementinfo.ObjectUpdateBlocks(b, p.Opcode == opcode.SMSGCompressedUpdateObject)
		if err != nil {
			return errCheckpointWorld
		}
		for i, block := range blocks {
			if err := w.object(block, p.Sequence, i); err != nil {
				return err
			}
		}
	case opcode.SMSGDestroyObject:
		if len(b) != 9 || le.Uint64(b) == 0 {
			return errCheckpointWorld
		}
		delete(w.objects, le.Uint64(b))
	case opcode.SMSGSetPhaseShift:
		if len(b) != 4 || w.visit == 0 {
			return errCheckpointWorld
		}
		w.phase = bytes.Clone(b)
	case opcode.SMSGInitWorldStates:
		if w.visit == 0 || len(b) < 14 || le.Uint32(b) != w.mapID || len(b) != 14+8*int(le.Uint16(b[12:])) {
			return errCheckpointWorld
		}
		w.init = bytes.Clone(b[:14])
		w.states = make(map[uint32]uint32)
		for row := b[14:]; len(row) > 0; row = row[8:] {
			w.states[le.Uint32(row)] = le.Uint32(row[4:])
		}
	case opcode.SMSGUpdateWorldState:
		if len(b) != 8 || w.states == nil {
			return errCheckpointWorld
		}
		w.states[le.Uint32(b)] = le.Uint32(b[4:])
		if len(w.states) > math.MaxUint16 {
			return errCheckpointWorld
		}
	}
	return nil
}

func (w *worldCheckpoint) clearVisit() {
	w.visit, w.mapID = 0, 0
	w.objects, w.init, w.states, w.phase = nil, nil, nil, nil
}

func (w *worldCheckpoint) object(b movementinfo.ObjectBlock, seq uint64, index int) error {
	switch b.Kind {
	case 4:
		for _, id := range b.GUIDs {
			delete(w.objects, id)
		}
		return nil
	case 5: // Near-object references do not contain a create.
		for _, id := range b.GUIDs {
			if w.objects[id] == nil {
				return errCheckpointWorld
			}
		}
		return nil
	case 2, 3:
		end := len(b.Wire) - len(b.Movement) - 1 - len(b.Masks) - len(b.Values)
		w.objects[b.GUID] = &checkpointObject{sequence: seq, index: index, prefix: bytes.Clone(b.Wire[:end]), fields: make(map[int]uint32)}
	}
	obj := w.objects[b.GUID]
	if obj == nil {
		return errCheckpointWorld
	}
	if len(b.Movement) > 0 {
		// Movement with a different layout may omit earlier optional components.
		// Refuse it until those components can be joined without losing flags.
		if b.Kind == 1 && !bytes.Equal(obj.movement[:2], b.Movement[:2]) {
			return errCheckpointWorld
		}
		obj.movement = bytes.Clone(b.Movement)
	}
	if (obj.movement[0]&1 != 0) != (b.GUID == w.self) || b.GUID == w.self && (obj.prefix[len(obj.prefix)-1] != 4 || obj.movement[0]&0x20 == 0) {
		return errCheckpointWorld
	}
	if n := len(b.Masks) - len(obj.masks); n > 0 {
		obj.masks = append(obj.masks, make([]byte, n)...)
	}
	values := b.Values
	for i, mask := range b.Masks {
		obj.masks[i] |= mask
		for ; mask != 0; mask &= mask - 1 {
			obj.fields[i*8+bits.TrailingZeros8(mask)] = binary.LittleEndian.Uint32(values)
			values = values[4:]
		}
	}
	return nil
}

type worldCut struct {
	session               string
	self, visit, sequence uint64
	atUS                  int64
	mapID                 uint32
	phase, states         []byte
	creates               [][]byte
}

// cut returns detached section data in original create order. There is no
// history of overwritten fields or retired objects in the result.
func (w *worldCheckpoint) cut() (worldCut, error) {
	if w.invalid || w.visit == 0 || w.states == nil || w.objects[w.self] == nil {
		return worldCut{}, errCheckpointWorld
	}
	le := binary.LittleEndian
	c := worldCut{session: w.session, self: w.self, visit: w.visit, sequence: w.sequence, atUS: w.atUS, mapID: w.mapID, phase: bytes.Clone(w.phase), states: bytes.Clone(w.init)}
	le.PutUint16(c.states[12:], uint16(len(w.states)))
	ids := make([]uint32, 0, len(w.states))
	for id := range w.states {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		c.states = le.AppendUint32(c.states, id)
		c.states = le.AppendUint32(c.states, w.states[id])
	}
	objects := make([]*checkpointObject, 0, len(w.objects))
	for _, o := range w.objects {
		objects = append(objects, o)
	}
	slices.SortFunc(objects, func(a, b *checkpointObject) int {
		if a.sequence < b.sequence {
			return -1
		}
		if a.sequence > b.sequence {
			return 1
		}
		return a.index - b.index
	})
	for _, o := range objects {
		body := le.AppendUint32(nil, 1)
		body = append(body, o.prefix...)
		body = append(body, o.movement...)
		body = append(body, byte(len(o.masks)/4))
		body = append(body, o.masks...)
		for i, mask := range o.masks {
			for ; mask != 0; mask &= mask - 1 {
				body = le.AppendUint32(body, o.fields[i*8+bits.TrailingZeros8(mask)])
			}
		}
		if len(body) > worldconn.MaxPacketSize-2 || o == w.objects[w.self] && !SyntheticSelfCreate(w.self, opcode.SMSGUpdateObject, body) {
			return worldCut{}, errCheckpointWorld
		}
		c.creates = append(c.creates, body)
	}
	return c, nil
}
