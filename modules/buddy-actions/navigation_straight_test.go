package buddyactions

import "testing"

// Yard-spaced samples on a straight run are not corners. Stopping at each one
// capped travel at one sample per checkpoint, under half a ghost's speed.
func TestStraightRunIsNotACorner(t *testing.T) {
	a, b := position{x: 0, y: 0, z: 0}, position{x: 1, y: 0, z: 0}
	if !straightThrough(a, b, position{x: 2, y: 0.01, z: 0}) {
		t.Fatal("a straight continuation was treated as a corner")
	}
	if straightThrough(a, b, position{x: 2, y: 0.2, z: 0}) {
		t.Fatal("an 11 degree turn was walked through")
	}
	if straightThrough(a, b, position{x: 2, y: 0, z: 0.3}) {
		t.Fatal("a change of slope was walked through")
	}
	if straightThrough(a, b, b) {
		t.Fatal("a repeated sample has no heading")
	}
}
