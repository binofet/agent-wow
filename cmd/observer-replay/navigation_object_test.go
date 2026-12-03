package main

import (
	"encoding/hex"
	"math"
	"testing"
)

func TestNavigationObjectUpdate(t *testing.T) {
	const guid = 0xf11000007b00002a
	pose := ViewPose{MapID: 1, X: 1, Y: -2, Z: 3, Orientation: -0.5}
	packet := navigationObjectUpdate(guid, 674, pose)
	// Build 12340, unowned generic GO. This covers global and fallback positions,
	// the 24-bit counter, signed yaw, and the ascending public object fields.
	const golden = "0100000002c92a7b10f1055003000000803f000000c0000040400000803f000000c000004040000000bf000000002a000000a30a1c0000000000011f2302002a00007b000010f1210000007b0000000000803fa2020000100000000000803f01050000"
	if got := hex.EncodeToString(packet); got != golden {
		t.Fatalf("got %s\nwant %s", got, golden)
	}
	if navigationObjectUpdate(0xf110000001000001, 674, ViewPose{}) == nil {
		t.Fatal("valid identity-oriented object at the map origin was omitted")
	}
	for _, tc := range []struct {
		name    string
		guid    uint64
		display uint32
		pose    ViewPose
	}{
		{"player GUID", 42, 674, pose},
		{"missing entry", 0xf11000000000002a, 674, pose},
		{"missing counter", 0xf11000007b000000, 674, pose},
		{"missing display", guid, 0, pose},
		{"nonfinite yaw", guid, 674, ViewPose{Orientation: float32(math.NaN())}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if update := navigationObjectUpdate(tc.guid, tc.display, tc.pose); update != nil {
				t.Fatalf("unexpected packet %x", update)
			}
		})
	}
}
