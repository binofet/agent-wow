package movementinfo

import (
	"bytes"
	"encoding/binary"
	"errors"
)

// This is an in-process measurement trailer, never a realm movement packet.
// A zero first byte cannot prefix a canonical nonzero mover, so legacy full
// contact frames remain unambiguous and unchanged when no wall clipped XY.
var knockbackContactHeader = []byte{0, 'K', 'B', 'S', 1}

const MaxMeasuredKnockbackContact = 128

func MeasuredKnockbackContact(self uint64, contact Info, stopped bool, stopMs uint32) ([]byte, error) {
	if self == 0 || contact.Time == 0 || stopped && stopMs >= contact.Time || !stopped && stopMs != 0 {
		return nil, errors.New("invalid measured knockback contact timing")
	}
	wire, err := MoverFrame(self, contact)
	if err != nil || len(wire) > 128 {
		return nil, errors.New("invalid measured knockback contact frame")
	}
	if !stopped {
		return wire, nil
	}
	if len(wire) > MaxMeasuredKnockbackContact-9 {
		return nil, errors.New("measured contact exceeds original trailer bound")
	}
	out := binary.LittleEndian.AppendUint32(append([]byte(nil), knockbackContactHeader...), stopMs)
	return append(out, wire...), nil
}

func ReadMeasuredKnockbackContact(data []byte, self uint64) (Info, *uint32, bool) {
	if len(data) == 0 || len(data) > MaxMeasuredKnockbackContact {
		return Info{}, nil, false
	}
	var stop *uint32
	if data[0] == 0 {
		if len(data) < 9 || !bytes.Equal(data[:5], knockbackContactHeader) {
			return Info{}, nil, false
		}
		at := binary.LittleEndian.Uint32(data[5:9])
		stop = &at
		data = data[9:]
	}
	mover, n := CanonicalMover(data)
	if mover != self || n == 0 || len(data) > 128 {
		return Info{}, nil, false
	}
	i, ok := OwnFrame(data, self)
	if !ok || i.Time == 0 || stop != nil && *stop >= i.Time {
		return Info{}, nil, false
	}
	return i, stop, true
}
