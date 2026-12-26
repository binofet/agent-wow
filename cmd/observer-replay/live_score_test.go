package main

import (
	"encoding/binary"
	"net"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/maps"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
)

// A match without its zone reached the viewer without any score.
func TestEveryBattlegroundGetsItsScore(t *testing.T) {
	for _, id := range []uint32{30, 489, 529, 566, 607, 628} {
		t.Run(maps.MapName(id), func(t *testing.T) {
			server, viewer := net.Pipe()
			defer server.Close()
			defer viewer.Close()
			done := make(chan error, 1)
			go func() {
				done <- sendMatchStates(&worldWire{Conn: server}, nil,
					liveFrame{pose: ViewPose{MapID: id}, states: map[uint32]int32{2749: 120}})
				server.Close()
			}()
			op, b, err := worldconn.New(viewer).ReadPacket()
			if err != nil || op != opcode.SMSGInitWorldStates || len(b) != 22 {
				t.Fatalf("got %#x, %d bytes (%v)", op, len(b), err)
			}
			if got := binary.LittleEndian.Uint32(b); got != id {
				t.Fatalf("map %d, want %d", got, id)
			}
			if zone := binary.LittleEndian.Uint32(b[4:]); maps.ZoneName(zone) != maps.MapName(id) {
				t.Fatalf("zone %d is %q", zone, maps.ZoneName(zone))
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}
