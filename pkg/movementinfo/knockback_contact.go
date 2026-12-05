package movementinfo

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
)

// This is an in-process measurement trailer, never a realm movement packet.
// A zero first byte cannot prefix a canonical nonzero mover, so legacy full
// contact frames remain unambiguous and unchanged when no wall clipped XY.
var knockbackContactHeader = []byte{0, 'K', 'B', 'S', 1}

const MaxMeasuredKnockbackContact = 128

// KnockbackImpact identifies a measured contact on the original launch clock.
// The horizontal unit normal lets both sides derive the remaining velocity
// from the order. The measurement cannot supply a new position or speed.
type KnockbackImpact struct {
	AtMs             uint32
	NormalX, NormalY float32
	RestartFall      bool
}

func (i KnockbackImpact) valid(end uint32) bool {
	n := float64(i.NormalX)*float64(i.NormalX) + float64(i.NormalY)*float64(i.NormalY)
	return i.AtMs < end && math.Abs(n-1) < .0001
}

func (i KnockbackImpact) Tangent(x, y float64) (float64, float64) {
	nx, ny := float64(i.NormalX), float64(i.NormalY)
	component := (x*nx + y*ny) / (nx*nx + ny*ny)
	return x - component*nx, y - component*ny
}

const slidingContactHeader = "\x00KBS\x02"

func MeasuredSlidingKnockbackContact(self uint64, contact Info, impact KnockbackImpact) ([]byte, error) {
	wire, err := MeasuredKnockbackContact(self, contact, false, 0)
	if err != nil || !impact.valid(contact.Time) || len(wire)+18 > MaxMeasuredKnockbackContact {
		return nil, errors.New("invalid measured knockback wall response")
	}
	out := binary.LittleEndian.AppendUint32([]byte(slidingContactHeader), impact.AtMs)
	out = appendFloats(out, impact.NormalX, impact.NormalY)
	var restart byte
	if impact.RestartFall {
		restart = 1
	}
	out = append(out, restart)
	return append(out, wire...), nil
}

// ReadKnockbackMeasurement also accepts the original free-flight and clipped
// contact representations. Their readers reject an unfamiliar version.
func ReadKnockbackMeasurement(data []byte, self uint64) (Info, *uint32, *KnockbackImpact, bool) {
	if !bytes.HasPrefix(data, []byte(slidingContactHeader)) {
		i, stop, ok := ReadMeasuredKnockbackContact(data, self)
		return i, stop, nil, ok
	}
	if len(data) <= 18 || len(data) > MaxMeasuredKnockbackContact || data[17] > 1 || data[18] == 0 {
		return Info{}, nil, nil, false
	}
	impact := KnockbackImpact{
		AtMs:        binary.LittleEndian.Uint32(data[5:9]),
		NormalX:     math.Float32frombits(binary.LittleEndian.Uint32(data[9:13])),
		NormalY:     math.Float32frombits(binary.LittleEndian.Uint32(data[13:17])),
		RestartFall: data[17] == 1,
	}
	i, _, ok := ReadMeasuredKnockbackContact(data[18:], self)
	if !ok || !impact.valid(i.Time) {
		return Info{}, nil, nil, false
	}
	return i, nil, &impact, true
}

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
