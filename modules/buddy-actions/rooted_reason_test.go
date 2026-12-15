package buddyactions

import "testing"

// DMW run 3: a 15 s server root refused every approach_target with the
// general unsupported_movement_state, so Lua could not tell "rooted: act in
// place (Taunt)" from a mode it cannot handle. Self root and airtime are now
// named; other unsupported modes keep the general reason.
func TestUnsupportedSelfMovementNamesRootAndAirtime(t *testing.T) {
	for _, tc := range []struct {
		flags uint32
		want  string
	}{
		{0x800, "self_rooted"},
		{0x800 | 0x1, "self_rooted"},
		{0x1000, "self_airborne"},
		{0x2000 | 0x1000, "self_airborne"},
		{0x800 | 0x1000, "self_airborne"},
		{0x200000, "unsupported_movement_state"},
		{0x200, "unsupported_movement_state"},
	} {
		_, f, _ := rig(t)
		f.world.Self.MovementFlags = tc.flags
		if got := safeSelfCombat(f.world, 1); got != tc.want {
			t.Errorf("safeSelfCombat flags %#x: got %q want %q", tc.flags, got, tc.want)
		}
		if got := safePlayers(f.world, 1); got != tc.want {
			t.Errorf("safePlayers flags %#x: got %q want %q", tc.flags, got, tc.want)
		}
	}
	// The owner's mode is not the body's: it keeps the general reason.
	_, f, _ := rig(t)
	f.world.Owner.MovementFlags = 0x800
	if got := safePlayers(f.world, 1); got != "unsupported_movement_state" {
		t.Fatal("owner root reported as own", got)
	}
}
