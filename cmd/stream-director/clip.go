package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Segment is one finished piece of a stream's rolling live buffer.
type Segment struct {
	File     string
	Epoch    int
	Seconds  float64
	SeenAt   time.Time
	appended bool
}

// LedgerEntry is one line of the clip ledger. A clip has a "start" line when
// its file is created and an "end" line with its final size, so a clip that
// was cut short by a crash is still findable.
type LedgerEntry struct {
	Event     string  `json:"event"` // start, end
	ID        string  `json:"id"`
	Character string  `json:"character"`
	Start     string  `json:"start"`
	End       string  `json:"end,omitempty"`
	Trigger   string  `json:"trigger"`
	EndReason string  `json:"endReason,omitempty"`
	File      string  `json:"file"`
	Bytes     int64   `json:"bytes"`
	Seconds   float64 `json:"seconds"`
}

type Ledger struct {
	mu   sync.Mutex
	path string
}

func (l *Ledger) Append(entry LedgerEntry) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	encoded, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(l.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = file.Write(append(encoded, '\n'))
	return err
}

// CloseOrphans writes an end line for every clip a previous director left
// open, using the size its file actually reached.
func (l *Ledger) CloseOrphans(now time.Time) error {
	file, err := os.Open(l.path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	open, order := map[string]LedgerEntry{}, []string{}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	for scanner.Scan() {
		var entry LedgerEntry
		if json.Unmarshal(scanner.Bytes(), &entry) != nil {
			continue
		}
		if entry.Event == "start" {
			open[entry.ID] = entry
			order = append(order, entry.ID)
		} else {
			delete(open, entry.ID)
		}
	}
	file.Close()
	for _, id := range order {
		entry, ok := open[id]
		if !ok {
			continue
		}
		entry.Event, entry.EndReason = "end", "director_restarted"
		entry.End = now.UTC().Format(time.RFC3339)
		if info, err := os.Stat(entry.File); err == nil {
			entry.Bytes = info.Size()
			entry.End = info.ModTime().UTC().Format(time.RFC3339)
		}
		if err := l.Append(entry); err != nil {
			return err
		}
	}
	return nil
}

type clip struct {
	entry LedgerEntry
	start time.Time
	file  *os.File
	epoch int
}

// LiveBuffer watches one stream's rolling HLS directory and, while a clip is
// open, appends each finished segment to it. A clip is the init segment
// followed by media segments, which is a valid fragmented MP4 as it stands.
type LiveBuffer struct {
	Name     string
	LiveDir  string
	ClipRoot string
	Ledger   *Ledger

	mu       sync.Mutex
	segments []Segment
	known    map[string]bool
	lastNew  time.Time
	clip     *clip
	lostClip string // why the last clip ended without being asked to
	written  int64  // bytes written to clips since start
	sequence int
}

var segmentName = regexp.MustCompile(`^seg-(\d+)-\d+\.m4s$`)
var unsafeSlug = regexp.MustCompile(`[^a-z0-9]+`)

// Poll reads the playlist and takes in segments finished since the last call.
func (b *LiveBuffer) Poll(now time.Time) {
	encoded, err := os.ReadFile(filepath.Join(b.LiveDir, "index.m3u8"))
	b.mu.Lock()
	defer b.mu.Unlock()
	if err != nil {
		return
	}
	if b.known == nil {
		b.known = map[string]bool{}
	}
	duration, listed := 0.0, map[string]bool{}
	for _, line := range strings.Split(string(encoded), "\n") {
		line = strings.TrimSpace(line)
		if value, ok := strings.CutPrefix(line, "#EXTINF:"); ok {
			duration, _ = strconv.ParseFloat(strings.TrimSuffix(value, ","), 64)
			continue
		}
		match := segmentName.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		listed[line] = true
		if b.known[line] {
			continue
		}
		epoch, _ := strconv.Atoi(match[1])
		b.known[line] = true
		b.lastNew = now
		b.segments = append(b.segments, Segment{File: line, Epoch: epoch, Seconds: duration, SeenAt: now})
		b.feed(now, &b.segments[len(b.segments)-1])
	}
	// Forget what the muxer has rotated out of the playlist.
	kept := b.segments[:0]
	for _, segment := range b.segments {
		if listed[segment.File] {
			kept = append(kept, segment)
		} else {
			delete(b.known, segment.File)
		}
	}
	b.segments = kept
}

// feed appends one new segment to the open clip, or ends the clip if the live
// muxer restarted underneath it.
func (b *LiveBuffer) feed(now time.Time, segment *Segment) {
	if b.clip == nil {
		return
	}
	if segment.Epoch != b.clip.epoch {
		b.finish(now, "live_restarted")
		b.lostClip = "live_restarted"
		return
	}
	if err := b.append(segment); err != nil {
		b.finish(now, "write_failed: "+err.Error())
		b.lostClip = "write_failed"
	}
}

func (b *LiveBuffer) append(segment *Segment) error {
	source, err := os.Open(filepath.Join(b.LiveDir, segment.File))
	if err != nil {
		return err
	}
	defer source.Close()
	count, err := io.Copy(b.clip.file, source)
	b.clip.entry.Bytes += count
	b.written += count
	if err != nil {
		return err
	}
	b.clip.entry.Seconds += segment.Seconds
	segment.appended = true
	return nil
}

// Live reports whether segments are still arriving.
func (b *LiveBuffer) Live(now time.Time, gone time.Duration) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return !b.lastNew.IsZero() && now.Sub(b.lastNew) < gone
}

// BufferedSeconds is how much live video is available for pre-roll.
func (b *LiveBuffer) BufferedSeconds() float64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	total := 0.0
	for _, segment := range b.segments {
		total += segment.Seconds
	}
	return total
}

// StartClip creates a new clip file and fills it with up to preroll seconds
// from the live buffer, so the clip begins before its trigger. It never
// reuses or overwrites a file.
func (b *LiveBuffer) StartClip(now time.Time, trigger string, preroll float64) (LedgerEntry, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.clip != nil {
		return b.clip.entry, fmt.Errorf("%s is already recording", b.Name)
	}
	if len(b.segments) == 0 {
		return LedgerEntry{}, fmt.Errorf("%s has no live segments to record", b.Name)
	}
	epoch := b.segments[len(b.segments)-1].Epoch
	first, covered := len(b.segments), 0.0
	for first > 0 && b.segments[first-1].Epoch == epoch && covered < preroll {
		first--
		covered += b.segments[first].Seconds
	}
	directory := filepath.Join(b.ClipRoot, b.Name)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return LedgerEntry{}, err
	}
	began := now.Add(-seconds(covered))
	slug := strings.Trim(unsafeSlug.ReplaceAllString(strings.ToLower(trigger), "-"), "-")
	if len(slug) > 48 {
		slug = strings.Trim(slug[:48], "-")
	}
	if slug == "" {
		slug = "clip"
	}
	base := fmt.Sprintf("%s-%s-%s", began.UTC().Format("20060102T150405Z"), b.Name, slug)
	var file *os.File
	var path string
	for attempt := 1; ; attempt++ {
		path = filepath.Join(directory, base+".mp4")
		if attempt > 1 {
			path = filepath.Join(directory, fmt.Sprintf("%s-%d.mp4", base, attempt))
		}
		var err error
		if file, err = os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); err == nil {
			break
		} else if !os.IsExist(err) || attempt > 50 {
			return LedgerEntry{}, err
		}
	}
	b.sequence++
	b.clip = &clip{file: file, epoch: epoch, start: began, entry: LedgerEntry{
		Event: "start", ID: fmt.Sprintf("%s-%s-%d", began.UTC().Format("20060102T150405Z"), b.Name, b.sequence),
		Character: b.Name, Start: began.UTC().Format(time.RFC3339), Trigger: trigger, File: path}}
	b.lostClip = ""
	header, err := os.ReadFile(filepath.Join(b.LiveDir, fmt.Sprintf("init-%d.mp4", epoch)))
	if err == nil {
		var count int
		count, err = file.Write(header)
		b.clip.entry.Bytes += int64(count)
		b.written += int64(count)
	}
	for index := first; err == nil && index < len(b.segments); index++ {
		err = b.append(&b.segments[index])
	}
	if err != nil {
		b.finish(now, "write_failed: "+err.Error())
		return LedgerEntry{}, err
	}
	started := b.clip.entry
	started.Bytes, started.Seconds = 0, 0
	if err := b.Ledger.Append(started); err != nil {
		b.finish(now, "ledger_failed")
		return LedgerEntry{}, err
	}
	return b.clip.entry, nil
}

// StopClip closes the open clip and records it in the ledger.
func (b *LiveBuffer) StopClip(now time.Time, reason string) (LedgerEntry, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.clip == nil {
		return LedgerEntry{}, false
	}
	return b.finish(now, reason), true
}

func (b *LiveBuffer) finish(now time.Time, reason string) LedgerEntry {
	entry := b.clip.entry
	b.clip.file.Close()
	entry.Event, entry.EndReason = "end", reason
	entry.End = b.clip.start.Add(seconds(entry.Seconds)).UTC().Format(time.RFC3339)
	b.clip = nil
	b.Ledger.Append(entry)
	return entry
}

// Clip returns the open clip, how long it has run, and why the previous one
// ended if nobody asked it to.
func (b *LiveBuffer) Clip() (entry LedgerEntry, open bool, lost string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.clip == nil {
		return LedgerEntry{}, false, b.lostClip
	}
	return b.clip.entry, true, ""
}

func (b *LiveBuffer) Written() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.written
}
