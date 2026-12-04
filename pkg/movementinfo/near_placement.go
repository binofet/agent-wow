package movementinfo

import (
	"encoding/binary"
	"math"
)

// StandingPlacement is the server's packed mover, order counter and complete
// stationary MovementInfo in MSG_MOVE_TELEPORT_ACK. Other valid teleport
// modes still receive their normal ACK without starting a static-world fall.
type StandingPlacement struct {
	Mover    uint64
	Counter  uint32
	Position Info
}

func ReadStandingPlacement(wire []byte) (StandingPlacement, bool) {
	mover, n := CanonicalMover(wire)
	if mover == 0 || len(wire) != n+4+30 {
		return StandingPlacement{}, false
	}
	i, used, err := DecodePrefix(wire[n+4:])
	if err != nil || used != 30 || !i.AllFinite() || i.Flags != 0 || i.ExtraFlags != 0 || i.FallTime != 0 {
		return StandingPlacement{}, false
	}
	return StandingPlacement{mover, binary.LittleEndian.Uint32(wire[n:]), i}, true
}

// This ACK contains only the mover, counter and client clock. Its coordinates
// always come from the received order.
func (p StandingPlacement) AcknowledgedBy(wire []byte) bool {
	mover, n := CanonicalMover(wire)
	return p.Mover != 0 && mover == p.Mover && len(wire) == n+8 && binary.LittleEndian.Uint32(wire[n:]) == p.Counter
}

func (p StandingPlacement) Falling(clock uint32) Info {
	i := p.Position
	i.Flags, i.Time, i.JumpPresent = flagFalling, clock, true
	i.Jump = Jump{SinAngle: float32(math.Sin(float64(i.Orientation))), CosAngle: float32(math.Cos(float64(i.Orientation)))}
	return i
}
