// Package movementflags classifies actual observed player MovementInfo flags.
package movementflags

// PassiveModifiers change movement status, not the basic ground MovementInfo
// layout: water walking, slow falling (including rogue Safe Fall), and hover.
// Actual falling, flight, swimming, transport, roots and unknown modes remain
// excluded. This classification never proves physical ground or a valid route.
// https://github.com/azerothcore/azerothcore-wotlk/blob/master/src/server/game/Entities/Unit/UnitDefines.h
const PassiveModifiers uint32 = 0x10000000 | 0x20000000 | 0x40000000

const GroundMask uint32 = 0x1ff | PassiveModifiers

// GroundCompatible leaves knowledge, stationary/freshness, map and physical
// navigation checks to the caller. No extra MovementInfo flags are supported.
func GroundCompatible(flags, extra uint32) bool {
	return flags & ^GroundMask == 0 && extra == 0
}

// Root is MOVEMENTFLAG_ROOT. A root stops the body's own movement, not its
// casting, so it stays excluded from GroundCompatible (movement) but is
// accepted by CastCompatible (readiness to cast where the body stands).
const Root uint32 = 0x800

// CastCompatible reports whether the observed MovementInfo flags let the body
// cast from where it stands: everything GroundCompatible accepts, plus a root.
// Falling, flight, swimming, transport and unknown modes remain excluded.
func CastCompatible(flags, extra uint32) bool {
	return GroundCompatible(flags&^Root, extra)
}

const Mounted uint32 = 0x08000000

// Build-12340 MovementFlags bits named in refusal reasons.
const (
	Rooted      uint32 = 0x800
	Falling     uint32 = 0x1000
	FallingFar  uint32 = 0x2000
	airborneAny        = Falling | FallingFar
)

// UnsupportedReason names why flags that are not compatible with ordinary
// movement were refused, for a caller-supplied subject such as "self". A body
// in the air (knockback, jump, fall) is "airborne" before it is "rooted"; any
// other unsupported mode keeps the general unsupported_movement_state.
func UnsupportedReason(subject string, flags uint32) string {
	switch {
	case flags&airborneAny != 0:
		return subject + "_airborne"
	case flags&Rooted != 0:
		return subject + "_rooted"
	}
	return "unsupported_movement_state"
}

// UnsafeUnitFlags are build-12340 unit states that exclude ordinary
// self-directed movement, including external control, stun, taxi and mount.
const UnsafeUnitFlags uint32 = 0x1 | 0x4 | 0x00040000 | 0x00100000 | 0x00400000 | 0x00800000 | 0x01000000 | 0x02000000 | Mounted

// Build-12340 UNIT_FIELD_FLAGS and UNIT_FIELD_FLAGS_2 respectively.
const CannotSwim uint32 = 0x4000
const CannotTurn uint32 = 0x8000
const ForcedOrFeign uint32 = 0x40 | 0x1
