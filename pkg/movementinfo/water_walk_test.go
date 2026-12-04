package movementinfo

import (
	"encoding/binary"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"testing"
)

func TestWaterWalkingOrderAndAcknowledgementWire(t *testing.T) {
	for _, op := range []uint32{opcode.SMSGMoveWaterWalk, opcode.SMSGMoveLandWalk} {
		b := binary.LittleEndian.AppendUint32([]byte{1, 99}, 17)
		o, ok := ReadWaterWalkOrder(op, b)
		if !ok || o.GUID != 99 || o.Counter != 17 || o.Enable != (op == opcode.SMSGMoveWaterWalk) {
			t.Fatal("order decode", o)
		}
		original := Info{Flags: 1 | WaterWalkingFlag, Time: 10, X: 12, Y: 24, Z: 36, Orientation: .5, FallTime: 850}
		wire, err := o.Acknowledgement(original, 99)
		if err != nil {
			t.Fatal(err)
		}
		got, ok := ReadWaterWalkAcknowledgement(wire, 99)
		if !ok {
			t.Fatal("ACK decode")
		}
		want := original
		want.Time = 99
		if o.Enable {
			want.Flags |= WaterWalkingFlag
		} else {
			want.Flags &^= WaterWalkingFlag
		}
		if got != want {
			t.Fatal("changed non-mode physical fields", got, want)
		}
		if _, ok := ReadWaterWalkAcknowledgement(wire, 42); ok {
			t.Fatal("foreign ACK accepted")
		}
	}
	for _, b := range [][]byte{nil, {1, 99}, {3, 99, 0, 17, 0, 0, 0}, {1, 99, 17, 0, 0, 0, 0}} {
		if _, ok := ReadWaterWalkOrder(opcode.SMSGMoveLandWalk, b); ok {
			t.Fatal("malformed order accepted")
		}
	}
	if _, ok := ReadWaterWalkOrder(opcode.SMSGMoveUnsetCanFly, []byte{1, 99, 17, 0, 0, 0}); ok {
		t.Fatal("unverified opcode family accepted")
	}
}
