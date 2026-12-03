package world

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func TestObserverCaptureKeepsWorldFramesAndSuccessfulOwnMovement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "observer.ndjson")
	var movement movementControl
	movement.observed(opcode.SMSGLoginVerifyWorld, positionBody(0, 5, 2, 3, .5), 99, 10)
	clientPose := append([]byte{1, 99}, movement.info...)
	conn := peerConnection(t, func(p *testPeer) {
		p.expect(opcode.CMSGPlayerLogin)
		p.send(opcode.SMSGLoginVerifyWorld, positionBody(0, 1, 2, 3, .5))
		p.send(opcode.SMSGMessagechat, []byte("unrelated text"))
		p.send(opcode.SMSGEmote, []byte{4, 0, 0, 0, 99, 0, 0, 0, 0, 0, 0, 0})
		p.sync(5)
		if pose := p.expect(opcode.MSGMoveHeartbeat); !bytes.Equal(pose, clientPose) {
			t.Errorf("sent movement %x, expected %x", pose, clientPose)
		}
		p.expect(opcode.CMSGLogoutRequest)
		p.send(opcode.SMSGLogoutResponse, []byte{0, 0, 0, 0, 0})
		p.send(opcode.SMSGLogoutComplete, nil)
		p.closed()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	s, err := enter(ctx, conn, Realm{1, "Test"}, Character{99, "Mira"}, nil, quietTimings(), Options{ObserverCapturePath: path})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.SendPacket(ctx, opcode.MSGMoveHeartbeat, clientPose); err != nil {
		t.Fatal(err)
	}
	if err := s.Logout(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("expected private capture: %v, %v", info, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSpace(data), []byte{'\n'})
	if len(lines) != 5 || string(lines[0]) != `{"format":"warcraft-buddy-packets-v1","character":{"guid":"99","name":"Mira"}}` || string(lines[4]) != `{"complete":true}` {
		t.Fatalf("unexpected capture: %s", data)
	}
	for i, want := range []struct {
		direction string
		op        uint32
		payload   []byte
	}{
		{"server", opcode.SMSGLoginVerifyWorld, positionBody(0, 1, 2, 3, .5)},
		{"server", opcode.SMSGEmote, []byte{4, 0, 0, 0, 99, 0, 0, 0, 0, 0, 0, 0}},
		{"client", opcode.MSGMoveHeartbeat, clientPose},
	} {
		var got struct {
			Direction string
			Opcode    uint32
			Payload   []byte
		}
		if err := json.Unmarshal(lines[i+1], &got); err != nil {
			t.Fatal(err)
		}
		if got.Direction != want.direction || got.Opcode != want.op || !bytes.Equal(got.Payload, want.payload) {
			t.Fatalf("packet %d: got %+v, expected %+v", i, got, want)
		}
	}
}
