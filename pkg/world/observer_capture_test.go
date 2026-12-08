package world

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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

type liveSegmentRows struct {
	header struct {
		SessionID string    `json:"sessionId"`
		StartedAt time.Time `json:"startedAt"`
		Segment   int       `json:"segment"`
		Character struct {
			GUID uint64 `json:"guid,string"`
		} `json:"character"`
	}
	rows     []liveSegmentRow
	terminal string
}

type liveSegmentRow struct {
	Sequence uint64 `json:"sequence"`
	Opcode   uint32 `json:"opcode"`
	Payload  []byte `json:"payload"`
}

// readLiveSegments walks a live capture from path through its continuation
// links and returns each segment's header, packet rows and terminal row.
func readLiveSegments(t *testing.T, path string) []liveSegmentRows {
	t.Helper()
	var segments []liveSegmentRows
	for segment := 0; ; segment++ {
		data, err := os.ReadFile(observercapture.LiveSegmentPath(path, segment))
		if err != nil {
			t.Fatalf("segment %d: %v", segment, err)
		}
		info, err := os.Stat(observercapture.LiveSegmentPath(path, segment))
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("segment %d is not private: %v (%v)", segment, info, err)
		}
		lines := bytes.Split(bytes.TrimSpace(data), []byte{'\n'})
		var got liveSegmentRows
		if err := json.Unmarshal(lines[0], &got.header); err != nil {
			t.Fatal(err)
		}
		for _, line := range lines[1 : len(lines)-1] {
			var row liveSegmentRow
			if err := json.Unmarshal(line, &row); err != nil {
				t.Fatal(err)
			}
			got.rows = append(got.rows, row)
		}
		got.terminal = string(lines[len(lines)-1])
		segments = append(segments, got)
		if got.terminal != fmt.Sprintf(`{"complete":false,"continuation":%d}`, segment+1) {
			return segments
		}
	}
}

func TestObserverLiveCaptureRotatesIntoLinkedSegments(t *testing.T) {
	path := filepath.Join(t.TempDir(), "live.ndjson")
	heals := make([][]byte, 12)
	conn := peerConnection(t, func(p *testPeer) {
		p.expect(opcode.CMSGPlayerLogin)
		p.send(opcode.SMSGLoginVerifyWorld, positionBody(1, 1, 2, 3, .5))
		for i := range heals {
			heals[i] = bytes.Repeat([]byte{byte(i + 1)}, 200)
			p.send(opcode.SMSGSpellheallog, heals[i])
		}
		p.sync(5)
		p.expect(opcode.CMSGLogoutRequest)
		p.send(opcode.SMSGLogoutResponse, []byte{0, 0, 0, 0, 0})
		p.send(opcode.SMSGLogoutComplete, nil)
		p.closed()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	s, err := enter(ctx, conn, Realm{1, "Test"}, Character{99, "Mira"}, nil, quietTimings(), Options{
		ObserverLiveCapturePath:   path,
		ObserverLiveCaptureLimits: observercapture.LiveLimits{SegmentBytes: 1500, TotalBytes: 1 << 20},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.Logout(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("rotated live capture did not finish cleanly: %v", err)
	}
	segments := readLiveSegments(t, path)
	if len(segments) < 3 || segments[len(segments)-1].terminal != `{"complete":true}` {
		t.Fatalf("expected a completed chain of several segments, got %d ending %q", len(segments), segments[len(segments)-1].terminal)
	}
	var sequence uint64
	var payloads [][]byte
	for index, segment := range segments {
		if segment.header.SessionID != segments[0].header.SessionID || segment.header.Segment != index ||
			segment.header.Character.GUID != 99 || segment.header.StartedAt.Before(segments[0].header.StartedAt) {
			t.Fatalf("segment %d header does not continue the session: %+v", index, segment.header)
		}
		if info, err := os.Stat(observercapture.LiveSegmentPath(path, index)); err != nil || info.Size() > 1500 {
			t.Fatalf("segment %d exceeds its 1500 byte bound: %v (%v)", index, info, err)
		}
		for _, row := range segment.rows {
			if sequence++; row.Sequence != sequence {
				t.Fatalf("segment %d row sequence %d, want %d", index, row.Sequence, sequence)
			}
			if row.Opcode == opcode.SMSGSpellheallog {
				payloads = append(payloads, row.Payload)
			}
		}
	}
	if len(payloads) != len(heals) {
		t.Fatalf("got %d heal rows across segments, want %d", len(payloads), len(heals))
	}
	for i := range heals {
		if !bytes.Equal(payloads[i], heals[i]) {
			t.Fatalf("heal %d changed across rotation", i)
		}
	}
	if _, err := os.Stat(observercapture.LiveSegmentPath(path, len(segments))); !os.IsNotExist(err) {
		t.Fatalf("unexpected segment after the completed one: %v", err)
	}
}

func TestObserverLiveCaptureTotalLimitEndsIncompleteWithoutStoppingSession(t *testing.T) {
	path := filepath.Join(t.TempDir(), "live.ndjson")
	release := make(chan struct{})
	conn := peerConnection(t, func(p *testPeer) {
		p.expect(opcode.CMSGPlayerLogin)
		p.send(opcode.SMSGLoginVerifyWorld, positionBody(1, 1, 2, 3, .5))
		for i := 0; i < 20; i++ {
			p.send(opcode.SMSGSpellheallog, bytes.Repeat([]byte{byte(i)}, 200))
		}
		p.sync(5)
		<-release
		p.expect(opcode.CMSGLogoutRequest)
		p.send(opcode.SMSGLogoutResponse, []byte{0, 0, 0, 0, 0})
		p.send(opcode.SMSGLogoutComplete, nil)
		p.closed()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	s, err := enter(ctx, conn, Realm{1, "Test"}, Character{99, "Mira"}, nil, quietTimings(), Options{
		ObserverLiveCapturePath:   path,
		ObserverLiveCaptureLimits: observercapture.LiveLimits{SegmentBytes: 1500, TotalBytes: 3500},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	var segments []liveSegmentRows
	for {
		data, _ := os.ReadFile(path)
		if bytes.Contains(data, []byte(`"continuation":1`)) {
			if last, _ := os.ReadFile(observercapture.LiveSegmentPath(path, 2)); bytes.HasSuffix(last, []byte("{\"complete\":false}\n")) {
				segments = readLiveSegments(t, path)
				break
			}
		}
		select {
		case <-ctx.Done():
			t.Fatal("total limit did not end the live capture while the session stayed open")
		case <-time.After(5 * time.Millisecond):
		}
	}
	if len(segments) != 3 || segments[2].terminal != `{"complete":false}` {
		t.Fatalf("expected the total bound to end the third segment as incomplete: %d segments", len(segments))
	}
	var total int64
	for index := range segments {
		info, err := os.Stat(observercapture.LiveSegmentPath(path, index))
		if err != nil {
			t.Fatal(err)
		}
		total += info.Size()
	}
	if total > 3500 {
		t.Fatalf("live capture used %d bytes, over its 3500 byte total bound", total)
	}
	if s.Snapshot().Status != InWorld {
		t.Fatalf("capture limit changed the session: %v", s.Snapshot().Status)
	}
	close(release)
	if err := s.Logout(ctx); err != nil {
		t.Fatal(err)
	}
	// The capture failure is a logged warning; the world session closes cleanly.
	if err := s.Close(); err != nil {
		t.Fatalf("capture limit leaked into the session result: %v", err)
	}
	if data, _ := os.ReadFile(observercapture.LiveSegmentPath(path, 2)); !bytes.HasSuffix(data, []byte("{\"complete\":false}\n")) {
		t.Fatal("logout rewrote the bounded capture's terminal row")
	}
	if _, err := os.Stat(observercapture.LiveSegmentPath(path, 3)); !os.IsNotExist(err) {
		t.Fatalf("capture continued past its total bound: %v", err)
	}
}
