package world

import (
	"encoding/binary"
	"math"

	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// Unit::Mount/Dismount send a packed mover, the session's uint32 order
// counter, and the height. HandleForceSpeedChangeAck consumes the matching
// counter, complete MovementInfo and height before its height-specific branch.
// Keep height out of the nine UnitMoveType speeds in living object updates.
func readMovementOrder(op uint16, body []byte) (movementinfo.RatePacket, bool) {
	if op != opcode.SMSGMoveSetCollisionHgt {
		family, known := movementinfo.RateFamilyFor(uint32(op))
		if !known || op != family.Order {
			return movementinfo.RatePacket{}, false
		}
		return movementinfo.ReadMovementRate(uint32(op), body)
	}
	guid, n := movementinfo.CanonicalMover(body)
	if n == 0 || len(body) != n+8 || !validCollisionHeight(body[n+4:]) {
		return movementinfo.RatePacket{}, false
	}
	return movementinfo.RatePacket{
		Family: movementinfo.RateFamily{Order: op, Ack: opcode.CMSGMoveSetCollisionHgtAck},
		GUID:   guid, GUIDSize: n, Counter: binary.LittleEndian.Uint32(body[n:]),
		ValueBits: binary.LittleEndian.Uint32(body[n+4:]),
	}, true
}

func ownsMovementMeasurementAck(op uint32) bool {
	family, known := movementinfo.RateFamilyFor(op)
	return op == opcode.CMSGMoveSetCollisionHgtAck || known && uint32(family.Ack) == op
}

func validCollisionHeight(body []byte) bool {
	height := math.Float32frombits(binary.LittleEndian.Uint32(body))
	return height >= 0 && !math.IsInf(float64(height), 0)
}

// These broadcasts do not describe the controlled mover when the entire
// packet identifies a different player. Malformed bodies remain barriers.
func measuredMover(op uint16, body []byte) (uint64, bool) {
	guid, n := movementinfo.CanonicalMover(body)
	if n == 0 {
		return 0, false
	}
	switch op {
	case opcode.MSGMoveTimeSkipped:
		return guid, len(body) == n+4
	case opcode.SMSGMoveSetCollisionHgt:
		_, known := readMovementOrder(op, body)
		return guid, known
	case opcode.MSGMoveSetCollisionHgt:
		if len(body) < n+4 || !validCollisionHeight(body[len(body)-4:]) {
			return 0, false
		}
		return canonicalBroadcastMover(body[:len(body)-4])
	}
	return 0, false
}
