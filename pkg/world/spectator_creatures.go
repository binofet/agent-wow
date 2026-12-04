package world

import (
	"encoding/binary"
	"fmt"
	"math/bits"
	"slices"
	"time"

	"github.com/agent-wow/agent-wow/pkg/creaturequery"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

const (
	maxSpectatorCreatureSightings = 64
	maxSpectatorCreatureEntries   = 256
	spectatorCreatureSpacing      = 150 * time.Millisecond
	spectatorCreatureReplyWait    = 2 * time.Second
)

type spectatorCreatureSighting struct {
	guid  uint64
	entry uint32
}

// The socket owner keeps only pending sightings and entries already handled in
// the current visit. An outgoing query and its resulting server frame use the
// same connection as all ordinary packets.
type spectatorCreatureQueries struct {
	visit      uint64
	pending    []spectatorCreatureSighting
	handled    map[uint32]struct{}
	inFlight   uint32
	nextWrite  time.Time
	replyUntil time.Time
}

func (e *engine) observeSpectatorCreatures(op uint16, body []byte) {
	if !e.s.capture.LiveActive() || e.logout != nil || e.finalPackets != nil {
		return
	}
	q := &e.spectatorCreatures
	scope := e.transport.scope
	if !scope.GetVisitBound() || q.visit != scope.GetVisitRevision() {
		q.visit = scope.GetVisitRevision()
		q.pending = q.pending[:0]
		clear(q.handled)
	}
	if op == opcode.SMSGCreatureQueryResponse {
		q.observeReply(body)
		return
	}
	if !scope.GetVisitBound() {
		return
	}
	switch op {
	case opcode.SMSGUpdateObject, opcode.SMSGCompressedUpdateObject:
		if len(q.handled) == maxSpectatorCreatureEntries {
			return
		}
		blocks, err := movementinfo.ObjectUpdateBlocks(body, op == opcode.SMSGCompressedUpdateObject)
		if err != nil {
			// An unclassified batch may have withdrawn an existing sighting.
			q.pending = q.pending[:0]
			return
		}
		for _, block := range blocks {
			q.observeBlock(block, scope.GetSelfGuid())
		}
	case opcode.SMSGDestroyObject:
		if len(body) != 9 {
			q.pending = q.pending[:0]
			return
		}
		q.withdraw(binary.LittleEndian.Uint64(body), scope.GetSelfGuid())
	case opcode.MSGMoveTeleport, opcode.MSGMoveTeleportAck:
		if !transportClearlyForeign(op, body, scope.GetSelfGuid()) {
			q.pending = q.pending[:0]
		}
	}
}

func (q *spectatorCreatureQueries) observeBlock(block movementinfo.ObjectBlock, self uint64) {
	switch block.Kind {
	case 2, 3: // CREATE_OBJECT, CREATE_OBJECT2
		if block.GUID>>48 != 0xf130 || block.GUID&0xffffff == 0 {
			return
		}
		q.withdraw(block.GUID, self)
		guid, _ := movementinfo.CanonicalMover(block.Wire[1:])
		entry, known := spectatorCreatureEntry(block)
		if guid == block.GUID && block.ObjectType == 3 && known && entry > 0 && entry <= 0xffffff &&
			len(q.pending) < maxSpectatorCreatureSightings && len(q.handled) < maxSpectatorCreatureEntries {
			if _, handled := q.handled[entry]; !handled {
				q.pending = append(q.pending, spectatorCreatureSighting{guid: block.GUID, entry: entry})
			}
		}
	case 0: // VALUES can invalidate a sighting but cannot create one.
		if entry, known := spectatorCreatureEntry(block); known {
			q.pending = slices.DeleteFunc(q.pending, func(s spectatorCreatureSighting) bool {
				return s.guid == block.GUID && s.entry != entry
			})
		}
	case 4: // OUT_OF_RANGE
		for _, guid := range block.GUIDs {
			q.withdraw(guid, self)
		}
	}
}

func spectatorCreatureEntry(block movementinfo.ObjectBlock) (uint32, bool) {
	const entryBit = uint32(1) << 3 // OBJECT_FIELD_ENTRY
	if len(block.Masks) < 4 {
		return 0, false
	}
	mask := binary.LittleEndian.Uint32(block.Masks)
	if mask&entryBit == 0 {
		return 0, false
	}
	offset := 4 * bits.OnesCount32(mask&(entryBit-1))
	return binary.LittleEndian.Uint32(block.Values[offset:]), true
}

func (q *spectatorCreatureQueries) withdraw(guid, self uint64) {
	if guid == self {
		q.pending = q.pending[:0]
		return
	}
	q.pending = slices.DeleteFunc(q.pending, func(s spectatorCreatureSighting) bool { return s.guid == guid })
}

func (q *spectatorCreatureQueries) observeReply(body []byte) {
	if len(body) < 4 {
		return
	}
	const missing = uint32(1 << 31)
	raw := binary.LittleEndian.Uint32(body)
	entry := raw &^ missing
	if entry == 0 || entry > 0xffffff {
		return
	}
	if raw&missing != 0 {
		if len(body) == 4 && q.inFlight == entry {
			q.inFlight = 0
		}
		return
	}
	if _, err := creaturequery.Decode(body); err != nil {
		return
	}
	if q.inFlight == entry {
		q.inFlight = 0
	}
	for _, sighting := range q.pending {
		if sighting.entry == entry {
			q.handleEntry(entry)
			return
		}
	}
}

func (q *spectatorCreatureQueries) handleEntry(entry uint32) {
	if q.handled == nil {
		q.handled = make(map[uint32]struct{})
	}
	q.handled[entry] = struct{}{}
	if len(q.handled) == maxSpectatorCreatureEntries {
		q.pending = q.pending[:0]
		return
	}
	q.pending = slices.DeleteFunc(q.pending, func(s spectatorCreatureSighting) bool { return s.entry == entry })
}

func (e *engine) spectatorCreatureDelay(now time.Time) (time.Duration, bool) {
	q := &e.spectatorCreatures
	scope := e.transport.scope
	if len(q.pending) == 0 || !e.s.capture.LiveActive() || !scope.GetVisitBound() || q.visit != scope.GetVisitRevision() ||
		!e.scopedWriteAvailable(e.s.ctx) {
		return 0, false
	}
	due := q.nextWrite
	if q.inFlight != 0 && q.replyUntil.After(due) {
		due = q.replyUntil
	}
	return due.Sub(now), true
}

func (e *engine) querySpectatorCreature(now time.Time) error {
	if delay, pending := e.spectatorCreatureDelay(now); !pending || delay > 0 {
		return nil
	}
	q := &e.spectatorCreatures
	sighting := q.pending[0]
	if _, alreadyQueried := e.transport.creatureQueries[sighting.entry]; alreadyQueried {
		q.handleEntry(sighting.entry)
		return nil
	}
	if _, _, err := e.writeContext(e.s.ctx, opcode.CMSGCreatureQuery, creaturequery.Request(sighting.entry, sighting.guid)); err != nil {
		return fmt.Errorf("query observed creature template: %w", err)
	}
	q.handleEntry(sighting.entry)
	q.inFlight = sighting.entry
	written := time.Now()
	q.nextWrite = written.Add(spectatorCreatureSpacing)
	q.replyUntil = written.Add(spectatorCreatureReplyWait)
	return nil
}
