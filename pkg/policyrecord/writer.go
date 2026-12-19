package policyrecord

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/klauspost/compress/zstd"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	DefaultMaxBytes     = 2 << 30
	DefaultSegmentBytes = 32 << 20
	defaultQueue        = 1024
)

// Options configures one body's recorder. The zero value of each limit uses
// its default.
type Options struct {
	Root         string // recordings root; one subdirectory per body
	MaxBytes     int64  // compressed byte budget for this body's directory
	SegmentBytes int64  // compressed bytes per segment
	Raw          bool   // also record raw policy events (needed for replay)
	Block        bool   // offline producers wait for the writer instead of dropping
	// DropOldest makes room at the budget by deleting the oldest whole
	// episodes of this body. Part of an episode is never deleted. Without
	// it, recording stops when the budget is reached.
	DropOldest bool
	// Codec compresses segments: "gzip" (the default) or "zstd". zstd looks
	// back megabytes instead of gzip's 32 KiB, so it sees that one tick's
	// observation is nearly the previous one; live recordings come out
	// several times smaller. A reader accepts either.
	Codec string
	Queue int
	Logf  func(format string, args ...any)
}

// RawEvent is one event exactly as delivered to the policy. Body is the JSON
// event body {kind, value, clock, sequence}. Observation kinds are written as
// a delta of their top-level keys against the previous one in the segment.
type RawEvent struct {
	Kind string
	Seq  uint64
	Body []byte
}

// compressor is the part of a gzip or zstd stream writer the recorder uses.
// Flush makes everything written so far readable by a reader of the file.
type compressor interface {
	io.Writer
	Flush() error
	Close() error
}

func segmentExtension(codec string) (string, error) {
	switch codec {
	case "", "gzip":
		return ".gz", nil
	case "zstd":
		return ".zst", nil
	}
	return "", fmt.Errorf("policy record codec %q: want gzip or zstd", codec)
}

type control struct {
	begin  *Header
	policy *policySource
	end    string
	done   chan struct{}
}

type policySource struct{ revision, source string }

// Recorder writes one body's episodes. Every method is safe for concurrent
// use and none waits for the disk: a full queue drops the record and a gap is
// written in its place.
type Recorder struct {
	opts    Options
	dir     string
	queue   chan any
	done    chan struct{}
	dropped atomic.Uint64
	stopped atomic.Bool
	closing sync.Once
}

var safeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// Open prepares <root>/<bodyGUID>/ and starts the writer.
func Open(opts Options, bodyGUID string) (*Recorder, error) {
	if opts.Root == "" || bodyGUID == "" || safeName.MatchString(bodyGUID) {
		return nil, errors.New("policy record needs a root directory and a body GUID")
	}
	if opts.MaxBytes <= 0 {
		opts.MaxBytes = DefaultMaxBytes
	}
	if opts.SegmentBytes <= 0 {
		opts.SegmentBytes = DefaultSegmentBytes
	}
	if _, err := segmentExtension(opts.Codec); err != nil {
		return nil, err
	}
	if opts.Queue <= 0 {
		opts.Queue = defaultQueue
	}
	if opts.Logf == nil {
		opts.Logf = func(string, ...any) {}
	}
	dir := filepath.Join(opts.Root, bodyGUID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	used, err := dirBytes(dir)
	if err != nil {
		return nil, err
	}
	r := &Recorder{opts: opts, dir: dir, queue: make(chan any, opts.Queue), done: make(chan struct{})}
	go (&writer{r: r, used: used}).run()
	return r, nil
}

func dirBytes(dir string) (int64, error) {
	var total int64
	err := filepath.Walk(dir, func(_ string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() {
			total += info.Size()
		}
		return err
	})
	return total, err
}

// Begin ends the current episode, if any, and starts a new one.
func (r *Recorder) Begin(h Header) bool { return r.Write(control{begin: &h}) }

// PolicySource stores a policy revision's source text beside the episode.
func (r *Recorder) PolicySource(revision, source string) bool {
	return r.Write(control{policy: &policySource{revision, source}})
}

// Write queues a record (a schema struct, a RawEvent or a JSON-encodable
// value). It reports false when the record was dropped.
func (r *Recorder) Write(record any) bool {
	if r.stopped.Load() {
		return false
	}
	if r.opts.Block {
		select {
		case r.queue <- record:
			return true
		case <-r.done:
			return false
		}
	}
	select {
	case r.queue <- record:
		return true
	default:
		n := uint64(1)
		if batch, ok := record.([]Combat); ok {
			n = 0
			for _, row := range batch {
				n += max(uint64(1), row.Dropped)
			}
		}
		r.dropped.Add(n)
		return false
	}
}

// Stopped reports that recording ended (budget, write error or Close).
func (r *Recorder) Stopped() bool { return r.stopped.Load() }

// Close ends the episode and waits for the writer to finish.
func (r *Recorder) Close(reason string) {
	r.closing.Do(func() {
		done := make(chan struct{})
		select {
		case r.queue <- control{end: reason, done: done}:
			select {
			case <-done:
			case <-r.done:
			}
		case <-r.done:
		case <-time.After(5 * time.Second):
		}
		r.stopped.Store(true)
	})
}

type writer struct {
	r         *Recorder
	used      int64 // compressed bytes in the body directory, including open segment
	header    *Header
	episode   string // directory
	file      *os.File
	count     *countingWriter
	gz        compressor
	buf       *bufio.Writer
	rows      uint64
	unflushed int64
	signals   map[string]uint64
	last      uint64 // last row tick written
	gap       uint64 // dropped records not yet reported
	units     map[int]SlotRecord
	spells    []SlotRecord
	prev      map[string]map[string]string
	sources   map[string]bool
}

type countingWriter struct {
	file *os.File
	n    int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.file.Write(p)
	c.n += int64(n)
	return n, err
}

func (w *writer) run() {
	defer close(w.r.done)
	flush := time.NewTicker(2 * time.Second)
	defer flush.Stop()
	for {
		select {
		case item := <-w.r.queue:
			if err := w.handle(item); err != nil {
				w.r.opts.Logf("policy record stopped: %v", err)
				w.r.stopped.Store(true)
				w.closeSegment()
				if c, ok := item.(control); ok && c.done != nil {
					close(c.done)
				}
				return
			}
			if c, ok := item.(control); ok && c.done != nil {
				close(c.done)
				return
			}
		case <-flush.C:
			if w.gz != nil {
				_ = w.buf.Flush()
				_ = w.gz.Flush()
			}
		}
	}
}

var errBudget = errors.New("policy record byte budget reached")

func (w *writer) handle(item any) error {
	// One packet burst consumes one queue entry, leaving room for decision
	// rows and visit boundaries. Emit each event separately on disk.
	if batch, ok := item.([]Combat); ok {
		for i := range batch {
			if err := w.handle(batch[i]); err != nil {
				return err
			}
		}
		return nil
	}
	if c, ok := item.(control); ok {
		switch {
		case c.begin != nil:
			w.finishEpisode("episode")
			return w.beginEpisode(*c.begin)
		case c.policy != nil:
			return w.policy(*c.policy)
		default:
			w.finishEpisode(c.end)
			return nil
		}
	}
	if w.header == nil {
		return nil // nothing is recorded outside an episode
	}
	if dropped := w.r.dropped.Swap(0); dropped != 0 {
		w.gap += dropped
	}
	if row, ok := item.(*Row); ok {
		if w.gap != 0 {
			if err := w.emit(Gap{T: "gap", FromTick: w.last, ToTick: row.Tick, Reason: "queue_full", Dropped: w.gap}); err != nil {
				return err
			}
			w.gap = 0
		}
		w.rows++
		w.last = row.Tick
	}
	switch record := item.(type) {
	case Signal:
		w.signals[record.Kind]++
	case SlotRecord:
		w.trackSlot(record)
	case RawEvent:
		if !w.r.opts.Raw {
			return nil
		}
		encoded, err := w.rawEvent(record)
		if err != nil {
			return nil // an undecodable body is skipped, never fatal
		}
		item = encoded
	}
	if err := w.emit(item); err != nil {
		return err
	}
	// At the budget no new episode starts. The open one may run on to its own
	// end within a quarter of the budget more, so episodes end whole.
	if w.used+w.count.n >= w.r.opts.MaxBytes+w.r.opts.MaxBytes/4 && !w.makeRoom() {
		w.finishEpisode("budget")
		return errBudget
	}
	if w.count.n >= w.r.opts.SegmentBytes {
		return w.roll()
	}
	return nil
}

func (w *writer) trackSlot(record SlotRecord) {
	if record.Table == "spell" {
		w.spells = append(w.spells, record)
		return
	}
	if record.Op == "release" {
		delete(w.units, record.Slot)
		return
	}
	w.units[record.Slot] = record
}

// rawEvent writes observation events as a top-level-key delta. The first one
// of each kind in a segment is complete, so a segment is readable alone.
func (w *writer) rawEvent(event RawEvent) (map[string]any, error) {
	var body map[string]json.RawMessage
	if err := json.Unmarshal(event.Body, &body); err != nil {
		return nil, err
	}
	out := map[string]any{"t": "event", "seq": fmt.Sprint(event.Seq), "kind": event.Kind, "tick": w.last}
	if clock, ok := body["clock"]; ok {
		out["clock"] = clock
	}
	if receipt, ok := body["receipt"]; ok {
		out["receipt"] = receipt
	}
	value := body["value"]
	if !strings.HasSuffix(event.Kind, "_observation") {
		out["value"] = value
		return out, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(value, &fields); err != nil {
		out["value"] = value
		return out, nil
	}
	prev, changed, same := w.prev[event.Kind], map[string]json.RawMessage{}, []string{}
	next := make(map[string]string, len(fields))
	for key, raw := range fields {
		text := string(raw)
		next[key] = text
		if old, ok := prev[key]; ok && old == text {
			same = append(same, key)
		} else {
			changed[key] = raw
		}
	}
	w.prev[event.Kind] = next
	sort.Strings(same)
	out["value"] = changed
	if len(same) != 0 {
		out["same"] = same
	}
	return out, nil
}

func (w *writer) emit(record any) error {
	encoded, err := json.Marshal(record)
	if err != nil {
		return nil // an unencodable record is skipped, never fatal
	}
	if _, err = w.buf.Write(encoded); err == nil {
		err = w.buf.WriteByte('\n')
	}
	// The compressed size is only known after a flush. Flush often enough
	// that the segment and budget limits see it.
	w.unflushed += int64(len(encoded)) + 1
	if err == nil && w.unflushed >= min(256<<10, w.r.opts.SegmentBytes) {
		w.unflushed = 0
		if err = w.buf.Flush(); err == nil {
			err = w.gz.Flush()
		}
	}
	return err
}

func (w *writer) beginEpisode(h Header) error {
	h.T, h.Format, h.SchemaVersion, h.Segment, h.Raw = "header", Format, SchemaVersion, 0, w.r.opts.Raw
	if h.Episode == "" || safeName.MatchString(h.Episode) {
		return fmt.Errorf("invalid episode id %q", h.Episode)
	}
	w.episode = filepath.Join(w.r.dir, h.Episode)
	if err := os.MkdirAll(w.episode, 0o700); err != nil {
		return err
	}
	w.header, w.rows, w.last, w.gap, w.signals = &h, 0, 0, 0, map[string]uint64{}
	w.units, w.spells, w.sources = map[int]SlotRecord{}, nil, map[string]bool{}
	return w.openSegment()
}

// makeRoom deletes the oldest finished episodes until the directory is under
// 90% of the budget. It reports false when nothing may be deleted.
func (w *writer) makeRoom() bool {
	if !w.r.opts.DropOldest {
		return false
	}
	entries, err := os.ReadDir(w.r.dir)
	if err != nil {
		return false
	}
	type old struct {
		path  string
		at    time.Time
		bytes int64
	}
	var episodes []old
	for _, entry := range entries {
		path := filepath.Join(w.r.dir, entry.Name())
		info, err := entry.Info()
		if err != nil || !entry.IsDir() || path == w.episode {
			continue
		}
		size, _ := dirBytes(path)
		episodes = append(episodes, old{path, info.ModTime(), size})
	}
	sort.Slice(episodes, func(i, j int) bool { return episodes[i].at.Before(episodes[j].at) })
	open := int64(0)
	if w.count != nil {
		open = w.count.n
	}
	for _, episode := range episodes {
		if w.used+open < w.r.opts.MaxBytes*9/10 {
			break
		}
		if os.RemoveAll(episode.path) != nil {
			return false
		}
		w.used -= episode.bytes
		w.r.opts.Logf("policy record budget: deleted oldest episode %s", filepath.Base(episode.path))
	}
	return w.used+open < w.r.opts.MaxBytes
}

func (w *writer) openSegment() error {
	if w.header.Segment == 0 && w.used >= w.r.opts.MaxBytes && !w.makeRoom() {
		w.header = nil
		return errBudget
	}
	extension, _ := segmentExtension(w.r.opts.Codec)
	name := filepath.Join(w.episode, fmt.Sprintf("seg-%06d.ndjson%s", w.header.Segment, extension))
	file, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	w.file, w.count = file, &countingWriter{file: file}
	if extension == ".zst" {
		encoder, err := zstd.NewWriter(w.count, zstd.WithEncoderConcurrency(1))
		if err != nil {
			return err
		}
		w.gz = encoder
	} else {
		w.gz = gzip.NewWriter(w.count)
	}
	w.buf = bufio.NewWriterSize(w.gz, 64<<10)
	w.prev = map[string]map[string]string{}
	if err := w.emit(w.header); err != nil {
		return err
	}
	// Restate the live slot tables so the segment stands alone.
	slots := make([]int, 0, len(w.units))
	for slot := range w.units {
		slots = append(slots, slot)
	}
	sort.Ints(slots)
	for _, slot := range slots {
		record := w.units[slot]
		record.Tick = w.last
		if w.header.Segment != 0 {
			if err := w.emit(record); err != nil {
				return err
			}
		}
	}
	if w.header.Segment != 0 {
		for _, record := range w.spells {
			if err := w.emit(record); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *writer) closeSegment() {
	if w.file == nil {
		return
	}
	_ = w.buf.Flush()
	_ = w.gz.Close()
	_ = w.file.Close()
	w.used += w.count.n
	w.file, w.gz, w.buf, w.count = nil, nil, nil, nil
}

func (w *writer) roll() error {
	w.closeSegment()
	w.header.Segment++
	return w.openSegment()
}

func (w *writer) finishEpisode(reason string) {
	if w.header == nil || w.file == nil {
		w.header = nil
		return
	}
	w.gap += w.r.dropped.Swap(0)
	if w.gap != 0 {
		_ = w.emit(Gap{T: "gap", FromTick: w.last, ToTick: w.last, Reason: "queue_full", Dropped: w.gap})
	}
	_ = w.emit(End{T: "end", Reason: reason, Rows: w.rows, Complete: reason != "budget" && w.gap == 0, Result: w.signals})
	w.closeSegment()
	w.header = nil
}

func (w *writer) policy(p policySource) error {
	if w.header == nil || w.sources[p.revision] || safeName.MatchString(p.revision) {
		return nil
	}
	w.sources[p.revision] = true
	name := "policy-" + p.revision + ".lua"
	path := filepath.Join(w.episode, name)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		if err := os.WriteFile(path, []byte(p.source), 0o600); err != nil {
			return err
		}
		w.used += int64(len(p.source))
	}
	return w.emit(map[string]any{"t": "policy", "revision": p.revision, "bytes": len(p.source), "file": name, "tick": w.last})
}
