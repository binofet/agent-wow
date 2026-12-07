package main

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/auth"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
)

func TestLocalReplayWithWrathProtocolClient(t *testing.T) {
	recording := testCapture(t)
	login, err := listenLocal(0)
	if err != nil {
		t.Fatal(err)
	}
	defer login.Close()
	world, err := listenLocal(0)
	if err != nil {
		t.Fatal(err)
	}
	defer world.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	var listeners sync.WaitGroup
	defer func() {
		cancel()
		listeners.Wait()
	}()
	state := &playbackServer{recording: recording, password: "SYNTHETIC", worldAddress: world.Addr().String()}
	listeners.Go(func() { acceptLocal(ctx, login, state.serveLogin) })
	listeners.Go(func() { acceptLocal(ctx, world, state.serveWorld) })

	client, err := auth.NewClient(login.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Login(ctx, observerAccount, "INCORRECT"); err == nil {
		t.Fatal("incorrect proof accepted")
	}
	authenticated, err := client.Login(ctx, observerAccount, state.password)
	if err != nil {
		t.Fatal(err)
	}
	realms, err := client.ListRealms(ctx, authenticated)
	if err != nil || len(realms) != 1 || realms[0].Address != world.Addr().String() {
		t.Fatalf("incorrect realm list: %+v, %v", realms, err)
	}
	viewer, err := worldconn.Dial(ctx, realms[0], authenticated)
	if err != nil {
		t.Fatal(err)
	}
	defer viewer.Close()
	if err := viewer.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	write := func(op uint32, body []byte) {
		t.Helper()
		if _, err := viewer.WritePacket(op, body); err != nil {
			t.Fatal(err)
		}
	}
	read := func(want uint16) []byte {
		t.Helper()
		op, body, err := viewer.ReadPacket()
		if err != nil || op != want {
			t.Fatalf("wanted opcode %#x, read %#x: %v", want, op, err)
		}
		return body
	}
	if body := read(opcode.SMSGAddonInfo); !bytes.Equal(body, make([]byte, 4)) {
		t.Fatal("unexpected viewer add-on response")
	}
	read(opcode.SMSGClientcacheVersion)
	if body := read(opcode.SMSGTutorialFlags); len(body) != 32 {
		t.Fatalf("unexpected tutorial response length %d", len(body))
	}
	write(opcode.CMSGCharEnum, nil)
	list := read(opcode.SMSGCharEnum)
	if len(list) != 276 || list[0] != 1 || binary.LittleEndian.Uint64(list[1:]) != recording.GUID ||
		string(list[9:15]) != "Arlen\x00" || binary.LittleEndian.Uint32(list[24:]) != 12 {
		t.Fatalf("incorrect character enumeration of length %d", len(list))
	}
	write(opcode.CMSGPlayerLogin, binary.LittleEndian.AppendUint64(nil, recording.GUID))
	if body := read(opcode.SMSGLoginVerifyWorld); !bytes.Equal(body, recording.Packets[0].Payload) {
		t.Fatal("starting location changed on the wire")
	}
	if body := read(opcode.SMSGUpdateObject); !bytes.Equal(body, recording.Packets[1].Payload) {
		t.Fatal("captured world update changed on the wire")
	}
	if body := read(opcode.SMSGCompressedUpdateObject); !bytes.Equal(body, recording.Packets[2].Payload) {
		t.Fatal("captured self create changed on the wire")
	}
	if body := read(opcode.SMSGForceMoveRoot); !bytes.Equal(body, []byte{1, 7, 0, 0, 0, 0}) {
		t.Fatal("viewer was not rooted for spectator playback")
	}
	read(opcode.SMSGTimeSyncReq)
	body := read(opcode.MSGMoveTeleportAck)
	if len(body) != 36 || !bytes.Equal(body[:2], []byte{1, 7}) || binary.LittleEndian.Uint32(body[2:]) != 1 ||
		binary.LittleEndian.Uint32(body[6:]) != 0x800 ||
		math.Float32frombits(binary.LittleEndian.Uint32(body[16:])) != -8940 {
		t.Fatal("successful buddy movement did not produce the expected viewer pose")
	}
	write(opcode.CMSGAttackswing, binary.LittleEndian.AppendUint64(nil, 8))
	write(opcode.CMSGPing, []byte{4, 0, 0, 0, 0, 0, 0, 0})
	if body := read(opcode.SMSGPong); !bytes.Equal(body, []byte{4, 0, 0, 0}) {
		t.Fatal("local viewer traffic was not handled as expected")
	}
	write(opcode.CMSGLogoutRequest, nil)
	if body := read(opcode.SMSGLogoutResponse); !bytes.Equal(body, []byte{0, 0, 0, 0, 1}) {
		t.Fatalf("ordinary logout response: %x", body)
	}
	read(opcode.SMSGLogoutComplete)
}

func TestKeepOpenViewerConsumesRepeatedLogoutAndContinuesHandlingTraffic(t *testing.T) {
	server, client := net.Pipe()
	var workers sync.WaitGroup
	t.Cleanup(func() {
		client.Close()
		server.Close()
		workers.Wait()
	})
	if err := client.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	stream := worldconn.New(client)
	workers.Go(func() {
		defer server.Close()
		_ = receiveViewer(&worldWire{Conn: server, keepOpen: true})
	})
	written := make(chan error, 1)
	workers.Go(func() {
		for sequence := uint32(4); sequence < 6; sequence++ {
			for range 32 {
				if _, err := stream.WritePacket(opcode.CMSGLogoutRequest, nil); err != nil {
					written <- err
					return
				}
			}
			ping := binary.LittleEndian.AppendUint32(nil, sequence)
			ping = binary.LittleEndian.AppendUint32(ping, 0)
			if _, err := stream.WritePacket(opcode.CMSGPing, ping); err != nil {
				written <- err
				return
			}
		}
		written <- nil
	})
	for sequence := uint32(4); sequence < 6; sequence++ {
		if op, body, err := stream.ReadPacket(); err != nil || op != opcode.SMSGPong ||
			!bytes.Equal(body, binary.LittleEndian.AppendUint32(nil, sequence)) {
			t.Fatalf("first response after repeated logout must be pong, without logout response or completion: opcode %x body %x err %v", op, body, err)
		}
	}
	if err := <-written; err != nil {
		t.Fatal(err)
	}
}

func TestAddonResponseMatchesAdvertisedSlots(t *testing.T) {
	list := binary.LittleEndian.AppendUint32(nil, 2)
	list = append(list, "First\x00"...)
	list = append(list, make([]byte, 9)...)
	list = append(list, "Second\x00"...)
	list = append(list, make([]byte, 13)...)
	var advertised bytes.Buffer
	advertised.Write(binary.LittleEndian.AppendUint32(nil, uint32(len(list))))
	zipped := zlib.NewWriter(&advertised)
	if _, err := zipped.Write(list); err != nil {
		t.Fatal(err)
	}
	if err := zipped.Close(); err != nil {
		t.Fatal(err)
	}
	reply, err := addonResponse(advertised.Bytes())
	if err != nil || !bytes.Equal(reply, []byte{2, 0, 0, 2, 0, 0, 0, 0, 0, 0}) {
		t.Fatalf("unexpected two-slot add-on response %x: %v", reply, err)
	}
}

func TestRejectCaptureWithUnrelatedOpcode(t *testing.T) {
	data := "{\"format\":\"warcraft-buddy-packets-v1\",\"character\":{\"guid\":\"7\",\"name\":\"Arlen\"}}\n" +
		"{\"atMs\":0,\"direction\":\"server\",\"opcode\":496,\"payload\":\"\"}\n"
	if _, err := readCapture(strings.NewReader(data)); err == nil || !strings.Contains(err.Error(), "invalid capture packet") {
		t.Fatalf("unrelated opcode accepted: %v", err)
	}
}

func testCapture(t *testing.T) *capture {
	t.Helper()
	var data bytes.Buffer
	data.WriteString("{\"format\":\"warcraft-buddy-packets-v1\",\"character\":{\"guid\":\"7\",\"name\":\"Arlen\"}}\n")
	writer := json.NewEncoder(&data)
	record := func(at int64, direction string, op uint16, body []byte) {
		t.Helper()
		row := map[string]any{"atMs": at, "direction": direction, "opcode": op, "payload": body}
		if err := writer.Encode(row); err != nil {
			t.Fatal(err)
		}
	}
	entry := make([]byte, 20)
	binary.LittleEndian.PutUint32(entry[4:], math.Float32bits(-8949.95))
	record(0, "server", opcode.SMSGLoginVerifyWorld, entry)
	record(0, "server", opcode.SMSGUpdateObject, make([]byte, 40000))
	selfCreate := []byte{1, 0, 0, 0, 3, 1, 7, 4, 1, 0}
	var compressed bytes.Buffer
	compressed.Write(binary.LittleEndian.AppendUint32(nil, uint32(len(selfCreate))))
	zipped := zlib.NewWriter(&compressed)
	if _, err := zipped.Write(selfCreate); err != nil {
		t.Fatal(err)
	}
	if err := zipped.Close(); err != nil {
		t.Fatal(err)
	}
	record(0, "server", opcode.SMSGCompressedUpdateObject, compressed.Bytes())
	movement := append([]byte{1, 7}, make([]byte, 30)...)
	binary.LittleEndian.PutUint32(movement[12:], math.Float32bits(-8940))
	record(1, "client", opcode.MSGMoveHeartbeat, movement)
	data.WriteString("{\"complete\":true}\n")
	result, err := readCapture(&data)
	if err != nil {
		t.Fatal(err)
	}
	return result
}
