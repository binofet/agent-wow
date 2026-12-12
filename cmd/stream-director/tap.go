package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// A recorder started with --spool-dir encodes once and appends to two growing
// Matroska files: H.264 video stamped with time since its origin, and PCM
// audio stamped with wall-clock time. The tap follows both, remuxes them into
// a short rolling HLS buffer of fragmented MP4 (the live view) and frees the
// part of each spool file it has already consumed. Nothing here re-encodes
// video, and nothing reaches the disk unless a clip is being written.

var clusterID = []byte{0x1F, 0x43, 0xB6, 0x75}

const (
	spoolHeadKeep  = 1 << 20  // the Matroska header stays readable for a restarted tap
	spoolLag       = 64 << 20 // the recorder decodes its own first frames for a framing check
	spoolPunchStep = 8 << 20
	resumeWindow   = 4 << 20 // a restarted tap resumes this close to the live edge

	fallocKeepSize  = 0x01 // FALLOC_FL_KEEP_SIZE
	fallocPunchHole = 0x02 // FALLOC_FL_PUNCH_HOLE
)

// Origin is the recorder's origin.json for one spool.
type Origin struct {
	Video              string  `json:"video"`
	Audio              *string `json:"audio"`
	OriginWallBeforeUs int64   `json:"originWallBeforeUs"`
	OriginWallAfterUs  int64   `json:"originWallAfterUs"`
	LauncherPid        int     `json:"launcherPid"`
}

// newestSpool returns the most recent spool directory under root that a
// recorder has published an origin for.
func newestSpool(root string) (string, *Origin, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", nil, err
	}
	type candidate struct {
		dir      string
		modified time.Time
	}
	var found []candidate
	for _, entry := range entries {
		dir := filepath.Join(root, entry.Name())
		if info, err := os.Stat(filepath.Join(dir, "origin.json")); err == nil {
			found = append(found, candidate{dir, info.ModTime()})
		}
	}
	if len(found) == 0 {
		return "", nil, os.ErrNotExist
	}
	sort.Slice(found, func(i, j int) bool { return found[i].modified.After(found[j].modified) })
	encoded, err := os.ReadFile(filepath.Join(found[0].dir, "origin.json"))
	if err != nil {
		return "", nil, err
	}
	var origin Origin
	if err := json.Unmarshal(encoded, &origin); err != nil {
		return "", nil, err
	}
	if origin.Video == "" || origin.OriginWallAfterUs < origin.OriginWallBeforeUs {
		return "", nil, fmt.Errorf("%s: incomplete origin", found[0].dir)
	}
	return found[0].dir, &origin, nil
}

// matroskaResume finds where to start feeding a demuxer: the header length
// (everything before the first cluster) and the offset of a cluster near the
// live edge. For a young file both are the first cluster.
func matroskaResume(file *os.File) (header, resume int64, err error) {
	info, err := file.Stat()
	if err != nil {
		return 0, 0, err
	}
	head := make([]byte, min(info.Size(), spoolHeadKeep))
	if _, err := file.ReadAt(head, 0); err != nil && err != io.EOF {
		return 0, 0, err
	}
	first := bytes.Index(head, clusterID)
	if first < 0 {
		return 0, 0, errNoCluster
	}
	header, resume = int64(first), int64(first)
	if info.Size() > resumeWindow+spoolHeadKeep {
		start := info.Size() - resumeWindow
		window := make([]byte, resumeWindow)
		count, err := file.ReadAt(window, start)
		if err != nil && err != io.EOF {
			return 0, 0, err
		}
		// The last complete cluster start: the final hit may still be growing,
		// which is fine, the reader simply waits for the rest of it.
		if hit := bytes.Index(window[:count], clusterID); hit >= 0 {
			resume = start + int64(hit)
		}
	}
	return header, resume, nil
}

var errNoCluster = errors.New("no Matroska cluster yet")

// follow copies header bytes and then the growing file from resume into the
// demuxer, freeing consumed spool behind a lag. It returns when the context
// ends, the writer closes, or the spool file is replaced.
func follow(ctx context.Context, file *os.File, header, resume int64, out io.WriteCloser, grown func()) error {
	defer out.Close()
	if _, err := io.Copy(out, io.NewSectionReader(file, 0, header)); err != nil {
		return err
	}
	buffer := make([]byte, 256<<10)
	position, punched := resume, int64(spoolHeadKeep)
	for {
		count, err := file.ReadAt(buffer, position)
		if count > 0 {
			if _, err := out.Write(buffer[:count]); err != nil {
				return err
			}
			position += int64(count)
			grown()
			if target := position - spoolLag; target-punched >= spoolPunchStep {
				// Freed ranges read back as zeros; the recorder only appends.
				if syscall.Fallocate(int(file.Fd()), fallocPunchHole|fallocKeepSize, punched, target-punched) == nil {
					punched = target
				}
			}
			continue
		}
		if err != nil && err != io.EOF {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(40 * time.Millisecond):
		}
	}
}

// Tap runs one stream's live view for as long as its context lives, across
// recorder restarts and muxer failures.
type Tap struct {
	Name      string
	SpoolRoot string // holds one directory per recorder run
	LiveDir   string // rolling HLS buffer, normally on tmpfs
	FFmpeg    string
	LibPath   string

	mu      sync.Mutex
	state   string
	detail  string
	spool   string
	epoch   int // increases each time the muxer restarts; segments of one epoch share an init
	hasAud  bool
	started time.Time
}

type TapStatus struct {
	State  string `json:"state"` // waiting, live, restarting
	Detail string `json:"detail,omitempty"`
	Spool  string `json:"spool,omitempty"`
	Audio  bool   `json:"audio"`
	Epoch  int    `json:"epoch"`
}

func (t *Tap) Status() TapStatus {
	t.mu.Lock()
	defer t.mu.Unlock()
	return TapStatus{State: t.state, Detail: t.detail, Spool: t.spool, Audio: t.hasAud, Epoch: t.epoch}
}

func (t *Tap) set(state, detail string) {
	t.mu.Lock()
	t.state, t.detail = state, detail
	t.mu.Unlock()
}

func (t *Tap) Run(ctx context.Context) {
	t.set("waiting", "no recorder spool yet")
	for ctx.Err() == nil {
		err := t.runOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		detail := "no recorder spool yet"
		if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, errNoCluster) {
			detail = err.Error()
		}
		t.set("waiting", detail)
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
	}
}

func (t *Tap) runOnce(parent context.Context) error {
	spool, origin, err := newestSpool(t.SpoolRoot)
	if err != nil {
		return err
	}
	video, err := os.OpenFile(origin.Video, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer video.Close()
	videoHeader, videoResume, err := matroskaResume(video)
	if err != nil {
		return err
	}
	var audio *os.File
	var audioHeader, audioResume int64
	if origin.Audio != nil {
		if audio, err = os.OpenFile(*origin.Audio, os.O_RDWR, 0); err != nil {
			return err
		}
		defer audio.Close()
		if audioHeader, audioResume, err = matroskaResume(audio); err != nil {
			return err
		}
	}

	// A new muxer run gets a new directory: its init segment may differ, and a
	// clip must never mix segments from two runs.
	t.mu.Lock()
	t.epoch++
	epoch := t.epoch
	t.spool, t.hasAud = spool, audio != nil
	t.mu.Unlock()
	if err := os.MkdirAll(t.LiveDir, 0o700); err != nil {
		return err
	}
	if stale, _ := filepath.Glob(filepath.Join(t.LiveDir, "*")); len(stale) > 0 {
		for _, path := range stale {
			os.Remove(path)
		}
	}

	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	args := []string{"-hide_banner", "-loglevel", "warning", "-nostdin", "-copyts", "-f", "matroska", "-i", "pipe:0"}
	if audio != nil {
		// Video counts from its origin; audio is wall-clock. The recorder
		// bracketed the origin with wall-clock samples, so their midpoint
		// puts audio on the video timeline.
		wall := (origin.OriginWallBeforeUs + origin.OriginWallAfterUs) / 2
		args = append(args, "-itsoffset", fmt.Sprintf("-%d.%06d", wall/1_000_000, wall%1_000_000),
			"-f", "matroska", "-i", "pipe:3", "-map", "0:v:0", "-map", "1:a:0",
			"-c:v", "copy", "-c:a", "aac", "-b:a", "128k")
	} else {
		args = append(args, "-map", "0:v:0", "-c:v", "copy")
	}
	args = append(args, "-f", "hls", "-hls_time", "2", "-hls_list_size", "45",
		"-hls_segment_type", "fmp4", "-hls_flags", "delete_segments+temp_file+independent_segments",
		"-hls_delete_threshold", "5", "-hls_fmp4_init_filename", fmt.Sprintf("init-%d.mp4", epoch),
		"-hls_segment_filename", filepath.Join(t.LiveDir, fmt.Sprintf("seg-%d-%%06d.m4s", epoch)),
		filepath.Join(t.LiveDir, "index.m3u8"))
	command := exec.CommandContext(ctx, t.FFmpeg, args...)
	// If the director dies the muxer sees its inputs close and exits by itself.
	if t.LibPath != "" {
		command.Env = append(os.Environ(), "LD_LIBRARY_PATH="+t.LibPath)
	}
	var stderr tail
	command.Stderr = &stderr
	videoIn, err := command.StdinPipe()
	if err != nil {
		return err
	}
	var audioIn *os.File
	if audio != nil {
		reader, writer, err := os.Pipe()
		if err != nil {
			return err
		}
		command.ExtraFiles = []*os.File{reader}
		audioIn = writer
		defer reader.Close()
	}
	if err := command.Start(); err != nil {
		return err
	}
	t.set("live", "")

	var last sync.Map // "video" -> time of last growth
	last.Store("video", time.Now())
	failed := make(chan error, 3)
	go func() {
		failed <- follow(ctx, video, videoHeader, videoResume, videoIn, func() { last.Store("video", time.Now()) })
	}()
	if audio != nil {
		go func() { failed <- follow(ctx, audio, audioHeader, audioResume, audioIn, func() {}) }()
	}
	go func() { failed <- command.Wait() }()

	watch := time.NewTicker(2 * time.Second)
	defer watch.Stop()
	for {
		select {
		case err := <-failed:
			cancel()
			if text := stderr.String(); text != "" {
				return fmt.Errorf("live muxer stopped: %v: %s", err, text)
			}
			return fmt.Errorf("live muxer stopped: %v", err)
		case <-watch.C:
			// A newer recorder run replaces this one; a recorder that stopped
			// growing is reported but kept, it may only be paused.
			if newer, _, err := newestSpool(t.SpoolRoot); err == nil && newer != spool {
				return fmt.Errorf("recorder restarted")
			}
			if _, err := os.Stat(origin.Video); err != nil {
				return fmt.Errorf("recorder spool removed")
			}
			grew, _ := last.Load("video")
			if idle := time.Since(grew.(time.Time)); idle > 10*time.Second {
				t.set("live", fmt.Sprintf("recorder silent for %s", idle.Round(time.Second)))
			} else {
				t.set("live", "")
			}
		}
	}
}

// tail keeps the end of a child's stderr for an error message.
type tail struct {
	mu   sync.Mutex
	data []byte
}

func (t *tail) Write(data []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.data = append(t.data, data...)
	if len(t.data) > 2048 {
		t.data = t.data[len(t.data)-2048:]
	}
	return len(data), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.data))
}
