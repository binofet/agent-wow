package movementinfo

import (
	"encoding/binary"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"testing"
)

func TestCanonicalCanFlyOrdersAndACK(t *testing.T) {
	for _, op := range []uint32{opcode.SMSGMoveSetCanFly, opcode.SMSGMoveUnsetCanFly} {
		raw := binary.LittleEndian.AppendUint32(appendGUID(nil, 99), 0xffffffff)
		o, ok := ReadCanFlyOrder(op, raw)
		if !ok || o.GUID != 99 || o.Counter != 0xffffffff || o.Enable != (op == opcode.SMSGMoveSetCanFly) {
			t.Fatal(o, ok)
		}
		ack, err := o.Acknowledgement(Info{X: 1, Y: 2, Z: 3, FallTime: 936}, 45)
		guid, n := CanonicalMover(ack)
		i, k, e := DecodePrefix(ack[n+4:])
		if err != nil || e != nil || guid != 99 || binary.LittleEndian.Uint32(ack[n:]) != 0xffffffff || i.Time != 45 || i.X != 1 || i.FallTime != 936 || (i.Flags&CanFlyFlag != 0) != o.Enable || n+4+k+4 != len(ack) {
			t.Fatal("invalid exact server handler contract", i, err, e)
		}
	}
	for _, raw := range [][]byte{nil, {1, 99}, {3, 99, 0, 1, 0, 0, 0}, {1, 99, 1, 0, 0, 0, 0}, {0, 1, 0, 0, 0}} {
		if _, ok := ReadCanFlyOrder(opcode.SMSGMoveUnsetCanFly, raw); ok {
			t.Fatal("accepted ambiguous mover/order", raw)
		}
	}
}
