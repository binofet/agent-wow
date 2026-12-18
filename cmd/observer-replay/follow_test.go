package main

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/internal/observercapture"
	"github.com/agent-wow/agent-wow/pkg/creaturequery"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
)

func followFixtureHeader(t *testing.T, file *os.File, who ViewCharacter) {
	t.Helper()
	header := map[string]any{
		"format": observercapture.LiveFormat, "source": observercapture.LiveSource,
		"sessionId": "aw-fixture", "startedAt": time.Now().Add(-time.Second).UTC(),
		"character": map[string]string{"guid": "3", "name": who.Name},
		"selection": observercapture.SyntheticSelection{Race: who.Race, Class: who.Class, Gender: who.Gender, Level: who.Level},
	}
	if err := json.NewEncoder(file).Encode(header); err != nil {
		t.Fatal(err)
	}
}

func followFixtureRow(t *testing.T, sequence uint64, dir string, op uint16, body []byte) []byte {
	t.Helper()
	at := int64(sequence - 1)
	atUS := 1000 * at
	// The producer's row shape omits the terminal property on packet rows.
	line, err := json.Marshal(struct {
		AtMS      int64  `json:"atMs"`
		AtUS      int64  `json:"atUs"`
		Sequence  uint64 `json:"sequence"`
		Direction string `json:"direction"`
		Opcode    uint16 `json:"opcode"`
		Payload   []byte `json:"payload"`
	}{at, atUS, sequence, dir, op, body})
	if err != nil {
		t.Fatal(err)
	}
	return append(line, '\n')
}

func followFixtureAppend(t *testing.T, file *os.File, rows ...[]byte) {
	t.Helper()
	for _, row := range rows {
		if _, err := file.Write(row); err != nil {
			t.Fatal(err)
		}
	}
}

func followFixtureCreate(t *testing.T, who ViewCharacter, at ViewPose) []byte {
	t.Helper()
	// A foreign block leading the compressed batch must not be mistaken for
	// the own player the stock client controls.
	self := liveSelfCreate(who, at, 0)
	other := []byte{4, 1, 0, 0, 0, 1, 5} // One out-of-range GUID.
	update := binary.LittleEndian.AppendUint32(nil, 2)
	update = append(append(update, other...), self[4:]...)
	var encoded bytes.Buffer
	encoded.Write(binary.LittleEndian.AppendUint32(nil, uint32(len(update))))
	writer := zlib.NewWriter(&encoded)
	if _, err := writer.Write(update); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return encoded.Bytes()
}

func TestFollowCaptureRelaysGrowingPrefixInOrder(t *testing.T) {
	// This fixture waits for each response before writing the next batch.
	// Budget playout for all 13 batches, keeping each read deadline unchanged.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second+13*followPlayoutDelay)
	defer cancel()
	path := filepath.Join(t.TempDir(), "observed.ndjson")
	who := ViewCharacter{GUID: 3, Name: "Joel", Race: 1, Class: 1, Level: 60}
	file, err := observercapture.CreateLive(path, who.GUID, who.Name, "aw-fixture",
		&observercapture.SyntheticSelection{Race: who.Race, Class: who.Class, Level: who.Level})
	if err != nil {
		t.Fatal(err)
	}
	finished := false
	defer func() {
		if !finished {
			_ = file.Finish(false)
		}
	}()
	pose := ViewPose{MapID: 429, X: 5, Y: -14, Z: 17, Orientation: 2}
	position, create := liveWorldPosition(pose), followFixtureCreate(t, who, pose)
	buttons := []byte{0, 1, 2, 3}
	file.Server(opcode.SMSGLoginVerifyWorld, position)
	file.Server(opcode.SMSGActionButtons, buttons)
	file.Server(opcode.SMSGCompressedUpdateObject, create)
	feed, err := openFollowCapture(ctx, path, who, "aw-fixture")
	if err != nil {
		t.Fatal(err)
	}
	defer feed.file.Close()
	if feed.characterGUID() != who.GUID || !bytes.Equal(feed.characterList(), liveCharacterList(who, pose)) {
		t.Fatal("character list differs from the selected bootstrapped client")
	}
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	world := &worldWire{Conn: a, teleportAck: make(chan struct{}, 1)}
	copied := worldconn.New(b)
	result := make(chan error, 1)
	go func() { result <- feed.send(ctx, world) }()
	read := func(op uint16, payload []byte) {
		t.Helper()
		_ = b.SetReadDeadline(time.Now().Add(time.Second))
		frameOp, frameBody, err := copied.ReadPacket()
		if err != nil || frameOp != op || !bytes.Equal(frameBody, payload) {
			t.Fatalf("read op=%#x %x (%v), want %#x %x", frameOp, frameBody, err, op, payload)
		}
	}
	read(opcode.SMSGLoginVerifyWorld, position)
	read(opcode.SMSGActionButtons, buttons)
	read(opcode.SMSGCompressedUpdateObject, create)
	read(opcode.SMSGClientControlUpdate, append(packedGUID(who.GUID), 0))
	nextPose := ViewPose{MapID: 430, X: 5, Y: -17, Z: 19, Orientation: 1}
	nextPosition := liveWorldPosition(nextPose)
	transfer := binary.LittleEndian.AppendUint32(nil, nextPose.MapID)
	nextCreate := followFixtureCreate(t, who, nextPose)
	move := append(packedGUID(who.GUID), liveMovementInfo(position[4:], 5)...)
	world.teleportAck <- struct{}{} // Stale acknowledgment cannot unblock the next transfer.
	file.Server(opcode.SMSGTransferPending, transfer)
	file.Server(opcode.SMSGNewWorld, nextPosition)
	file.ClientMovement(opcode.MSGMoveHeartbeat, move) // Pre-create owner pose is from the old map.
	file.Server(opcode.SMSGCompressedUpdateObject, nextCreate)
	read(opcode.SMSGTransferPending, transfer)
	read(opcode.SMSGNewWorld, nextPosition)
	_ = b.SetReadDeadline(time.Now().Add(75 * time.Millisecond))
	if _, _, err := copied.ReadPacket(); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("sent a frame before receiving the copied viewer's ACK: %v", err)
	}
	_, _ = handleViewerRequest(world, opcode.MSGMoveWorldportAck, nil)
	read(opcode.SMSGCompressedUpdateObject, nextCreate)
	read(opcode.SMSGClientControlUpdate, append(packedGUID(who.GUID), 0))
	move = gaitSampleAt(t, who.GUID, nextPose, 1, 60127)
	file.ClientMovement(opcode.MSGMoveStartForward, move)
	read(opcode.MSGMoveStartForward, move)
	foreignRoot := binary.LittleEndian.AppendUint32(packedGUID(who.GUID+1), 15)
	file.Server(opcode.SMSGForceMoveRoot, foreignRoot)
	read(opcode.SMSGForceMoveRoot, foreignRoot)
	ownRoot := binary.LittleEndian.AppendUint32(packedGUID(who.GUID), 16)
	file.Server(opcode.SMSGForceMoveRoot, ownRoot)
	_ = b.SetReadDeadline(time.Now().Add(time.Second))
	op, body, err := copied.ReadPacket()
	groundPose := liveSelfMove(who, nextPose, 0, 60127)
	if err != nil || op != opcode.MSGMoveTeleportAck || !bytes.Equal(body, groundPose) {
		t.Fatalf("root did not stop the owned prediction at its last exact pose: %#x %x (%v)", op, body, err)
	}
	read(opcode.SMSGClientControlUpdate, append(packedGUID(who.GUID), 0))
	read(opcode.SMSGForceMoveRoot, ownRoot)
	file.ClientMovement(opcode.MSGMoveHeartbeat, move) // Root has authority over this otherwise valid body.
	file.Server(opcode.SMSGForceMoveUnroot, ownRoot)
	read(opcode.SMSGForceMoveUnroot, ownRoot)
	stop := gaitSampleAt(t, who.GUID, nextPose, 0, 60227)
	file.ClientMovement(opcode.MSGMoveStop, stop)
	read(opcode.MSGMoveStop, stop)
	sourceControl := append(packedGUID(who.GUID), 1)
	file.Server(opcode.SMSGClientControlUpdate, sourceControl)
	read(opcode.SMSGClientControlUpdate, sourceControl)
	read(opcode.SMSGClientControlUpdate, append(packedGUID(who.GUID), 0))
	ownTeleport := liveSelfMove(who, nextPose, 804, 71)
	file.Server(opcode.MSGMoveTeleportAck, ownTeleport)
	read(opcode.MSGMoveTeleportAck, ownTeleport)
	read(opcode.SMSGClientControlUpdate, append(packedGUID(who.GUID), 0))
	foreign := who
	foreign.GUID++
	foreignTeleport := liveSelfMove(foreign, nextPose, 805, 73)
	file.Server(opcode.MSGMoveTeleportAck, foreignTeleport)
	read(opcode.MSGMoveTeleportAck, foreignTeleport)
	const entry = 0x33
	const enemyGUID = 0xf130000033000001
	enemy := liveSceneUnit{character: ViewCharacter{GUID: enemyGUID, Level: 55}, entry: entry, pose: nextPose, scale: 1}
	enemyCreate := enemy.create(74)
	file.Server(opcode.SMSGUpdateObject, enemyCreate)
	read(opcode.SMSGUpdateObject, enemyCreate)
	request := creaturequery.Request(entry, enemyGUID)
	if ended, err := handleViewerRequest(world, opcode.CMSGCreatureQuery, request); err != nil || ended {
		t.Fatalf("local query before its observed response ended=%v, err=%v", ended, err)
	}
	template := binary.LittleEndian.AppendUint32(nil, entry)
	template = append(template, "Fixture Warden\x00\x00\x00\x00\x00\x00"...)
	templateTail := make([]byte, 77)
	binary.LittleEndian.PutUint32(templateTail[4:], 7)
	template = append(template, templateTail...)
	if _, err := creaturequery.Decode(template); err != nil {
		t.Fatal(err)
	}
	file.Server(opcode.SMSGCreatureQueryResponse, template)
	spellDamage := append(packedGUID(enemyGUID), packedGUID(who.GUID)...)
	for _, word := range []uint32{585, 9, 0} {
		spellDamage = binary.LittleEndian.AppendUint32(spellDamage, word)
	}
	spellDamage = append(spellDamage, 2) // Holy school.
	spellDamage = append(spellDamage, make([]byte, 19)...)
	file.Server(opcode.SMSGSpellnonmeleedamagelog, spellDamage)
	read(opcode.SMSGCreatureQueryResponse, template)
	read(opcode.SMSGSpellnonmeleedamagelog, spellDamage)
	answered := make(chan error, 1)
	go func() {
		_, err := handleViewerRequest(world, opcode.CMSGCreatureQuery, request)
		answered <- err
	}()
	read(opcode.SMSGCreatureQueryResponse, template)
	if err := <-answered; err != nil {
		t.Fatal(err)
	}
	nameBody := append(packedGUID(3), []byte("\x00Joel\x00\x00\x01\x00\x01\x00")...)
	file.Server(opcode.SMSGNameQueryResponse, nameBody)
	err = file.Finish(true)
	finished = true
	if err != nil {
		t.Fatal(err)
	}
	read(opcode.SMSGNameQueryResponse, nameBody)
	if err := <-result; !errors.Is(err, errObservedEnded) {
		t.Fatalf("terminal result %v", err)
	}
	if op, payload, ok := world.recorded.lookup(opcode.CMSGNameQuery, binary.LittleEndian.AppendUint64(nil, 3)); !ok ||
		op != opcode.SMSGNameQueryResponse || !bytes.Equal(payload, nameBody) {
		t.Fatal("captured metadata was not served from its exact original response")
	}
}

func TestFollowCaptureDistinguishesViewerSocketCloseFromSourceEnd(t *testing.T) {
	for _, tc := range []struct {
		name string
		want error
	}{
		{"viewer socket closes", errObservedViewerDisconnected},
		{"viewer sends a malformed packet", errInvalidViewerPacketSize},
		{"source completes", errObservedEnded},
		{"source stops incomplete", errObservedIncomplete},
		{"relay is canceled", context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bound, timeout := context.WithTimeout(t.Context(), 3*time.Second)
			defer timeout()
			ctx, cancel := context.WithCancel(bound)
			defer cancel()
			path := filepath.Join(t.TempDir(), "observed.ndjson")
			who := ViewCharacter{GUID: 3, Name: "Joel", Race: 1, Class: 1, Level: 60}
			writer, err := observercapture.CreateLive(path, who.GUID, who.Name, "aw-fixture",
				&observercapture.SyntheticSelection{Race: who.Race, Class: who.Class, Level: who.Level})
			if err != nil {
				t.Fatal(err)
			}
			finished := false
			defer func() {
				if !finished {
					_ = writer.Finish(false)
				}
			}()
			pose := ViewPose{MapID: 429}
			writer.Server(opcode.SMSGLoginVerifyWorld, liveWorldPosition(pose))
			writer.Server(opcode.SMSGUpdateObject, liveSelfCreate(who, pose, 0))
			feed, err := openFollowCapture(ctx, path, who, "aw-fixture")
			if err != nil {
				t.Fatal(err)
			}
			defer feed.file.Close()

			server, client := net.Pipe()
			defer server.Close()
			defer client.Close()
			stop := context.AfterFunc(ctx, func() { _ = server.Close() })
			defer stop()
			terminal := make(chan error, 1)
			feed.onEnd = func(err error) { terminal <- err }
			playbackDone := make(chan error, 1)
			playback := &playbackServer{recording: feed}
			go func() { playbackDone <- playback.playWorld(ctx, &worldWire{Conn: server}) }()

			_ = client.SetReadDeadline(time.Now().Add(time.Second))
			copied := worldconn.New(client)
			for _, want := range []uint16{opcode.SMSGLoginVerifyWorld, opcode.SMSGUpdateObject, opcode.SMSGClientControlUpdate} {
				if op, _, err := copied.ReadPacket(); err != nil || op != want {
					t.Fatalf("world entry got %#x, want %#x: %v", op, want, err)
				}
			}
			switch tc.want {
			case errObservedViewerDisconnected:
				// The paired source is still open and waiting for more packets.
				if err := client.Close(); err != nil {
					t.Fatal(err)
				}
			case errInvalidViewerPacketSize:
				_ = client.SetWriteDeadline(time.Now().Add(time.Second))
				// A zero-length frame is invalid even though the full header arrived.
				if _, err := client.Write(make([]byte, 6)); err != nil {
					t.Fatal(err)
				}
			case context.Canceled:
				cancel()
			default:
				finished = true
				if err := writer.Finish(tc.want == errObservedEnded); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case err := <-terminal:
				if !errors.Is(err, tc.want) {
					t.Fatalf("terminal result %v, want %v", err, tc.want)
				}
			case <-bound.Done():
				t.Fatal("playback did not report a terminal reason")
			}
			select {
			case err := <-playbackDone:
				if (tc.want == errObservedIncomplete || tc.want == errInvalidViewerPacketSize) && !errors.Is(err, tc.want) {
					t.Fatalf("world serve returned %v, want %v", err, tc.want)
				}
			case <-bound.Done():
				t.Fatal("playback world loop did not exit")
			}
		})
	}
}

func TestFollowCaptureDistinguishesClosedWriter(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	path := filepath.Join(t.TempDir(), "observed.ndjson")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	who := ViewCharacter{GUID: 3, Name: "Joel", Race: 1, Class: 1, Level: 60}
	pose := ViewPose{MapID: 429}
	followFixtureHeader(t, file, who)
	followFixtureAppend(t, file,
		followFixtureRow(t, 1, "server", opcode.SMSGLoginVerifyWorld, liveWorldPosition(pose)),
		followFixtureRow(t, 2, "server", opcode.SMSGUpdateObject, liveSelfCreate(who, pose, 0)))
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	feed, err := openFollowCapture(ctx, path, who, "aw-fixture")
	if err != nil {
		t.Fatal(err)
	}
	defer feed.file.Close()
	closed, err := observercapture.LiveWriterClosed(feed.file)
	if err != nil {
		t.Fatal(err)
	}
	if !closed {
		t.Skip("the platform does not expose the producer file's lifecycle")
	}
	if _, err := feed.next(ctx); !errors.Is(err, errObservedWriterGone) {
		t.Fatalf("terminal result %v", err)
	}
}

func TestFollowCaptureRejectsSessionAndUnsupportedFrames(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	path := filepath.Join(t.TempDir(), "observed.ndjson")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	who := ViewCharacter{GUID: 3, Name: "Joel", Race: 1, Class: 1, Level: 60}
	followFixtureHeader(t, file, who)
	if _, err := openFollowCapture(ctx, path, who, "other-session"); err == nil {
		t.Fatal("opened a capture from another session")
	}
	position := liveWorldPosition(ViewPose{MapID: 429})
	followFixtureAppend(t, file,
		followFixtureRow(t, 1, "server", opcode.SMSGLoginVerifyWorld, position),
		followFixtureRow(t, 2, "server", opcode.SMSGMessagechat, []byte{1}))
	if _, err := openFollowCapture(ctx, path, who, "aw-fixture"); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unscoped chat was accepted or did not fail promptly: %v", err)
	}
}

func TestFollowFiniteSourceSplineStartsAtSuccessfulDelivery(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	who := ViewCharacter{GUID: 3, Name: "Joel", Race: 1, Class: 1}
	start := ViewPose{MapID: 429, X: 5, Y: -14, Z: 17, Orientation: 2}
	path := filepath.Join(t.TempDir(), "observed.ndjson")
	source, err := observercapture.CreateLive(path, who.GUID, who.Name, "aw-fixture",
		&observercapture.SyntheticSelection{Race: who.Race, Class: who.Class})
	if err != nil {
		t.Fatal(err)
	}
	finished := false
	defer func() {
		if !finished {
			_ = source.Finish(false)
		}
	}()
	source.Server(opcode.SMSGLoginVerifyWorld, liveWorldPosition(start))
	source.Server(opcode.SMSGUpdateObject, liveSelfCreate(who, start, 0))
	feed, err := openFollowCapture(ctx, path, who, "aw-fixture")
	if err != nil {
		t.Fatal(err)
	}
	defer feed.file.Close()
	server, viewer := net.Pipe()
	defer server.Close()
	defer viewer.Close()
	done := make(chan error, 1)
	go func() { done <- feed.send(ctx, &worldWire{Conn: server}) }()
	wire := worldconn.New(viewer)
	read := func(want uint16) []byte {
		t.Helper()
		viewer.SetReadDeadline(time.Now().Add(time.Second))
		op, body, err := wire.ReadPacket()
		if err != nil || op != want {
			t.Fatalf("got %#x (%v), want %#x", op, err, want)
		}
		return body
	}
	read(opcode.SMSGLoginVerifyWorld)
	read(opcode.SMSGUpdateObject)
	read(opcode.SMSGClientControlUpdate)
	next := start
	next.X++
	raw := liveFacingSplineDuration(who.GUID, start, next, 9, 250)
	source.Server(opcode.SMSGMonsterMove, raw)
	source.ClientMovement(opcode.MSGMoveHeartbeat, gaitSample(t, who.GUID, next, 0))
	// No reader means net.Pipe cannot send the raw spline yet. Waiting
	// longer than its duration must not exhaust that duration before delivery.
	time.Sleep(2 * snapshotInterval)
	if body := read(opcode.SMSGMonsterMove); !bytes.Equal(body, raw) {
		t.Fatal("source spline changed on the wire")
	}
	viewer.SetReadDeadline(time.Now().Add(snapshotInterval / 2))
	if op, _, err := wire.ReadPacket(); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("source spline was overridden before it ran on the viewer: %#x %v", op, err)
	}
	time.Sleep(snapshotInterval)
	resumed := gaitSample(t, who.GUID, next, 0)
	source.ClientMovement(opcode.MSGMoveHeartbeat, resumed)
	if body := read(opcode.MSGMoveHeartbeat); !bytes.Equal(body, resumed) {
		t.Fatal("resumed movement did not keep its original frame")
	}
	finished = true
	if err := source.Finish(true); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, errObservedEnded) {
		t.Fatalf("wrong source terminal result %v", err)
	}
}
