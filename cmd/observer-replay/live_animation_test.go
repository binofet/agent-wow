package main

import (
	"bytes"
	"encoding/binary"
	"net"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
)

func TestLiveActionVisualsProjectsObservedFieldsAndChannelStop(t *testing.T) {
	before := LiveActionVisuals{}
	after := LiveActionVisuals{
		UnitFlagsKnown: true, UnitFlags: viewerVisualUnitFlags | 0x00800001,
		ChannelSpellKnown: true, ChannelSpellID: 15407,
		ChannelObjectKnown: true, ChannelObjectGUID: 0xF130000000000004,
	}
	const guid = 1
	want := []byte{1, 0, 0, 0, 0, 1, 1, 2}
	for _, v := range []uint32{0x00700000, 0x08000000, 4, 0xF1300000, 15407, viewerVisualUnitFlags} {
		want = binary.LittleEndian.AppendUint32(want, v)
	}
	if got := after.updateFields(guid, before); !bytes.Equal(got, want) {
		t.Fatalf("observed update: got %x want %x", got, want)
	}
	if got := before.updateFields(guid, after); got != nil {
		t.Fatalf("unknown fields unexpectedly cleared the visual state: %x", got)
	}
	unchanged := after
	unchanged.UnitFlags ^= 0x00002000
	if got := unchanged.updateFields(guid, after); got != nil {
		t.Fatalf("unrelated unit flag changed the visual state: %x", got)
	}

	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	if err := client.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	stopped := LiveActionVisuals{ChannelSpellKnown: true, ChannelObjectKnown: true}
	done := make(chan error, 1)
	go func() { done <- stopped.sendChanges(&worldWire{Conn: server}, guid, after) }()
	wire := worldconn.New(client)
	if op, body, err := wire.ReadPacket(); err != nil || op != opcode.SMSGUpdateObject ||
		!bytes.Equal(body, stopped.updateFields(guid, after)) {
		t.Fatalf("channel fields: opcode %x body %x err %v", op, body, err)
	}
	if op, body, err := wire.ReadPacket(); err != nil || op != opcode.MSGChannelUpdate ||
		!bytes.Equal(body, []byte{1, 1, 0, 0, 0, 0}) {
		t.Fatalf("channel finish: opcode %x body %x err %v", op, body, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestCombatWaitsForTheRaidInterface(t *testing.T) {
	world := &worldWire{}
	fighting := LiveActionVisuals{UnitFlagsKnown: true, UnitFlags: 0x00080000, ChannelSpellKnown: true, ChannelSpellID: 5}
	atLogin := fighting.whileLoading(world)
	if atLogin.UnitFlagsKnown || atLogin.ChannelSpellID != 5 {
		t.Fatalf("combat reached the loading interface: %+v", atLogin)
	}
	peaceful := LiveActionVisuals{UnitFlagsKnown: true}
	if peaceful.whileLoading(world) != peaceful {
		t.Fatal("a character out of combat was withheld")
	}
	if _, err := handleViewerRequest(world, opcode.CMSGRequestRaidInfo, nil); err != nil {
		t.Fatal(err)
	}
	loaded := fighting.whileLoading(world)
	want := binary.LittleEndian.AppendUint32(nil, 0x00080000)
	if body := loaded.updateFields(1, atLogin); !bytes.HasSuffix(body, want) {
		t.Fatalf("combat was not sent after loading: %x", body)
	}
}
