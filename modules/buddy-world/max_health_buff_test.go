package buddyworld

import "testing"

// A stamina buff at full health raises health and max health in one update,
// health first. Live 13 Dec: 5405 -> 5785 blocked every walk until restart.
func TestMaxHealthBuffAtFullHealthIsNotABodyBarrier(t *testing.T) {
	p := &observed{}
	p.known[unitHealth], p.known[unitMaxHealth] = true, true
	p.fields[unitHealth], p.fields[unitMaxHealth] = 5405, 5405
	if !bodyInputValueUnchanged(p, unitHealth, 5785) || !bodyInputValueUnchanged(p, unitMaxHealth, 5785) {
		t.Fatal("a living body's health rising with its max health must not restrict body input")
	}
	if bodyInputValueUnchanged(p, unitHealth, 0) {
		t.Fatal("death must remain a life transition")
	}
	p.fields[unitHealth] = 0
	if bodyInputValueUnchanged(p, unitHealth, 100) {
		t.Fatal("revival must remain a life transition")
	}
}
