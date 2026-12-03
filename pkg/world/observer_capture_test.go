package world

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/internal/observercapture"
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

func TestObserverLiveCaptureBindsSessionAndFlushesWhileOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "live.ndjson")
	entry := positionBody(1, 1, 2, 3, .5)
	var movement movementControl
	movement.observed(opcode.SMSGLoginVerifyWorld, entry, 99, 10)
	pose := append([]byte{1, 99}, movement.info...)
	attack, heal := []byte{1, 2, 3}, []byte{4, 5, 6}
	conn := peerConnection(t, func(p *testPeer) {
		p.expect(opcode.CMSGPlayerLogin)
		if _, err := os.Stat(path); err != nil {
			t.Errorf("capture did not open before world login: %v", err)
		}
		p.send(opcode.SMSGLoginVerifyWorld, entry)
		p.send(opcode.SMSGMessagechat, []byte("unrelated chat"))
		p.send(opcode.SMSGSpellnonmeleedamagelog, attack)
		p.send(opcode.SMSGSpellheallog, heal)
		p.sync(5)
		if got := p.expect(opcode.MSGMoveHeartbeat); !bytes.Equal(got, pose) {
			t.Errorf("world peer got movement %x, want %x", got, pose)
		}
		p.expect(opcode.CMSGLogoutRequest)
		p.send(opcode.SMSGLogoutResponse, []byte{0, 0, 0, 0, 0})
		p.send(opcode.SMSGLogoutComplete, nil)
		p.closed()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	s, err := enter(ctx, conn, Realm{1, "Test"}, Character{99, "Mira"}, nil, quietTimings(), Options{
		ObserverLiveCapturePath: path,
		ObserverLiveCaptureSelection: &observercapture.SyntheticSelection{
			Race: 1, Class: 4, Gender: 1, Level: 28, ZoneID: 12, CustomizationKnown: true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.SendPacket(ctx, opcode.MSGMoveHeartbeat, pose); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("expected private live capture: %v, %v", info, err)
	}

	// Neither queue capacity nor logout flushes these few packets. A follower
	// must see the frame lines while the world session remains open.
	want := []struct {
		direction string
		opcode    uint32
		payload   []byte
	}{
		{"server", opcode.SMSGLoginVerifyWorld, entry},
		{"server", opcode.SMSGSpellnonmeleedamagelog, attack},
		{"server", opcode.SMSGSpellheallog, heal},
		{"server", opcode.SMSGTimeSyncReq, []byte{5, 0, 0, 0}},
		{"client", opcode.MSGMoveHeartbeat, pose},
	}
	var lines [][]byte
	for {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Count(body, []byte{'\n'}) >= len(want)+1 {
			lines = bytes.Split(bytes.TrimSpace(body), []byte{'\n'})
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("live capture did not flush while session remained open")
		case <-time.After(5 * time.Millisecond):
		}
	}
	if len(lines) != len(want)+1 {
		t.Fatalf("unexpected open capture row count: %d", len(lines))
	}
	var meta struct {
		Format    string                              `json:"format"`
		Source    string                              `json:"source"`
		SessionID string                              `json:"sessionId"`
		StartedAt time.Time                           `json:"startedAt"`
		Selection *observercapture.SyntheticSelection `json:"selection"`
		Character struct {
			GUID uint64 `json:"guid,string"`
			Name string `json:"name"`
		} `json:"character"`
	}
	if err := json.Unmarshal(lines[0], &meta); err != nil || meta.Format != observercapture.LiveFormat || meta.Source != observercapture.LiveSource ||
		meta.Character.GUID != 99 || meta.Character.Name != "Mira" || meta.StartedAt.IsZero() || meta.Selection == nil || meta.Selection.Gender != 1 {
		t.Fatalf("unexpected live capture header: %+v (%v)", meta, err)
	}
	describe, err := s.InvokeJSON(ctx, "session.describe", nil)
	var identity struct {
		SessionID string `json:"sessionId"`
	}
	if err != nil || json.Unmarshal(describe, &identity) != nil || identity.SessionID == "" || identity.SessionID != meta.SessionID {
		t.Fatalf("header session %q does not match ready Core %q (%v)", meta.SessionID, identity.SessionID, err)
	}
	var prev int64
	for index, expect := range want {
		var got struct {
			Sequence  uint64 `json:"sequence"`
			AtUS      *int64 `json:"atUs"`
			AtMS      int64  `json:"atMs"`
			Direction string `json:"direction"`
			Opcode    uint32 `json:"opcode"`
			Payload   []byte `json:"payload"`
		}
		if err := json.Unmarshal(lines[index+1], &got); err != nil || got.Sequence != uint64(index+1) || got.AtUS == nil || *got.AtUS < prev ||
			got.AtMS != *got.AtUS/1000 || index == 0 && *got.AtUS != 0 ||
			got.Direction != expect.direction || got.Opcode != expect.opcode || !bytes.Equal(got.Payload, expect.payload) {
			t.Fatalf("packet %d: %+v, expected %+v (%v)", index, got, expect, err)
		}
		prev = *got.AtUS
	}
	if err := s.Logout(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	closed, err := os.ReadFile(path)
	if err != nil || !bytes.HasSuffix(closed, []byte("{\"complete\":true}\n")) {
		t.Fatalf("confirmed logout did not finish live capture (%v)", err)
	}
}

func TestObserverLiveCaptureRejectsExistingTargetBeforeWorldLogin(t *testing.T) {
	path := filepath.Join(t.TempDir(), "occupied.ndjson")
	contents := []byte("existing capture\n")
	if err := os.WriteFile(path, contents, 0600); err != nil {
		t.Fatal(err)
	}
	conn := peerConnection(t, func(p *testPeer) { p.closed() })
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := enter(ctx, conn, Realm{1, "Test"}, Character{99, "Mira"}, nil, quietTimings(), Options{ObserverLiveCapturePath: path})
	if err == nil || !strings.Contains(err.Error(), "start live spectator capture") {
		t.Fatalf("expected live capture open failure, got %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, contents) {
		t.Fatalf("existing capture was changed: %q (%v)", got, err)
	}
}

func TestObserverLiveCaptureMarksUnconfirmedDisconnect(t *testing.T) {
	path := filepath.Join(t.TempDir(), "disconnected.ndjson")
	disconnect := make(chan struct{})
	conn := peerConnection(t, func(p *testPeer) {
		p.login()
		<-disconnect
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	s, err := enter(ctx, conn, Realm{1, "Test"}, Character{99, "Mira"}, nil, quietTimings(), Options{ObserverLiveCapturePath: path})
	close(disconnect)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	select {
	case <-s.Done():
	case <-ctx.Done():
		t.Fatal("Core did not observe the disconnect")
	}
	_ = s.Close()
	data, err := os.ReadFile(path)
	if err != nil || !bytes.HasSuffix(data, []byte("{\"complete\":false}\n")) {
		t.Fatalf("disconnect did not close the capture as incomplete (%v)", err)
	}
}
