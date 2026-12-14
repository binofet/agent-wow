package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const goodList = "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:2\n#EXT-X-MEDIA-SEQUENCE:7\n#EXT-X-MAP:URI=\"init-3.mp4\"\n" +
	"#EXTINF:2.000000,\nseg-3-000007.m4s\n#EXTINF:1.966667,\nseg-3-000008.m4s\n"

func TestParsePlaylist(t *testing.T) {
	list, err := ParsePlaylist([]byte(goodList))
	if err != nil || list.Epoch != 3 || list.Init != "init-3.mp4" || len(list.Segments) != 2 || list.Segments[1].Sequence != 8 {
		t.Fatalf("%+v %v", list, err)
	}
	for name, bad := range map[string]string{
		"key":            strings.Replace(goodList, "#EXT-X-MAP", "#EXT-X-KEY:METHOD=AES-128,URI=\"k\"\n#EXT-X-MAP", 1),
		"absolute url":   strings.Replace(goodList, "seg-3-000008.m4s", "https://example.com/seg-3-000008.m4s", 1),
		"traversal":      strings.Replace(goodList, "seg-3-000008.m4s", "../Other/seg-3-000008.m4s", 1),
		"map traversal":  strings.Replace(goodList, "init-3.mp4", "../init-3.mp4", 1),
		"other epoch":    strings.Replace(goodList, "seg-3-000008.m4s", "seg-2-000008.m4s", 1),
		"unknown file":   strings.Replace(goodList, "seg-3-000008.m4s", "clip.mp4", 1),
		"out of order":   strings.Replace(goodList, "seg-3-000008.m4s", "seg-3-000010.m4s", 1),
		"byte range":     strings.Replace(goodList, "#EXTINF:2.000000,\n", "#EXTINF:2.000000,\n#EXT-X-BYTERANGE:10@0\n", 1),
		"endless extinf": strings.Replace(goodList, "1.966667", "900", 1),
		"no header":      strings.TrimPrefix(goodList, "#EXTM3U\n"),
	} {
		if _, err := ParsePlaylist([]byte(bad)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestInspectMedia(t *testing.T) {
	if id, err := InspectInit(initSegment(track(7, "vide"))); err != nil || id != (Tracks{Video: 7}) {
		t.Fatal(id, err)
	}
	if id, err := InspectInit(initSegment(track(2, "soun"), track(7, "vide"))); err != nil || id != (Tracks{Video: 7, Audio: 2}) {
		t.Fatal(id, err)
	}
	for name, bad := range map[string][]byte{
		"sound only":  initSegment(track(1, "soun")),
		"two videos":  initSegment(track(1, "vide"), track(2, "vide")),
		"two sounds":  initSegment(track(1, "vide"), track(2, "soun"), track(3, "soun")),
		"text track":  initSegment(track(1, "vide"), track(2, "text")),
		"same id":     initSegment(track(1, "vide"), track(1, "soun")),
		"truncated":   initSegment(track(1, "vide"))[:30],
		"with media":  append(initSegment(track(1, "vide")), fragment(1, keyframe, "x")...),
		"no ftyp":     mp4box("moov", track(1, "vide")),
		"empty":       nil,
		"only ftyp":   mp4box("ftyp", []byte("iso5")),
		"trailing":    append(initSegment(track(1, "vide")), 0, 0, 0),
		"wrong order": append(mp4box("moov", track(1, "vide")), mp4box("ftyp", []byte("iso5"))...),
	} {
		if _, err := InspectInit(bad); err == nil {
			t.Errorf("init %s was accepted", name)
		}
	}
	good := append(mp4box("styp", []byte("msdh")), fragment(7, keyframe, "a")...)
	good = append(good, fragment(7, nonKeyframe, "b")...) // later fragments need not be keyframes
	if err := InspectSegment(good, Tracks{Video: 7}); err != nil {
		t.Fatal(err)
	}
	both := func(video, sound []byte) []byte {
		return append(mp4box("moof", sound, video), mp4box("mdat", []byte("x"))...)
	}
	videoRun := mp4box("traf", mp4box("tfhd", u32(0x020000, 7)), mp4box("trun", u32(0x000005, 1, 0, keyframe)))
	soundRun := mp4box("traf", mp4box("tfhd", u32(0x020000, 2)), mp4box("trun", u32(0x000001, 1, 0)))
	if err := InspectSegment(both(videoRun, soundRun), Tracks{Video: 7, Audio: 2}); err != nil {
		t.Fatal(err)
	}
	if InspectSegment(both(videoRun, soundRun), Tracks{Video: 7}) == nil {
		t.Error("sound the initialization segment does not declare was accepted")
	}
	if InspectSegment(both(nil, soundRun), Tracks{Video: 7, Audio: 2}) == nil {
		t.Error("a first fragment without video was accepted")
	}
	unknown := append(mp4box("moof", mp4box("traf", mp4box("tfhd", u32(0, 7)), mp4box("trun", u32(0, 1)))), mp4box("mdat")...)
	for name, bad := range map[string][]byte{
		"not keyframe":   fragment(7, nonKeyframe, "a"),
		"other track":    fragment(8, keyframe, "a"),
		"truncated":      good[:len(good)-2],
		"no mdat":        good[:len(good)-9],
		"has moov":       append(initSegment(track(7, "vide")), good...),
		"unknown flags":  unknown,
		"empty":          nil,
		"foreign box":    append(mp4box("uuid", []byte("x")), good...),
		"mdat by itself": mp4box("mdat", []byte("x")),
	} {
		if err := InspectSegment(bad, Tracks{Video: 7}); err == nil {
			t.Errorf("segment %s was accepted", name)
		}
	}
}

func TestIntent(t *testing.T) {
	now := time.Now()
	path := filepath.Join(t.TempDir(), "intent.json")
	write := func(change func(string) string) error {
		body := `{"schemaVersion":1,"runId":"dmw-1","kind":"dungeon","title":"Dire Maul West","startedAt":"` +
			now.Add(-time.Hour).Format(time.RFC3339) + `","expiresAt":"` + now.Add(time.Hour).Format(time.RFC3339) +
			`","audience":"private","delaySeconds":30,"views":[{"source":"Arlen","id":"priest","label":"Arlen"},{"source":"Mira","id":"mage","label":"Mira"}]}`
		os.WriteFile(path, []byte(change(body)), 0o600)
		_, err := LoadIntent(path, now)
		return err
	}
	if err := write(func(s string) string { return s }); err != nil {
		t.Fatal(err)
	}
	swap := func(old, new string) func(string) string {
		return func(s string) string { return strings.Replace(s, old, new, 1) }
	}
	for name, change := range map[string]func(string) string{
		"unknown field":   swap(`"kind"`, `"account":"x","kind"`),
		"path as source":  swap(`"source":"Arlen"`, `"source":"../Arlen"`),
		"same source":     swap(`"source":"Mira"`, `"source":"arlen"`),
		"same id":         swap(`"id":"mage"`, `"id":"priest"`),
		"short delay":     swap(`"delaySeconds":30`, `"delaySeconds":5`),
		"two-line title":  swap(`Dire Maul West`, `Dire\nMaul`),
		"unknown kind":    swap(`"dungeon"`, `"raid"`),
		"no views":        func(s string) string { return s[:strings.Index(s, `"views"`)] + `"views":[]}` },
		"upper-case run":  swap(`"dmw-1"`, `"DMW/1"`),
		"trailing object": func(s string) string { return s + "{}" },
	} {
		if write(change) == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	write(func(s string) string { return s })
	if _, err := LoadIntent(path, now.Add(2*time.Hour)); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Errorf("an expired intent: %v", err)
	}
	link := filepath.Join(t.TempDir(), "link.json")
	os.Symlink(path, link)
	if _, err := LoadIntent(link, now); err == nil {
		t.Error("a symlinked intent was accepted")
	}
}
