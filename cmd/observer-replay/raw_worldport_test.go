package main

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/internal/observercapture"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
)

func TestRawCaptureReplayWaitsForCopiedWorldport(t *testing.T) {
	actor := ViewCharacter{GUID: 7, Name: "Arlen", Race: 1, Class: 5, Gender: 1, Level: 55}
	first := ViewPose{X: 1, Y: 2, Z: 3}
	afterPort := ViewPose{MapID: 1, X: 4, Y: 5, Z: 6}
	nearby := liveSceneUnit{character: ViewCharacter{GUID: 8, Race: 1, Class: 1, Level: 55},
		player: true, pose: first, scale: 1}
	nearby.character.VisibleItems[4], nearby.character.VisibleItemsKnown[4] = 19019, true
	batch := binary.LittleEndian.AppendUint32(nil, 2)
	batch = append(batch, nearby.create(17)[4:]...)
	nearby.character.VisibleItems[4] = 20503
	batch = append(batch, nearby.values()[4:]...)
	compressed := bytes.NewBuffer(binary.LittleEndian.AppendUint32(nil, uint32(len(batch))))
	zipped := zlib.NewWriter(compressed)
	if _, err := zipped.Write(batch); err != nil {
		t.Fatal(err)
	}
	if err := zipped.Close(); err != nil {
		t.Fatal(err)
	}

	type frame struct {
		op   uint16
		body []byte
	}
	entry := frame{opcode.SMSGLoginVerifyWorld, liveWorldPosition(first)}
	self := frame{opcode.SMSGUpdateObject, liveSelfCreate(actor, first, 1)}
	peers := frame{opcode.SMSGCompressedUpdateObject, compressed.Bytes()}
	transfer := frame{opcode.SMSGTransferPending, binary.LittleEndian.AppendUint32(nil, afterPort.MapID)}
	port := frame{opcode.SMSGNewWorld, liveWorldPosition(afterPort)}
	newSelf := frame{opcode.SMSGUpdateObject, liveSelfCreate(actor, afterPort, 21)}
	originals := []frame{entry, self, peers, transfer, port, newSelf}
	path := filepath.Join(t.TempDir(), "original.ndjson")
	recording, err := observercapture.Create(path, actor.GUID, actor.Name)
	if err != nil {
		t.Fatal(err)
	}
	for _, packet := range originals {
		recording.Server(packet.op, packet.body)
	}
	recording.Server(opcode.SMSGMessagechat, []byte("excluded fixture chat"))
	if err := recording.Finish(true); err != nil {
		t.Fatal(err)
	}
	tape, err := loadCapture(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(tape.Packets) != len(originals) {
		t.Fatalf("source tape frame count %d, want %d", len(tape.Packets), len(originals))
	}

	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	wire := &worldWire{Conn: server, teleportAck: make(chan struct{}, 1)}
	receiveDone := make(chan error, 1)
	go func() { receiveDone <- receiveViewer(wire) }()
	sendDone := make(chan error, 1)
	go func() { sendDone <- tape.send(ctx, wire) }()
	copied := worldconn.New(client)

	read := func(want frame) {
		t.Helper()
		op, body, err := copied.ReadPacket()
		if err != nil || op != want.op {
			t.Fatalf("copied client received opcode %#x, want %#x: %v", op, want.op, err)
		}
		if !bytes.Equal(body, want.body) {
			t.Fatalf("copied client changed the admitted payload for opcode %#x", op)
		}
	}
	if err := client.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	read(entry)
	read(self)
	read(frame{opcode.SMSGForceMoveRoot, append(packedGUID(actor.GUID), 0, 0, 0, 0)})
	read(frame{opcode.SMSGTimeSyncReq, make([]byte, 4)})
	read(peers)
	read(transfer)
	read(port)

	if err := client.SetReadDeadline(time.Now().Add(25 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	op, _, err := copied.ReadPacket()
	var timeout net.Error
	if !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Fatalf("copied client saw frame %#x before its worldport ACK: %v", op, err)
	}
	if err := client.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := copied.WritePacket(opcode.MSGMoveWorldportAck, nil); err != nil {
		t.Fatal(err)
	}
	read(newSelf)
	read(frame{opcode.SMSGForceMoveRoot, append(packedGUID(actor.GUID), 1, 0, 0, 0)})
	read(frame{opcode.SMSGTimeSyncReq, make([]byte, 4)})
	if err := <-sendDone; err != nil {
		t.Fatal(err)
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	<-receiveDone
}
