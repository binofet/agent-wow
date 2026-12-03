package main

import (
	"encoding/binary"
	"math"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func TestLivePoseUpdatePreservesFacingInStockSpline(t *testing.T) {
	character := ViewCharacter{GUID: 1, Race: 1, Class: 5}
	start := ViewPose{MapID: 349, X: 1019, Y: -458, Z: -43, Orientation: 0.31}
	for _, tc := range []struct {
		name     string
		stepX    float32
		angle    float32
		duration uint32
	}{
		{"turn in place", 0, 4.8, 1},
		{"move and face", 2, 0.31, 250},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next := start
			next.X += tc.stepX
			next.Orientation = tc.angle
			op, packet := livePoseUpdate(character, start, next, 18, 7, 2000)
			if op != opcode.SMSGMonsterMove || len(packet) != 48 {
				t.Fatalf("unexpected movement %x: %x", op, packet)
			}
			if packet[0] != 1 || packet[1] != 1 || packet[2] != 0 || packet[19] != 4 ||
				binary.LittleEndian.Uint32(packet[15:19]) != 18 || binary.LittleEndian.Uint32(packet[24:28]) != 0 ||
				binary.LittleEndian.Uint32(packet[28:32]) != tc.duration || binary.LittleEndian.Uint32(packet[32:36]) != 1 {
				t.Fatalf("unexpected spline framing: %x", packet)
			}
			worldFloat := func(offset int) float32 {
				return math.Float32frombits(binary.LittleEndian.Uint32(packet[offset:]))
			}
			if worldFloat(3) != start.X || worldFloat(7) != start.Y || worldFloat(11) != start.Z ||
				worldFloat(20) != next.Orientation || worldFloat(36) != next.X || worldFloat(40) != next.Y || worldFloat(44) != next.Z {
				t.Fatalf("spline changed observed pose or angle: %x", packet)
			}
		})
	}
}

func TestLivePoseUpdateDoesNotAnimateDiscontinuity(t *testing.T) {
	character := ViewCharacter{GUID: 1, Race: 1, Class: 5}
	start := ViewPose{MapID: 349, X: 1019, Y: -458, Z: -43, Orientation: 0.31}
	jump := start
	jump.X += 12
	op, body := livePoseUpdate(character, start, jump, 18, 7, 2000)
	if op != opcode.MSGMoveTeleportAck || len(body) == 0 {
		t.Fatalf("jump should use a position correction: %x %x", op, body)
	}
	jump.MapID = 1
	if op, body := livePoseUpdate(character, start, jump, 18, 7, 2000); op != 0 || body != nil {
		t.Fatalf("map transfer should retain its separate path: %x %x", op, body)
	}
}
