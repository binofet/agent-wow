package movementflags

import "testing"

func TestPassiveModifiersAreNotActualAirborneMovement(t *testing.T) {
	// Independent primary enum values, not derived from the production mask.
	passive := []uint32{0, 0x10000000, 0x20000000, 0x30000000, 0x40000000, 0x50000000, 0x60000000, 0x70000000}
	for _, status := range passive {
		for _, ground := range []uint32{0, 1, 0x10, 0x100, 0x1ff} {
			if !GroundCompatible(status|ground, 0) {
				t.Fatalf("passive status %08x hid ordinary flags %08x", status, ground)
			}
		}
		for bit := uint(9); bit < 32; bit++ {
			if bit >= 28 && bit <= 30 {
				continue
			}
			if GroundCompatible(status|1<<bit, 0) {
				t.Fatalf("passive status admitted unsupported movement bit %d", bit)
			}
		}
		for _, extra := range []uint32{1, 2, 0x20, 0xffff, 0xffffffff} {
			if GroundCompatible(status, extra) {
				t.Fatal("extra movement flags became known ground mode")
			}
		}
	}
}

func TestCastCompatibleAdmitsOnlyRootBeyondGround(t *testing.T) {
	// MOVEMENTFLAG_ROOT is 0x800 in build 12340; a root stops movement, not casting.
	for _, flags := range []uint32{0x800, 0x800 | 0x1, 0x800 | 0x10000000} {
		if GroundCompatible(flags, 0) {
			t.Fatalf("root %08x became a movement-compatible state", flags)
		}
		if !CastCompatible(flags, 0) {
			t.Fatalf("rooted state %08x refused as a casting state", flags)
		}
	}
	for bit := uint(9); bit < 32; bit++ {
		if bit == 11 || bit >= 28 && bit <= 30 {
			continue
		}
		if CastCompatible(1<<bit, 0) || CastCompatible(0x800|1<<bit, 0) {
			t.Fatalf("cast readiness admitted unsupported movement bit %d", bit)
		}
	}
	if CastCompatible(0x800, 1) {
		t.Fatal("extra movement flags became a casting state")
	}
}
