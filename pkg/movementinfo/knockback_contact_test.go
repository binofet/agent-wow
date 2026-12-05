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

func TestSlidingKnockbackContactHasBoundedVersionAndOwnMover(t *testing.T) {
	info := Info{Time: 800, X: 5, Y: -2, Z: 1, Orientation: .4}
	impact := KnockbackImpact{AtMs: 175, NormalY: -1, RestartFall: true}
	wire, err := MeasuredSlidingKnockbackContact(99, info, impact)
	if err != nil || len(wire) > MaxMeasuredKnockbackContact {
		t.Fatal("missing bounded contact", err)
	}
	got, stop, decoded, ok := ReadKnockbackMeasurement(wire, 99)
	if !ok || got != info || stop != nil || decoded == nil || *decoded != impact {
		t.Fatal("lost exact contact", got, stop, decoded)
	}
	if _, _, ok := ReadMeasuredKnockbackContact(wire, 99); ok {
		t.Fatal("older client accepted unrecognized response")
	}
	for i := 0; i < len(wire); i++ {
		if _, _, _, ok := ReadKnockbackMeasurement(wire[:i], 99); ok {
			t.Fatal("truncated response", i)
		}
	}
	if _, _, _, ok := ReadKnockbackMeasurement(wire, 100); ok {
		t.Fatal("foreign mover")
	}
	for _, v := range []bool{false, true} {
		var at uint32
		if v {
			at = 42
		}
		old, err := MeasuredKnockbackContact(99, info, v, at)
		got, stop, phase, ok := ReadKnockbackMeasurement(old, 99)
		if err != nil || !ok || got != info || (stop != nil) != v || stop != nil && *stop != at || phase != nil {
			t.Fatal("existing contact changed", stop, phase, ok, err)
		}
	}
	validPrefix := bytes.Clone(wire[:18])
	old, _ := MeasuredKnockbackContact(99, info, true, 50)
	corrupt := []struct {
		name string
		data []byte
	}{
		{"nested_old", append(bytes.Clone(validPrefix), old...)},
		{"nested_new", append(bytes.Clone(validPrefix), wire...)},
		{"trailing", append(bytes.Clone(wire), 0)},
		{"oversize", append(bytes.Clone(wire), make([]byte, MaxMeasuredKnockbackContact)...)},
	}
	for _, tc := range corrupt {
		if _, _, _, ok := ReadKnockbackMeasurement(tc.data, 99); ok {
			t.Fatal(tc.name)
		}
	}
	for _, tc := range []struct {
		name   string
		change func([]byte)
	}{
		{"unknown_version", func(b []byte) { b[4] = 3 }},
		{"non_boolean", func(b []byte) { b[17] = 2 }},
		{"not_unit", func(b []byte) { binary.LittleEndian.PutUint32(b[9:], 0x40000000) }},
		{"nonfinite", func(b []byte) { binary.LittleEndian.PutUint32(b[13:], 0x7fc00000) }},
		{"late", func(b []byte) { binary.LittleEndian.PutUint32(b[5:], info.Time) }},
	} {
		b := bytes.Clone(wire)
		tc.change(b)
		if _, _, _, ok := ReadKnockbackMeasurement(b, 99); ok {
			t.Fatal(tc.name)
		}
	}
}
