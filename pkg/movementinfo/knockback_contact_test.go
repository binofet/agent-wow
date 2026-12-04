package movementinfo

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestMeasuredKnockbackContactKeepsRealmFramesSeparate(t *testing.T) {
	info := Info{Time: 400, X: 3, Y: 4, Z: 5, Orientation: 1}
	for _, stopped := range []bool{false, true} {
		at := uint32(0)
		if stopped {
			at = 125
		}
		wire, err := MeasuredKnockbackContact(99, info, stopped, at)
		if err != nil {
			t.Fatal(err)
		}
		got, stop, ok := ReadMeasuredKnockbackContact(wire, 99)
		if !ok || got != info || (stop != nil) != stopped || stop != nil && *stop != at {
			t.Fatal("lost contact/timing", got, stop, ok)
		}
		ordinary, _ := MoverFrame(99, info)
		if !stopped && !bytes.Equal(ordinary, wire) {
			t.Fatal("legacy free-flight contact changed")
		}
		if stopped {
			if _, ok := OwnFrame(wire, 99); ok {
				t.Fatal("measurement envelope became a realm movement frame")
			}
		}
		for i := 0; i < len(wire); i++ {
			if _, _, ok := ReadMeasuredKnockbackContact(wire[:i], 99); ok {
				t.Fatal("truncated contact accepted", i)
			}
		}
		if _, _, ok := ReadMeasuredKnockbackContact(append(bytes.Clone(wire), 0), 99); ok {
			t.Fatal("trailing contact data")
		}
		if _, _, ok := ReadMeasuredKnockbackContact(wire, 100); ok {
			t.Fatal("foreign mover accepted")
		}
	}
	wire, _ := MeasuredKnockbackContact(99, info, true, 0)
	if _, stop, ok := ReadMeasuredKnockbackContact(wire, 99); !ok || stop == nil || *stop != 0 {
		t.Fatal("immediate real wall stop lost")
	}
	binary.LittleEndian.PutUint32(wire[5:9], 400)
	if _, _, ok := ReadMeasuredKnockbackContact(wire, 99); ok {
		t.Fatal("wall stop at/after landing accepted")
	}
}
