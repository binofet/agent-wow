package movementinfo

import (
	"encoding/binary"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

const CanFlyFlag uint32 = 0x01000000

type CanFlyOrder struct {
	GUID    uint64
	Counter uint32
	Enable  bool
}

// Unit::SetCanFly sends exactly a canonical packed mover and session counter.
func ReadCanFlyOrder(op uint32, body []byte) (CanFlyOrder, bool) {
	if op != opcode.SMSGMoveSetCanFly && op != opcode.SMSGMoveUnsetCanFly {
		return CanFlyOrder{}, false
	}
	guid, n := CanonicalMover(body)
	if guid == 0 || n == 0 || n+4 != len(body) {
		return CanFlyOrder{}, false
	}
	return CanFlyOrder{GUID: guid, Counter: binary.LittleEndian.Uint32(body[n:]), Enable: op == opcode.SMSGMoveSetCanFly}, true
}

func (o CanFlyOrder) Acknowledgement(info Info, clock uint32) ([]byte, error) {
	info.Time = clock
	if o.Enable {
		info.Flags |= CanFlyFlag
	} else {
		info.Flags &^= CanFlyFlag
	}
	raw, err := Encode(info)
	if err != nil {
		return nil, err
	}
	out := binary.LittleEndian.AppendUint32(appendGUID(nil, o.GUID), o.Counter)
	out = append(out, raw...)
	// HandleMoveFlagChangeOpcode reads this uint32, but does not use its value.
	return binary.LittleEndian.AppendUint32(out, 0), nil
}
