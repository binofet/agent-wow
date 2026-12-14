package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const (
	maxPlaylistBytes = 64 << 10
	maxInitBytes     = 1 << 20
	maxSegmentBytes  = 16 << 20
	maxSegmentSecs   = 10.0
)

// Playlist is the part of the director's rolling playlist the publisher
// accepts: one initialization segment and media segments of the same epoch.
type Playlist struct {
	Epoch    int
	Init     string
	Segments []Segment
}

type Segment struct {
	Name     string
	Sequence int64 // the number in the director's file name
	Duration float64
}

var (
	initPattern    = regexp.MustCompile(`^init-(\d{1,9})\.mp4$`)
	segmentPattern = regexp.MustCompile(`^seg-(\d{1,9})-(\d{6,12})\.m4s$`)
	mapPattern     = regexp.MustCompile(`^#EXT-X-MAP:URI="([^"]*)"$`)
	plainTags      = regexp.MustCompile(`^#(EXTM3U|EXT-X-VERSION:\d+|EXT-X-TARGETDURATION:\d+|EXT-X-MEDIA-SEQUENCE:\d+|EXT-X-INDEPENDENT-SEGMENTS)$`)
)

// ParsePlaylist accepts only the tags the director's muxer writes and only
// file names of the director's two shapes. Key, byte-range, discontinuity
// and every unknown tag, any path separator, URL or foreign epoch is an error.
func ParsePlaylist(data []byte) (Playlist, error) {
	var list Playlist
	list.Epoch = -1
	duration := -1.0
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	if len(lines) == 0 || lines[0] != "#EXTM3U" {
		return list, errors.New("playlist: missing #EXTM3U")
	}
	for _, line := range lines {
		switch {
		case line == "":
		case plainTags.MatchString(line):
		case strings.HasPrefix(line, "#EXT-X-MAP:"):
			match := mapPattern.FindStringSubmatch(line)
			if match == nil || list.Init != "" {
				return list, errors.New("playlist: unsupported or repeated EXT-X-MAP")
			}
			name := initPattern.FindStringSubmatch(match[1])
			if name == nil {
				return list, fmt.Errorf("playlist: initialization name %q is not allowed", match[1])
			}
			list.Init = match[1]
			list.Epoch, _ = strconv.Atoi(name[1])
		case strings.HasPrefix(line, "#EXTINF:"):
			value, _, _ := strings.Cut(strings.TrimPrefix(line, "#EXTINF:"), ",")
			seconds, err := strconv.ParseFloat(value, 64)
			if err != nil || !(seconds > 0) || seconds > maxSegmentSecs || duration >= 0 {
				return list, fmt.Errorf("playlist: bad EXTINF %q", line)
			}
			duration = seconds
		case strings.HasPrefix(line, "#"):
			return list, fmt.Errorf("playlist: tag %q is not allowed", strings.SplitN(line, ":", 2)[0])
		default:
			match := segmentPattern.FindStringSubmatch(line)
			if match == nil {
				return list, fmt.Errorf("playlist: segment name %q is not allowed", line)
			}
			epoch, _ := strconv.Atoi(match[1])
			sequence, _ := strconv.ParseInt(match[2], 10, 64)
			if list.Init == "" || epoch != list.Epoch || duration < 0 {
				return list, fmt.Errorf("playlist: segment %s has no duration or belongs to another epoch", line)
			}
			if n := len(list.Segments); n > 0 && sequence != list.Segments[n-1].Sequence+1 {
				return list, fmt.Errorf("playlist: segment %s is out of sequence", line)
			}
			list.Segments = append(list.Segments, Segment{Name: line, Sequence: sequence, Duration: duration})
			duration = -1
		}
	}
	if list.Init == "" || duration >= 0 {
		return list, errors.New("playlist: incomplete")
	}
	return list, nil
}

// readObject reads one allowlisted object of a live directory. The name
// has already matched one of the two patterns, so it has no separator.
func readObject(directory, name string, limit int64) ([]byte, error) {
	if name != filepath.Base(name) || !(initPattern.MatchString(name) || segmentPattern.MatchString(name)) {
		return nil, fmt.Errorf("%q is not an allowed object name", name)
	}
	data, _, err := readRegular(filepath.Join(directory, name), limit)
	return data, err
}

type box struct {
	kind    string
	payload []byte
}

// boxes splits a buffer into ISO base media boxes and requires them to
// fill it exactly, so a truncated or padded object is refused.
func boxes(data []byte) ([]box, error) {
	var out []box
	for len(data) > 0 {
		if len(data) < 8 {
			return nil, errors.New("truncated box header")
		}
		size, header := uint64(binary.BigEndian.Uint32(data)), 8
		if size == 1 {
			if len(data) < 16 {
				return nil, errors.New("truncated box header")
			}
			size, header = binary.BigEndian.Uint64(data[8:]), 16
		}
		if size < uint64(header) || size > uint64(len(data)) {
			return nil, fmt.Errorf("box %q does not fit its container", data[4:8])
		}
		out = append(out, box{kind: string(data[4:8]), payload: data[header:size]})
		data = data[size:]
	}
	return out, nil
}

func children(parent box, kind string) ([]box, error) {
	all, err := boxes(parent.payload)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", parent.kind, err)
	}
	var out []box
	for _, child := range all {
		if child.kind == kind {
			out = append(out, child)
		}
	}
	return out, nil
}

func only(parent box, kind string) (box, error) {
	found, err := children(parent, kind)
	if err != nil {
		return box{}, err
	}
	if len(found) != 1 {
		return box{}, fmt.Errorf("%s holds %d %s boxes, want 1", parent.kind, len(found), kind)
	}
	return found[0], nil
}

// Tracks are the track ids of an accepted initialization segment.
type Tracks struct {
	Video uint32
	Audio uint32 // 0 when there is no sound track
}

// InspectInit requires an initialization segment with exactly one video
// track and at most one sound track, and nothing else.
func InspectInit(data []byte) (Tracks, error) {
	var found Tracks
	top, err := boxes(data)
	if err != nil {
		return found, fmt.Errorf("init: %w", err)
	}
	if len(top) == 0 || top[0].kind != "ftyp" {
		return found, errors.New("init: does not start with ftyp")
	}
	var movie *box
	for index, entry := range top {
		switch entry.kind {
		case "ftyp", "free":
		case "moov":
			if movie != nil {
				return found, errors.New("init: more than one moov")
			}
			movie = &top[index]
		default:
			return found, fmt.Errorf("init: unexpected %s box", entry.kind)
		}
	}
	if movie == nil {
		return found, errors.New("init: no moov")
	}
	tracks, err := children(*movie, "trak")
	if err != nil {
		return found, fmt.Errorf("init: %w", err)
	}
	for _, track := range tracks {
		media, err := only(track, "mdia")
		if err != nil {
			return found, fmt.Errorf("init: %w", err)
		}
		handler, err := only(media, "hdlr")
		if err != nil {
			return found, fmt.Errorf("init: %w", err)
		}
		header, err := only(track, "tkhd")
		if err != nil {
			return found, fmt.Errorf("init: %w", err)
		}
		offset := 12
		if len(header.payload) > 0 && header.payload[0] == 1 {
			offset = 20
		}
		if len(header.payload) < offset+4 || len(handler.payload) < 12 {
			return found, errors.New("init: short track header")
		}
		id := binary.BigEndian.Uint32(header.payload[offset:])
		switch kind := string(handler.payload[8:12]); {
		case id == 0:
			return found, errors.New("init: track id 0")
		case kind == "vide" && found.Video == 0:
			found.Video = id
		case kind == "soun" && found.Audio == 0:
			found.Audio = id
		default:
			return found, fmt.Errorf("init: unexpected %s track", kind)
		}
	}
	if found.Video == 0 || found.Video == found.Audio {
		return found, errors.New("init: exactly one video track is required")
	}
	return found, nil
}

const sampleIsNonSync = 0x00010000

// InspectSegment requires complete movie fragments for the tracks of the
// matching initialization segment, the video starting on a keyframe.
func InspectSegment(data []byte, tracks Tracks) error {
	top, err := boxes(data)
	if err != nil {
		return fmt.Errorf("segment: %w", err)
	}
	fragments := 0
	for index, entry := range top {
		switch entry.kind {
		case "styp", "sidx", "prft", "free":
		case "mdat":
			if index == 0 || top[index-1].kind != "moof" {
				return errors.New("segment: mdat without its moof")
			}
		case "moof":
			if index+1 >= len(top) || top[index+1].kind != "mdat" {
				return errors.New("segment: moof without its mdat")
			}
			if err := inspectFragment(entry, tracks, fragments == 0); err != nil {
				return fmt.Errorf("segment: %w", err)
			}
			fragments++
		default:
			return fmt.Errorf("segment: unexpected %s box", entry.kind)
		}
	}
	if fragments == 0 {
		return errors.New("segment: no movie fragment")
	}
	return nil
}

func inspectFragment(fragment box, tracks Tracks, needKeyframe bool) error {
	runs, err := children(fragment, "traf")
	if err != nil {
		return err
	}
	var run *box
	seen := map[uint32]bool{}
	for index, candidate := range runs {
		header, err := only(candidate, "tfhd")
		if err != nil {
			return err
		}
		if len(header.payload) < 8 {
			return errors.New("short tfhd")
		}
		id := binary.BigEndian.Uint32(header.payload[4:])
		if id == 0 || (id != tracks.Video && id != tracks.Audio) || seen[id] {
			return errors.New("fragment is for a track the initialization segment does not have")
		}
		seen[id] = true
		if id == tracks.Video {
			run = &runs[index]
		}
	}
	if len(runs) == 0 {
		return errors.New("fragment has no track")
	}
	if !needKeyframe {
		return nil
	}
	if run == nil {
		return errors.New("the first fragment has no video")
	}
	header, _ := only(*run, "tfhd")
	flags := binary.BigEndian.Uint32(header.payload) & 0xffffff
	first, known := uint32(0), false
	offset := 8
	for _, field := range []struct {
		bit  uint32
		size int
	}{{0x1, 8}, {0x2, 4}, {0x8, 4}, {0x10, 4}} {
		if flags&field.bit != 0 {
			offset += field.size
		}
	}
	if flags&0x20 != 0 {
		if len(header.payload) < offset+4 {
			return errors.New("short tfhd")
		}
		first, known = binary.BigEndian.Uint32(header.payload[offset:]), true
	}
	samples, err := children(*run, "trun")
	if err != nil {
		return err
	}
	if len(samples) == 0 || len(samples[0].payload) < 8 {
		return errors.New("fragment has no sample run")
	}
	body := samples[0].payload
	flags = binary.BigEndian.Uint32(body) & 0xffffff
	if binary.BigEndian.Uint32(body[4:]) == 0 {
		return errors.New("fragment has no samples")
	}
	offset = 8
	if flags&0x1 != 0 {
		offset += 4
	}
	switch {
	case flags&0x4 != 0:
		if len(body) < offset+4 {
			return errors.New("short trun")
		}
		first, known = binary.BigEndian.Uint32(body[offset:]), true
	case flags&0x400 != 0:
		for _, bit := range []uint32{0x100, 0x200} {
			if flags&bit != 0 {
				offset += 4
			}
		}
		if len(body) < offset+4 {
			return errors.New("short trun")
		}
		first, known = binary.BigEndian.Uint32(body[offset:]), true
	}
	if !known {
		return errors.New("cannot tell whether the segment starts on a keyframe")
	}
	if first&sampleIsNonSync != 0 {
		return errors.New("segment does not start on a keyframe")
	}
	return nil
}
