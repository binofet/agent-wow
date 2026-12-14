package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The placeholder shipped beside the command is real muxer output, so this
// also checks the media rules against a real fragmented MP4.
func TestPlaceholderSlateIsValid(t *testing.T) {
	slate, err := LoadSlate("slate")
	if err != nil {
		t.Fatal(err)
	}
	if slate.Params != (VideoParams{Codec: "avc1", Width: 1920, Height: 1080}) || len(slate.Segments) != 1 ||
		slate.Segments[0].object.DurationMs != 2000 {
		t.Fatalf("%+v %d", slate.Params, len(slate.Segments))
	}
}

func TestLoadSlateRefusesBadAssets(t *testing.T) {
	build := func(change func(directory string)) error {
		directory := t.TempDir()
		for _, name := range []string{"slate.json", "init.mp4", "slate-000.m4s"} {
			data, _ := os.ReadFile(filepath.Join("slate", name))
			os.WriteFile(filepath.Join(directory, name), data, 0o644)
		}
		change(directory)
		_, err := LoadSlate(directory)
		return err
	}
	if err := build(func(string) {}); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(string){
		"sound track": func(d string) {
			os.WriteFile(filepath.Join(d, "init.mp4"), initSegment(track(1, "vide"), track(2, "soun")), 0o644)
		},
		"no video": func(d string) {
			os.WriteFile(filepath.Join(d, "init.mp4"), initSegment(track(1, "soun")), 0o644)
		},
		"not a keyframe": func(d string) {
			os.WriteFile(filepath.Join(d, "slate-000.m4s"), fragment(1, nonKeyframe, "x"), 0o644)
		},
		"path in manifest": func(d string) {
			os.WriteFile(filepath.Join(d, "slate.json"), []byte(`{"schemaVersion":1,"segments":[{"file":"../slate-000.m4s","durationMs":2000}]}`), 0o644)
		},
		"linked segment": func(d string) {
			os.Remove(filepath.Join(d, "slate-000.m4s"))
			os.Symlink(filepath.Join("slate", "slate-000.m4s"), filepath.Join(d, "slate-000.m4s"))
		},
		"no duration": func(d string) {
			os.WriteFile(filepath.Join(d, "slate.json"), []byte(`{"schemaVersion":1,"segments":[{"file":"slate-000.m4s"}]}`), 0o644)
		},
	} {
		if build(change) == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func (f *fixture) withSlate() *Slate {
	f.t.Helper()
	slate, err := LoadSlate("slate")
	if err != nil {
		f.t.Fatal(err)
	}
	f.publisher.cfg.Slate = slate
	return slate
}

func (f *fixture) commits() (out []commitRequest) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, body := range f.commitBodies {
		var commit commitRequest
		json.Unmarshal(body, &commit)
		out = append(out, commit)
	}
	return out
}

func TestSlateStandsInForAnUnverifiedView(t *testing.T) {
	f := newFixture(t)
	slate := f.withSlate()
	f.worldPhase = "awaiting_login" // the client is on its login screen
	f.media("Arlen", 1, 3, video, keyframe)
	f.tick()
	f.media("Arlen", 1, 5, video, keyframe)
	f.tick() // the slate's two seconds have not passed
	commits := f.commits()
	if len(commits) != 1 || !commits[0].Slate || !commits[0].Discontinuity || commits[0].Init.Name != slate.Init.Name ||
		commits[0].Segments[0].DurationMs != 2000 {
		t.Fatalf("commits = %+v", commits)
	}
	if got := f.hits("PUT "); len(got) != 2 {
		t.Fatalf("only the slate's two objects may be uploaded: %v", got)
	}
	// The loop is paced by its own duration and its bytes are sent once.
	for range 3 {
		f.now = f.now.Add(2 * time.Second)
		f.tick()
	}
	if got, puts := f.commits(), f.hits("PUT "); len(got) != 4 || len(puts) != 2 {
		t.Fatalf("%d commits and %d uploads after three more loops", len(got), len(puts))
	}
	f.publisher.Heartbeat(context.Background())
	_, out := f.publisher.snapshot()
	if view := out.Views[0]; view.State != stateRefused || view.Reason != "not_in_world" || !view.Slate {
		t.Fatalf("heartbeat view = %+v", view)
	}
	// Once the client is in the world, live media resumes from fresh
	// segments only and is marked as a break from the slate.
	f.worldPhase = "recording"
	f.now = f.now.Add(2 * time.Second)
	f.media("Arlen", 1, 7, video, keyframe)
	f.tick() // watermark; one more slate while waiting for new media
	f.media("Arlen", 1, 8, video, keyframe)
	f.tick()
	commits = f.commits()
	last := commits[len(commits)-1]
	if last.Slate || !last.Discontinuity || len(last.Segments) != 1 || strings.HasPrefix(last.Init.Name, slate.Init.Name) {
		t.Fatalf("first live commit after the slate = %+v", last)
	}
	before := len(commits)
	f.now = f.now.Add(10 * time.Second)
	f.finished("Arlen", 8, f.now)
	f.tick()
	if len(f.commits()) != before {
		t.Fatal("a slate was sent over a view that is publishing")
	}
}

func TestSlateIsNotSentWithoutAnApprovedRunOrOnMismatch(t *testing.T) {
	f := newFixture(t)
	f.withSlate()
	f.worldPhase = "awaiting_login"
	f.media("Arlen", 1, 3, initSegment(sizedTrack(1, "vide", 1280, 720)), keyframe)
	f.tick()
	if len(f.commits()) != 0 {
		t.Fatal("a 1920x1080 slate was sent for a 1280x720 view")
	}
	f.media("Arlen", 1, 3, video, keyframe)
	f.now = f.now.Add(2 * time.Hour) // the intent has expired
	sent := len(f.hits(""))
	f.tick()
	if len(f.hits("")) != sent {
		t.Fatal("a slate was sent under an expired intent")
	}
}

// The manifest the relay operator approves is checked in beside the asset
// and must describe exactly those bytes.
func TestCheckedInSlateManifestMatchesTheAsset(t *testing.T) {
	slate, err := LoadSlate("slate")
	if err != nil {
		t.Fatal(err)
	}
	want, _ := json.MarshalIndent(slate.Manifest(), "", "  ")
	got, _ := os.ReadFile(filepath.Join("slate", "manifest.json"))
	if strings.TrimSpace(string(got)) != string(want) {
		t.Fatalf("slate/manifest.json is out of date; regenerate it with slate-manifest:\n%s", want)
	}
	manifest := slate.Manifest()
	if !strings.HasPrefix(manifest.Codec, "avc1.") || manifest.Audio || manifest.LoopDurationMs != 2000 || len(manifest.Init.SHA256) != 64 {
		t.Fatalf("%+v", manifest)
	}
}
