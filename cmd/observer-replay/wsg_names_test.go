package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/internal/observercapture"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
)

func wsgFixture(t *testing.T) (*followCapture, string, []wsgSource) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var sources []wsgSource
	var feed followCapture
	for i, name := range []string{"Ada", "Bea", "Cal", "Dan", "Eve", "Fen", "Gil", "Hal", "Ida", "Jan"} {
		race := uint8(1)
		if i >= 5 {
			race = 2
		}
		h := followHeader{Format: observercapture.LiveFormat, Source: observercapture.LiveSource, SessionID: "session-" + name, StartedAt: time.Unix(100, 0).UTC(), Selection: &observercapture.SyntheticSelection{Race: race, Class: 1, Gender: 1}}
		h.Character.GUID, h.Character.Name = uint64(i+1), name
		raw, err := json.Marshal(h)
		if err != nil {
			t.Fatal(err)
		}
		raw = append(raw, '\n')
		sum := sha256.Sum256(raw)
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, append(raw, []byte("not a header\n")...), 0600); err != nil {
			t.Fatal(err)
		}
		sources = append(sources, wsgSource{path, hex.EncodeToString(sum[:])})
		if i == 0 {
			c := capture{GUID: h.Character.GUID, Name: name, Selection: h.Selection}
			feed.path, feed.session, feed.startedAt = path, h.SessionID, h.StartedAt
			feed.character, _ = c.selectionCharacter()
		}
	}
	manifest := filepath.Join(dir, "roster.json")
	saveRoster(t, manifest, sources)
	return &feed, manifest, sources
}

func saveRoster(t *testing.T, path string, rows []wsgSource) {
	t.Helper()
	b, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestWSGHeaderPins(t *testing.T) {
	for _, which := range []string{"ok", "session", "digest", "count", "duplicate", "private", "symlink", "no-source", "raw-name"} {
		t.Run(which, func(t *testing.T) {
			f, p, s := wsgFixture(t)
			switch which {
			case "session":
				f.session += "new"
			case "digest":
				s[3].SHA256 = s[4].SHA256
			case "count":
				s = s[:9]
			case "duplicate":
				s[6] = s[7]
			case "private":
				if err := os.Chmod(s[7].Path, 0644); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Symlink(s[7].Path, p+".link"); err != nil {
					t.Fatal(err)
				}
				s[7].Path = p + ".link"
			case "no-source":
				f.path = s[6].Path
			}
			saveRoster(t, p, s)
			if which == "raw-name" {
				b, _ := os.ReadFile(p)
				if err := os.WriteFile(p, bytes.Replace(b, []byte("{"), []byte(`{"name":"Arbitrary",`), 1), 0600); err != nil {
					t.Fatal(err)
				}
			}
			err := f.loadWSG(p)
			if (err == nil) != (which == "ok") || (f.wsg != nil) != (which == "ok") {
				t.Fatalf("load %v", err)
			}
		})
	}
}

func TestWSGNameQueryAndPositivePrecedence(t *testing.T) {
	f, path, _ := wsgFixture(t)
	if err := f.loadWSG(path); err != nil {
		t.Fatal(err)
	}
	srv, cli := net.Pipe()
	defer srv.Close()
	defer cli.Close()
	w := &worldWire{Conn: srv, followNames: &followRosterNames{self: f.character, seen: true, wsg: f.wsg}}
	w.wsgPacket(capturePacket{Opcode: opcode.SMSGNewWorld, Payload: liveWorldPosition(ViewPose{MapID: 489})}, f.startedAt)
	peer := f.wsg.roster[7].character
	request := func() error {
		_, err := handleViewerRequest(w, opcode.CMSGNameQuery, binary.LittleEndian.AppendUint64(nil, peer.GUID))
		return err
	}
	// Stock clients may query before the relay has processed the CREATE.
	if err := request(); err != nil {
		t.Fatal(err)
	}
	unit := liveSceneUnit{character: peer, player: true, scale: 1}
	if got := w.observeFollowPlayers(opcode.SMSGUpdateObject, unit.create(0)); len(got) != 1 || got[0] != peer.GUID {
		t.Fatalf("missing pending query: %v", got)
	}
	viewer := worldconn.New(cli)
	for _, name := range []string{peer.Name, "Recorded"} {
		want := peer
		want.Name = name
		if name != peer.Name {
			w.rememberFollowName(viewerNameResponse(want))
		}
		done := make(chan error, 1)
		go func() { done <- request() }()
		_ = cli.SetReadDeadline(time.Now().Add(time.Second))
		op, reply, err := viewer.ReadPacket()
		if err != nil || op != opcode.SMSGNameQueryResponse || !bytes.Equal(reply, viewerNameResponse(want)) {
			t.Fatalf("wrong local response %x: %v", reply, err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

func TestWSGNeedsCurrentMatchingPlayer(t *testing.T) {
	for _, which := range []string{"ok", "wrong-map", "before-header", "unknown", "race", "class", "gender", "creature", "destroy", "range", "transfer", "new-visit", "malformed", "contradiction"} {
		t.Run(which, func(t *testing.T) {
			f, path, _ := wsgFixture(t)
			if err := f.loadWSG(path); err != nil {
				t.Fatal(err)
			}
			w := &worldWire{followNames: &followRosterNames{self: f.character, wsg: f.wsg}}
			peer := f.wsg.roster[7].character
			tm := f.startedAt
			zone := uint32(489)
			u := liveSceneUnit{character: peer, player: true, scale: 1}
			switch which {
			case "wrong-map":
				zone = 429
			case "before-header":
				tm = tm.Add(-time.Second)
			case "unknown":
				u.character.GUID = 111
			case "race":
				u.character.Race = 5
			case "class":
				u.character.Class = 4
			case "gender":
				u.character.Gender = 0
			case "creature":
				u.player = false
			}
			arrival := capturePacket{Opcode: opcode.SMSGNewWorld, Payload: liveWorldPosition(ViewPose{MapID: zone})}
			w.wsgPacket(arrival, tm)
			w.observeFollowPlayers(opcode.SMSGUpdateObject, u.create(0))
			switch which {
			case "destroy":
				w.wsgPacket(capturePacket{Opcode: opcode.SMSGDestroyObject, Payload: binary.LittleEndian.AppendUint64(nil, 7)}, tm)
			case "range":
				w.observeFollowPlayers(opcode.SMSGUpdateObject, append([]byte{1, 0, 0, 0, 4, 1, 0, 0, 0}, packedGUID(7)...))
			case "transfer":
				w.wsgPacket(capturePacket{Opcode: opcode.SMSGTransferPending}, tm)
			case "new-visit":
				w.wsgPacket(arrival, tm)
			case "malformed":
				w.observeFollowPlayers(opcode.SMSGCompressedUpdateObject, []byte{0})
			case "contradiction":
				u.character.Race = 5
				w.observeFollowPlayers(opcode.SMSGUpdateObject, u.values())
			}
			if c, ok := f.wsg.player(u.character.GUID); ok != (which == "ok") || ok && c != peer {
				t.Fatal("unexpected visibility")
			}
		})
	}
}

// Reading just the header leaves the relay blocked writing the packet body.
// A concurrent local lookup must already see the withdrawal, never a new
// CREATE until the complete update has been delivered.
func TestWSGWithdrawsBeforeSendingAnObjectUpdate(t *testing.T) {
	for _, reason := range []string{"range", "contradiction", "malformed", "wrong-kind", "replacement"} {
		t.Run(reason, func(t *testing.T) {
			f, path, _ := wsgFixture(t)
			if err := f.loadWSG(path); err != nil {
				t.Fatal(err)
			}
			l, r := net.Pipe()
			defer l.Close()
			defer r.Close()
			w := &worldWire{Conn: l, followNames: &followRosterNames{self: f.character, wsg: f.wsg}}
			w.wsgPacket(capturePacket{Opcode: opcode.SMSGNewWorld, Payload: liveWorldPosition(ViewPose{MapID: 489})}, f.startedAt)
			u := liveSceneUnit{character: f.wsg.roster[7].character, player: true, scale: 1}
			w.observeFollowPlayers(opcode.SMSGUpdateObject, u.create(0))
			if _, ok := f.wsg.player(7); !ok {
				t.Fatal("missing initial proof")
			}
			body := u.create(0)
			switch reason {
			case "range":
				body = append([]byte{1, 0, 0, 0, 4, 1, 0, 0, 0}, packedGUID(7)...)
			case "contradiction":
				u.character.Race = 6
				body = u.values()
			case "wrong-kind":
				u.player = false
				body = u.create(0)
			case "malformed":
				body = []byte{0}
			}
			done := make(chan error, 1)
			go func() { done <- w.writeCapturedFrame(context.Background(), opcode.SMSGUpdateObject, body) }()
			_ = r.SetReadDeadline(time.Now().Add(2 * time.Second))
			if _, err := io.ReadFull(r, make([]byte, 4)); err != nil {
				t.Fatal(err)
			}
			w.namesMu.RLock()
			_, visible := f.wsg.player(7)
			w.namesMu.RUnlock()
			if _, err := io.ReadFull(r, make([]byte, len(body))); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if visible {
				t.Fatal("prior visibility during blocked withdrawal")
			}
			if _, ok := f.wsg.player(7); ok != (reason == "replacement") {
				t.Fatal("incorrect proof at completion")
			}
		})
	}
}

func (w *worldWire) observeFollowPlayers(op uint16, body []byte) []uint64 {
	return w.afterFollowPlayers(w.beforeFollowPlayers(op, body))
}

// Stock can ask during catch-up, before a particular player's pinned
// session began, then retain "Unknown" across transfers without asking again.
// Inspect the actual wire after the CREATE, without issuing a new query.
func TestWSGFirstVisibleOpponentPerVisit(t *testing.T) {
	for _, kind := range []string{"late", "no-query", "pending", "pending-twice", "already-recorded", "same-side", "wrong-identity", "withdrawn", "not-wsg"} {
		t.Run(kind, func(t *testing.T) {
			f, path, _ := wsgFixture(t)
			if err := f.loadWSG(path); err != nil {
				t.Fatal(err)
			}
			l, r := net.Pipe()
			defer l.Close()
			defer r.Close()
			w := &worldWire{Conn: l, followNames: &followRosterNames{self: f.character, wsg: f.wsg}}
			cli := worldconn.New(r)
			id := uint64(7)
			if kind == "same-side" {
				id = 2
			}
			peer := f.wsg.roster[id].character
			u := liveSceneUnit{character: peer, player: true, scale: 1}
			if kind == "wrong-identity" {
				u.character.Class = 3
			}
			query := binary.LittleEndian.AppendUint64(nil, id)
			arrival := capturePacket{Opcode: opcode.SMSGNewWorld, Payload: liveWorldPosition(ViewPose{MapID: 489})}
			if kind == "not-wsg" {
				arrival.Payload = liveWorldPosition(ViewPose{MapID: 429})
			}
			if kind == "late" {
				w.wsgPacket(arrival, f.startedAt.Add(-time.Second))
				if err := w.followNameQuery(query); err != nil {
					t.Fatal(err)
				}
				if got := w.observeFollowPlayers(opcode.SMSGUpdateObject, u.create(0)); len(got) != 0 {
					t.Fatal("admitted prior session")
				}
			}
			w.wsgPacket(arrival, f.startedAt)
			if kind == "already-recorded" {
				recorded := peer
				recorded.Name = "Recorded"
				w.rememberFollowName(viewerNameResponse(recorded))
			}
			if kind == "pending" || kind == "pending-twice" {
				if err := w.followNameQuery(query); err != nil {
					t.Fatal(err)
				}
			}
			body := u.create(0)
			if kind == "pending-twice" {
				body = append(body, u.create(0)[4:]...)
				binary.LittleEndian.PutUint32(body, 2)
			}
			if kind == "withdrawn" {
				binary.LittleEndian.PutUint32(body, 2)
				body = append(body, 4, 1, 0, 0, 0)
				body = append(body, packedGUID(id)...)
			}
			send := func(want bool) {
				t.Helper()
				done := make(chan error, 1)
				go func() { done <- w.writeCapturedFrame(context.Background(), opcode.SMSGUpdateObject, body) }()
				_ = r.SetReadDeadline(time.Now().Add(time.Second))
				op, got, err := cli.ReadPacket()
				if err != nil || op != opcode.SMSGUpdateObject || !bytes.Equal(got, body) {
					t.Fatal("lost original CREATE", err)
				}
				if want {
					op, got, err = cli.ReadPacket()
					if err != nil || op != opcode.SMSGNameQueryResponse || !bytes.Equal(got, viewerNameResponse(peer)) {
						t.Fatal("missing verified opposing name after CREATE", err)
					}
				}
				select {
				case err := <-done:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(time.Second):
					t.Fatal("unexpected extra response")
				}
			}
			want := kind == "late" || kind == "no-query" || kind == "pending" || kind == "pending-twice"
			send(want)
			send(false)
			w.wsgPacket(capturePacket{Opcode: opcode.SMSGTransferPending}, f.startedAt)
			send(false)
			w.wsgPacket(arrival, f.startedAt.Add(time.Minute))
			send(want)
		})
	}
}
