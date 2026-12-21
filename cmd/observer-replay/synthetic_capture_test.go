package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/internal/observercapture"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
)

func TestSyntheticWorldCaptureAndExactPlayback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "world.ndjson")
	actor := ViewCharacter{GUID: 1, Name: "Arlen", Race: 1, Class: 5, Gender: 1, Level: 55,
		Skin: 3, Face: 4, HairStyle: 5, HairColor: 6, CustomizationKnown: true, ZoneID: 12}
	pose := ViewPose{X: 1, Y: 2, Z: 3}
	later := ViewPose{MapID: 1, X: 4, Y: 5, Z: 6}
	selection := observercapture.SyntheticSelection{Race: actor.Race, Class: actor.Class, Gender: actor.Gender, Level: actor.Level,
		Skin: actor.Skin, Face: actor.Face, HairStyle: actor.HairStyle, HairColor: actor.HairColor,
		CustomizationKnown: actor.CustomizationKnown, ZoneID: actor.ZoneID, X: pose.X, Y: pose.Y, Z: pose.Z}
	recorder, err := observercapture.CreateSynthetic(path, actor.GUID, actor.Name, "", selection)
	if err != nil {
		t.Fatal(err)
	}
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
	world := &worldWire{Conn: server, wireCapture: recorder}
	type frame struct {
		op   uint16
		body []byte
		keep bool
	}
	move := liveFacingSpline(actor, pose, pose, 7)
	frames := []frame{
		{opcode.SMSGAuthChallenge, []byte("auth-private-fixture"), false},
		{opcode.SMSGCharEnum, []byte("login-private-fixture"), false},
		{opcode.SMSGTimeSyncReq, make([]byte, 4), false},
		{opcode.SMSGLoginVerifyWorld, liveWorldPosition(pose), true},
		{opcode.SMSGUpdateObject, liveSelfCreate(actor, pose, 1), true},
		{opcode.SMSGAuraUpdateAll, packedGUID(actor.GUID), true},
		{opcode.SMSGClientControlUpdate, append(packedGUID(actor.GUID), 0), true},
		{opcode.SMSGTimeSyncReq, make([]byte, 4), true},
		{opcode.SMSGMonsterMove, move, true},
		{opcode.SMSGMessagechat, []byte("chat-private-fixture"), false},
		{opcode.SMSGNameQueryResponse, []byte("lookup-private-fixture"), false},
		{opcode.SMSGTransferPending, binary.LittleEndian.AppendUint32(nil, later.MapID), true},
		{opcode.SMSGNewWorld, liveWorldPosition(later), true},
		{opcode.SMSGUpdateObject, liveSelfCreate(actor, later, 2), true},
	}
	sent := make(chan error, 1)
	go func() {
		for _, packet := range frames {
			if err := world.write(packet.op, packet.body); err != nil {
				sent <- err
				return
			}
		}
		sent <- nil
	}()
	clientWire := worldconn.New(client)
	for _, packet := range frames {
		op, body, err := clientWire.ReadPacket()
		if err != nil || op != packet.op || !bytes.Equal(body, packet.body) {
			t.Fatalf("capture wire write changed %#x: %#x %x %v", packet.op, op, body, err)
		}
	}
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
	if err := recorder.Finish(true); err != nil {
		t.Fatal(err)
	}
	stored, err := loadCapture(path)
	if err != nil {
		t.Fatal(err)
	}
	if !stored.Complete || stored.Selection == nil || !bytes.Equal(stored.characterList(), liveCharacterList(actor, pose)) {
		t.Fatal("synthetic selection or completion changed")
	}
	kept := 0
	for _, packet := range frames {
		if !packet.keep {
			continue
		}
		if kept >= len(stored.Packets) {
			t.Fatalf("recording omitted %#x", packet.op)
		}
		got := stored.Packets[kept]
		if got.Sequence != uint64(kept+1) || got.AtUS == nil || got.Opcode != packet.op || !bytes.Equal(got.Payload, packet.body) {
			t.Fatalf("capture record %d did not match the public wire frame: %+v", kept, got)
		}
		kept++
	}
	if kept != len(stored.Packets) {
		t.Fatal("capture retained a nonpublic or pre-entry packet")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, packet := range frames {
		if !packet.keep && bytes.HasSuffix(packet.body, []byte("private-fixture")) &&
			bytes.Contains(raw, []byte(base64.StdEncoding.EncodeToString(packet.body))) {
			t.Fatalf("debug capture leaked private packet %#x", packet.op)
		}
	}
	lines := bytes.Split(raw, []byte{10})
	var wrongOpcode capturePacket
	if err := json.Unmarshal(lines[2], &wrongOpcode); err != nil {
		t.Fatal(err)
	}
	wrongOpcode.Opcode = opcode.SMSGTimeSyncReq
	lines[2], err = json.Marshal(wrongOpcode)
	if err != nil {
		t.Fatal(err)
	}
	wrongType := bytes.Join(lines, []byte{10})
	if _, err := readCapture(bytes.NewReader(wrongType)); err == nil {
		t.Fatal("the self-create payload under a different opcode passed v2 bootstrap validation")
	}

	replayServer, replayClient := net.Pipe()
	defer replayServer.Close()
	defer replayClient.Close()
	_ = replayClient.SetReadDeadline(time.Now().Add(5 * time.Second))
	replayWorld := &worldWire{Conn: replayServer, teleportAck: make(chan struct{}, 1)}
	done := make(chan error, 1)
	go func() {
		defer replayServer.Close()
		done <- stored.send(context.Background(), replayWorld)
	}()
	replayWire := worldconn.New(replayClient)
	for _, packet := range frames {
		if !packet.keep {
			continue
		}
		op, body, err := replayWire.ReadPacket()
		if err != nil || op != packet.op || !bytes.Equal(body, packet.body) {
			t.Fatalf("playback changed the next frame %#x: %#x %x %v", packet.op, op, body, err)
		}
		if packet.op != opcode.SMSGNewWorld {
			continue
		}
		_ = replayClient.SetReadDeadline(time.Now().Add(30 * time.Millisecond))
		var timeout net.Error
		if _, _, err := replayWire.ReadPacket(); err == nil {
			t.Fatal("playback sent the next map's object before worldport ACK")
		} else if !errors.As(err, &timeout) || !timeout.Timeout() {
			t.Fatalf("waiting for next map: %v", err)
		}
		_ = replayClient.SetReadDeadline(time.Now().Add(5 * time.Second))
		replayWorld.teleportAck <- struct{}{}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, _, err := replayWire.ReadPacket(); !errors.Is(err, io.EOF) {
		t.Fatalf("playback supplied an extra packet: %v", err)
	}
}

func TestSyntheticBootstrapFailureReportedAtNormalShutdown(t *testing.T) {
	for _, test := range []struct {
		name     string
		err      error
		stopping bool
	}{
		{"viewer closes normally", io.EOF, false},
		{"operator stops listener", net.ErrClosed, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "partial.ndjson")
			recorder, err := observercapture.CreateSynthetic(path, 1, "Arlen", "", observercapture.SyntheticSelection{Race: 1, Class: 5})
			if err != nil {
				t.Fatal(err)
			}
			recorder.SyntheticServer(opcode.SMSGLoginVerifyWorld, liveWorldPosition(ViewPose{}))
			var message bytes.Buffer
			finishSyntheticWorldCapture(log.New(&message, "", 0), recorder, test.err, test.stopping)
			if !bytes.Contains(message.Bytes(), []byte("viewer wire capture:")) {
				t.Fatalf("the capture failure was lost in transport teardown: %q", message.Bytes())
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(raw, []byte(`"complete":true`)) {
				t.Fatal("a header and world position alone were marked playable")
			}
		})
	}
}

func TestSyntheticReplayPreservesSpacingAfterSlowWorldport(t *testing.T) {
	at := func(us int64) *int64 { return &us }
	recording := &capture{Packets: []capturePacket{
		{Opcode: opcode.SMSGNewWorld, AtUS: at(0), Payload: liveWorldPosition(ViewPose{MapID: 1})},
		{Opcode: opcode.SMSGUpdateObject, AtUS: at(8000), Payload: []byte{1}},
		{Opcode: opcode.SMSGMonsterMove, AtUS: at(128000), Payload: []byte{2}},
	}}
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
	world := &worldWire{Conn: server, teleportAck: make(chan struct{}, 1)}
	done := make(chan error, 1)
	go func() { done <- recording.sendSynthetic(context.Background(), world) }()
	wire := worldconn.New(client)
	if op, _, err := wire.ReadPacket(); err != nil || op != opcode.SMSGNewWorld {
		t.Fatalf("new map: %#x %v", op, err)
	}
	time.Sleep(150 * time.Millisecond)
	world.teleportAck <- struct{}{}
	if op, _, err := wire.ReadPacket(); err != nil || op != opcode.SMSGUpdateObject {
		t.Fatalf("first frame after worldport: %#x %v", op, err)
	}
	first := time.Now()
	if op, _, err := wire.ReadPacket(); err != nil || op != opcode.SMSGMonsterMove {
		t.Fatalf("following frame: %#x %v", op, err)
	}
	if gap := time.Since(first); gap < 60*time.Millisecond {
		t.Fatalf("recorded 120 ms gap collapsed to %v after a slow map load", gap)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
