package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeLive plays the part of the live muxer: it writes segments and a rolling
// playlist the way ffmpeg's HLS muxer does.
type fakeLive struct {
	t       *testing.T
	dir     string
	entries []string
}

func (f *fakeLive) segment(epoch, number int) {
	f.t.Helper()
	name := fmt.Sprintf("seg-%d-%06d.m4s", epoch, number)
	os.WriteFile(filepath.Join(f.dir, fmt.Sprintf("init-%d.mp4", epoch)), []byte(fmt.Sprintf("[init%d]", epoch)), 0o600)
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(fmt.Sprintf("[%d.%d]", epoch, number)), 0o600); err != nil {
		f.t.Fatal(err)
	}
	f.entries = append(f.entries, "#EXTINF:2.000000,\n"+name)
	if len(f.entries) > 6 {
		f.entries = f.entries[1:]
	}
	playlist := "#EXTM3U\n#EXT-X-MAP:URI=\"init.mp4\"\n" + strings.Join(f.entries, "\n") + "\n"
	os.WriteFile(filepath.Join(f.dir, "index.m3u8"), []byte(playlist), 0o600)
}

func ledgerLines(t *testing.T, path string) []LedgerEntry {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var entries []LedgerEntry
	for scanner := bufio.NewScanner(file); scanner.Scan(); {
		var entry LedgerEntry
		if err := json.Unmarshal(scanner.Bytes(), &entry); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, entry)
	}
	return entries
}

func TestClipStartsBeforeItsTriggerAndIsLedgered(t *testing.T) {
	root := t.TempDir()
	live := &fakeLive{t: t, dir: filepath.Join(root, "live")}
	os.MkdirAll(live.dir, 0o700)
	ledger := &Ledger{path: filepath.Join(root, "clips", "ledger.ndjson")}
	buffer := &LiveBuffer{Name: "Grukmar", LiveDir: live.dir, ClipRoot: filepath.Join(root, "clips"), Ledger: ledger}
	now := time.Date(2026, 12, 12, 22, 0, 0, 0, time.UTC)

	if _, err := buffer.StartClip(now, "duel", 4); err == nil {
		t.Fatal("a stream with no live segments cannot record")
	}
	for number := 0; number < 5; number++ {
		live.segment(1, number)
		buffer.Poll(now)
		now = now.Add(2 * time.Second)
	}
	if !buffer.Live(now, 10*time.Second) || buffer.Live(now.Add(time.Minute), 10*time.Second) {
		t.Fatal("live follows segment arrival")
	}
	entry, err := buffer.StartClip(now, "Duel, low health!", 4)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := buffer.StartClip(now, "again", 4); err == nil {
		t.Fatal("one clip at a time per stream")
	}
	// Four seconds of pre-roll is the last two segments, after the init.
	if got, _ := os.ReadFile(entry.File); string(got) != "[init1][1.3][1.4]" {
		t.Fatalf("pre-roll content %q", got)
	}
	if want := "20261212T220006Z-Grukmar-duel-low-health.mp4"; filepath.Base(entry.File) != want {
		t.Fatalf("file %s, want %s", filepath.Base(entry.File), want)
	}
	live.segment(1, 5)
	live.segment(1, 6)
	buffer.Poll(now)
	buffer.Poll(now) // A second look at the same playlist adds nothing.
	ended, ok := buffer.StopClip(now.Add(4*time.Second), "score_dropped")
	if !ok {
		t.Fatal("no clip to stop")
	}
	content, _ := os.ReadFile(entry.File)
	if string(content) != "[init1][1.3][1.4][1.5][1.6]" || ended.Bytes != int64(len(content)) || ended.Seconds != 8 {
		t.Fatalf("clip %q, ledger %+v", content, ended)
	}
	live.segment(1, 7)
	buffer.Poll(now)
	if after, _ := os.ReadFile(entry.File); !bytes.Equal(after, content) {
		t.Fatal("a stopped clip must not grow")
	}
	lines := ledgerLines(t, ledger.path)
	if len(lines) != 2 || lines[0].Event != "start" || lines[1].Event != "end" || lines[0].ID != lines[1].ID ||
		lines[1].Character != "Grukmar" || lines[1].Trigger != "Duel, low health!" || lines[1].EndReason != "score_dropped" ||
		lines[1].Start != "2026-12-12T22:00:06Z" || lines[1].End != "2026-12-12T22:00:14Z" || lines[1].File != entry.File {
		t.Fatalf("ledger %+v", lines)
	}

	// The same second and trigger again must make a new file, never overwrite.
	second, err := buffer.StartClip(now, "Duel, low health!", 4)
	if err != nil || second.File == entry.File {
		t.Fatalf("second clip %v %s", err, second.File)
	}
	if first, _ := os.ReadFile(entry.File); !bytes.Equal(first, content) {
		t.Fatal("the first clip was overwritten")
	}

	// The live muxer restarts: the open clip ends by itself rather than mixing
	// two encodings, and the next clip uses the new init segment.
	live.entries = nil
	live.segment(2, 0)
	buffer.Poll(now)
	if _, open, lost := buffer.Clip(); open || lost != "live_restarted" {
		t.Fatalf("open=%v lost=%q", open, lost)
	}
	third, err := buffer.StartClip(now, "pinned", 30)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(third.File); string(got) != "[init2][2.0]" {
		t.Fatalf("pre-roll must not reach across a muxer restart: %q", got)
	}
	if buffer.Written() == 0 {
		t.Fatal("written bytes are counted")
	}
}

func TestOrphanedClipsAreClosedInTheLedgerOnRestart(t *testing.T) {
	root := t.TempDir()
	ledger := &Ledger{path: filepath.Join(root, "ledger.ndjson")}
	file := filepath.Join(root, "orphan.mp4")
	os.WriteFile(file, make([]byte, 1234), 0o600)
	ledger.Append(LedgerEntry{Event: "start", ID: "a", Character: "A", Trigger: "pinned", File: file})
	ledger.Append(LedgerEntry{Event: "start", ID: "b", Character: "B", Trigger: "duel", File: "gone.mp4"})
	ledger.Append(LedgerEntry{Event: "end", ID: "b", Character: "B", Trigger: "duel", File: "gone.mp4", EndReason: "score_dropped"})
	if err := ledger.CloseOrphans(time.Now()); err != nil {
		t.Fatal(err)
	}
	lines := ledgerLines(t, ledger.path)
	last := lines[len(lines)-1]
	if len(lines) != 4 || last.ID != "a" || last.Event != "end" || last.EndReason != "director_restarted" || last.Bytes != 1234 {
		t.Fatalf("ledger %+v", lines)
	}
	if err := ledger.CloseOrphans(time.Now()); err != nil || len(ledgerLines(t, ledger.path)) != 4 {
		t.Fatal("closing orphans twice must add nothing")
	}
}
