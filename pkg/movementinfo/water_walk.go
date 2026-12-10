package movementinfo

import (
	"encoding/binary"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

const WaterWalkingFlag uint32 = 0x10000000

type WaterWalkOrder struct {
	GUID    uint64
	Counter uint32
	Enable  bool
}

// Unit::SetWaterWalking sends this exact packed mover/session-counter pair.
// https://github.com/azerothcore/azerothcore-wotlk/blob/master/src/server/game/Entities/Unit/Unit.cpp
// MiscHandler::HandleMoveFlagChangeOpcode consumes the matching ACK image.
// https://github.com/azerothcore/azerothcore-wotlk/blob/master/src/server/game/Handlers/MiscHandler.cpp
func ReadWaterWalkOrder(op uint32, body []byte) (WaterWalkOrder, bool) {
	if op != opcode.SMSGMoveWaterWalk && op != opcode.SMSGMoveLandWalk {
		return WaterWalkOrder{}, false
	}
	g, n := CanonicalMover(body)
	if g == 0 || n == 0 || n+4 != len(body) {
		return WaterWalkOrder{}, false
	}
	return WaterWalkOrder{g, binary.LittleEndian.Uint32(body[n:]), op == opcode.SMSGMoveWaterWalk}, true
}
func (o WaterWalkOrder) Acknowledgement(info Info, clock uint32) ([]byte, error) {
	info.Time = clock
	if o.Enable {
		info.Flags |= WaterWalkingFlag
	} else {
		info.Flags &^= WaterWalkingFlag
	}
	b, e := Encode(info)
	if e != nil {
		return nil, e
	}
	out := binary.LittleEndian.AppendUint32(appendGUID(nil, o.GUID), o.Counter)
	out = append(out, b...)
	return binary.LittleEndian.AppendUint32(out, 0), nil
}
func ReadWaterWalkAcknowledgement(body []byte, self uint64) (Info, bool) {
	g, n := CanonicalMover(body)
	if g != self || n == 0 || len(body) < n+8 {
		return Info{}, false
	}
	i, k, e := DecodePrefix(body[n+4:])
	return i, e == nil && i.AllFinite() && n+4+k+4 == len(body) && binary.LittleEndian.Uint32(body[n+4+k:]) == 0
}

// ReadRootAcknowledgement reads CMSG_FORCE_MOVE_ROOT_ACK/UNROOT_ACK: packed
// mover GUID, the server order counter and the complete movement frame, which
// AzerothCore's HandleMoveRootAck applies through ProcessMovementInfo.
func ReadRootAcknowledgement(body []byte, self uint64) (Info, bool) {
	g, n := CanonicalMover(body)
	if g != self || n == 0 || len(body) < n+4 {
		return Info{}, false
	}
	i, k, e := DecodePrefix(body[n+4:])
	return i, e == nil && i.AllFinite() && n+4+k == len(body)
}
