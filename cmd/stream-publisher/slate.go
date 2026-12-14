package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"time"
)

// A slate is a short pre-encoded loop the publisher sends in place of a
// view that may not be shown: one initialization segment and a few media
// segments, each starting on a keyframe. It is copied, never encoded here,
// so the asset can be swapped for another of the same shape.
//
//	slate/slate.json    {"schemaVersion":1,"segments":[{"file":"slate-000.m4s","durationMs":2000}]}
//	slate/init.mp4
//	slate/slate-000.m4s
type Slate struct {
	Init     committedObject
	initData []byte
	Params   VideoParams
	codec    string
	Segments []slateSegment
}

type slateSegment struct {
	object committedObject
	data   []byte
}

const (
	maxSlateSegments = 30
	maxSlateBytes    = 16 << 20
)

var slateFile = regexp.MustCompile(`^slate-\d{3}\.m4s$`)

// LoadSlate reads and checks a slate directory with the same rules as live
// media: no links, one video track, whole keyframe-led fragments.
func LoadSlate(directory string) (*Slate, error) {
	encoded, _, err := readRegular(filepath.Join(directory, "slate.json"), 16<<10)
	if err != nil {
		return nil, fmt.Errorf("slate: %w", err)
	}
	var manifest struct {
		SchemaVersion int `json:"schemaVersion"`
		Segments      []struct {
			File       string `json:"file"`
			DurationMs int    `json:"durationMs"`
		} `json:"segments"`
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&manifest); err != nil {
		return nil, fmt.Errorf("slate: %w", err)
	}
	if manifest.SchemaVersion != 1 || len(manifest.Segments) == 0 || len(manifest.Segments) > maxSlateSegments {
		return nil, fmt.Errorf("slate: schemaVersion 1 and 1 to %d segments are required", maxSlateSegments)
	}
	slate := &Slate{}
	if slate.initData, _, err = readRegular(filepath.Join(directory, "init.mp4"), maxInitBytes); err != nil {
		return nil, fmt.Errorf("slate: init.mp4: %w", err)
	}
	tracks, err := InspectInit(slate.initData)
	if err != nil {
		return nil, fmt.Errorf("slate: %w", err)
	}
	if tracks.Audio != 0 {
		return nil, errors.New("slate: a slate must not carry sound")
	}
	if slate.Params, slate.codec, err = readVideoParams(slate.initData); err != nil {
		return nil, fmt.Errorf("slate: %w", err)
	}
	name, digest := objectName(slate.initData, ".mp4")
	slate.Init = committedObject{Name: name, SHA256: digest, Bytes: len(slate.initData)}
	total := 0
	for _, entry := range manifest.Segments {
		if !slateFile.MatchString(entry.File) || entry.DurationMs < 200 || entry.DurationMs > int(maxSegmentSecs*1000) {
			return nil, fmt.Errorf("slate: segment %q needs a slate-NNN.m4s name and a duration of 0.2 to 10 seconds", entry.File)
		}
		data, _, err := readRegular(filepath.Join(directory, entry.File), maxSegmentBytes)
		if err != nil {
			return nil, fmt.Errorf("slate: %s: %w", entry.File, err)
		}
		if err := InspectSegment(data, tracks); err != nil {
			return nil, fmt.Errorf("slate: %s: %w", entry.File, err)
		}
		if total += len(data); total > maxSlateBytes {
			return nil, errors.New("slate: larger than 16 MiB")
		}
		name, digest := objectName(data, ".m4s")
		slate.Segments = append(slate.Segments, slateSegment{data: data,
			object: committedObject{Name: name, SHA256: digest, Bytes: len(data), DurationMs: entry.DurationMs}})
	}
	return slate, nil
}

// SlateManifest is the exact identity of a slate, for the relay operator to
// approve: `stream-publisher slate-manifest --slate DIR` prints it.
type SlateManifest struct {
	SchemaVersion  int               `json:"schemaVersion"`
	Codec          string            `json:"codec"`
	Width          int               `json:"width"`
	Height         int               `json:"height"`
	Audio          bool              `json:"audio"`
	LoopDurationMs int               `json:"loopDurationMs"`
	Init           committedObject   `json:"init"`
	Segments       []committedObject `json:"segments"`
}

func (s *Slate) Manifest() SlateManifest {
	out := SlateManifest{SchemaVersion: 1, Codec: s.codec, Width: s.Params.Width, Height: s.Params.Height, Init: s.Init}
	for _, segment := range s.Segments {
		out.Segments = append(out.Segments, segment.object)
		out.LoopDurationMs += segment.object.DurationMs
	}
	return out
}

// codecString is the RFC 6381 name of an AVC sample entry, such as
// avc1.640028, or the bare sample entry type for any other codec.
func codecString(entry box) string {
	if len(entry.payload) > 78 {
		if inner, err := boxes(entry.payload[78:]); err == nil {
			for _, child := range inner {
				if child.kind == "avcC" && len(child.payload) >= 4 {
					return fmt.Sprintf("%s.%02x%02x%02x", entry.kind, child.payload[1], child.payload[2], child.payload[3])
				}
			}
		}
	}
	return entry.kind
}

// VideoParams is what a slate must share with the view it stands in for.
type VideoParams struct {
	Codec         string
	Width, Height int
}

func (v VideoParams) String() string { return fmt.Sprintf("%s %dx%d", v.Codec, v.Width, v.Height) }

// ReadVideoParams reads the sample entry of an initialization segment
// that InspectInit has accepted.
func ReadVideoParams(data []byte) (VideoParams, error) {
	params, _, err := readVideoParams(data)
	return params, err
}

func readVideoParams(data []byte) (VideoParams, string, error) {
	top, err := boxes(data)
	if err != nil {
		return VideoParams{}, "", err
	}
	var movie box
	for _, entry := range top {
		if entry.kind == "moov" {
			movie = entry
		}
	}
	tracks, err := children(movie, "trak")
	if err != nil {
		return VideoParams{}, "", err
	}
	var at box
	for _, track := range tracks {
		media, err := only(track, "mdia")
		if err != nil {
			return VideoParams{}, "", fmt.Errorf("init: %w", err)
		}
		if handler, err := only(media, "hdlr"); err == nil && len(handler.payload) >= 12 && string(handler.payload[8:12]) == "vide" {
			at = media
		}
	}
	for _, kind := range []string{"minf", "stbl", "stsd"} {
		if at, err = only(at, kind); err != nil {
			return VideoParams{}, "", fmt.Errorf("init: %w", err)
		}
	}
	if len(at.payload) < 8 {
		return VideoParams{}, "", errors.New("init: short stsd")
	}
	entries, err := boxes(at.payload[8:])
	if err != nil || len(entries) != 1 || len(entries[0].payload) < 28 {
		return VideoParams{}, "", errors.New("init: exactly one video sample entry is required")
	}
	body := entries[0].payload
	return VideoParams{Codec: entries[0].kind, Width: int(binary.BigEndian.Uint16(body[24:])),
		Height: int(binary.BigEndian.Uint16(body[26:]))}, codecString(entries[0]), nil
}

// liveParams reads the video parameters of a view's own buffer when it has
// one. Nothing read here is sent.
func liveParams(directory string) (VideoParams, bool) {
	encoded, _, err := readRegular(filepath.Join(directory, "index.m3u8"), maxPlaylistBytes)
	if err != nil {
		return VideoParams{}, false
	}
	list, err := ParsePlaylist(encoded)
	if err != nil {
		return VideoParams{}, false
	}
	data, err := readObject(directory, list.Init, maxInitBytes)
	if err != nil {
		return VideoParams{}, false
	}
	params, err := ReadVideoParams(data)
	return params, err == nil
}

// slateStep sends the next slate segment for a view that is not being
// published, paced by the slate's own durations. Each slate segment is
// committed as a discontinuity, because every loop restarts its timeline.
// Slate bytes are uploaded once per view and generation and referenced
// again by later commits. A failure is retried at the next step; a slate
// never drops, queues or delays anything.
func (p *Publisher) slateStep(ctx context.Context, current *session, view *viewState, directory string) {
	slate, now := p.cfg.Slate, p.cfg.Now()
	view.mu.Lock()
	holding := view.state != statePublishing
	if !holding {
		view.slateNext = time.Time{}
	}
	due := holding && !now.Before(view.slateNext)
	view.mu.Unlock()
	if slate == nil || !due {
		return
	}
	if params, known := liveParams(directory); known && params != slate.Params {
		if !view.slateMismatch {
			p.cfg.Log("view %s: the slate is %s but the view is %s; no slate is sent", view.view.ID, slate.Params, params)
		}
		view.slateMismatch = true
		return
	}
	view.slateMismatch = false
	segment := slate.Segments[view.slateIndex%len(slate.Segments)]
	base := "/views/" + view.view.ID
	upload := func(object committedObject, kind string, data []byte) error {
		if view.slateSent[object.Name] {
			return nil
		}
		if err := p.put(ctx, current, base+"/objects/"+object.Name, kind, data, object.SHA256); err != nil {
			return err
		}
		if view.slateSent == nil {
			view.slateSent = map[string]bool{}
		}
		view.slateSent[object.Name] = true
		return nil
	}
	err := upload(slate.Init, "video/mp4", slate.initData)
	if err == nil {
		err = upload(segment.object, "video/iso.segment", segment.data)
	}
	if err != nil {
		if terminal(err) {
			p.revoke(current, err)
		} else if !errors.Is(err, errSessionEnded) {
			p.cfg.Log("view %s slate: %v", view.view.ID, err)
		}
		return
	}
	// A slate batch holds slate objects only and says so, so the relay can
	// check it against the approved slate and never count it as gameplay.
	accepted := p.commit(ctx, current, view, commitRequest{SchemaVersion: 1, Batch: view.allocated + 1, Discontinuity: true,
		Slate: true, Init: slate.Init, Segments: []committedObject{segment.object}}, func() {
		view.slate, view.gap = true, true
		view.slateIndex++
		if view.slateNext.IsZero() || now.Sub(view.slateNext) > time.Second {
			view.slateNext = now // starting, or behind: never send a burst to catch up
		}
		view.slateNext = view.slateNext.Add(time.Duration(segment.object.DurationMs) * time.Millisecond)
	})
	if !accepted {
		view.mu.Lock()
		if view.pending == nil { // refused outright: do not ask again every loop
			view.slateNext = now.Add(p.cfg.Rejoin)
		}
		view.mu.Unlock()
	}
}
