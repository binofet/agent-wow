package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func mp4box(kind string, parts ...[]byte) []byte {
	size := 8
	for _, part := range parts {
		size += len(part)
	}
	out := binary.BigEndian.AppendUint32(nil, uint32(size))
	out = append(out, kind...)
	for _, part := range parts {
		out = append(out, part...)
	}
	return out
}

func u32(values ...uint32) []byte {
	var out []byte
	for _, value := range values {
		out = binary.BigEndian.AppendUint32(out, value)
	}
	return out
}

func track(id uint32, handler string) []byte {
	return sizedTrack(id, handler, 1920, 1080)
}

func sizedTrack(id uint32, handler string, width, height uint16) []byte {
	entry := append(make([]byte, 24), byte(width>>8), byte(width), byte(height>>8), byte(height))
	return mp4box("trak",
		mp4box("tkhd", u32(0, 0, 0, id, 0)),
		mp4box("mdia", mp4box("hdlr", u32(0, 0), []byte(handler), u32(0, 0, 0)),
			mp4box("minf", mp4box("stbl", mp4box("stsd", u32(0, 1), mp4box("avc1", entry))))))
}

func initSegment(tracks ...[]byte) []byte {
	return append(mp4box("ftyp", []byte("iso5")), mp4box("moov", tracks...)...)
}

// fragment builds one moof+mdat whose first sample carries the given flags
// in the trun first-sample-flags field, as the director's muxer writes it.
func fragment(trackID, firstFlags uint32, payload string) []byte {
	moof := mp4box("moof", mp4box("traf",
		mp4box("tfhd", u32(0x020000, trackID)),
		mp4box("trun", u32(0x000005, 1, 0, firstFlags))))
	return append(moof, mp4box("mdat", []byte(payload))...)
}

const keyframe, nonKeyframe = 0x02000000, 0x01010000

type fixture struct {
	t        *testing.T
	root     string
	intent   string
	now      time.Time
	director *httptest.Server
	relay    *httptest.Server

	mu           sync.Mutex
	directorHits []string
	status       string
	relayHits    []string
	bodies       map[string][]byte
	commitBodies [][]byte
	relayStatus  int
	publisher    *Publisher
}

func newFixture(t *testing.T) *fixture {
	f := &fixture{t: t, root: t.TempDir(), now: time.Now(), bodies: map[string][]byte{}}
	f.intent = filepath.Join(t.TempDir(), "intent.json")
	f.director = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.directorHits = append(f.directorHits, r.Method+" "+r.URL.Path)
		io.WriteString(w, f.status)
	}))
	f.relay = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer fixture-token-0123456789" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.relayHits = append(f.relayHits, r.Method+" "+r.URL.Path)
		f.bodies[r.Method+" "+r.URL.Path] = body
		if strings.HasSuffix(r.URL.Path, "/commit") {
			f.commitBodies = append(f.commitBodies, body)
		}
		if f.relayStatus != 0 {
			w.WriteHeader(f.relayStatus)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/session") {
			io.WriteString(w, `{"generation":"gen-0123456789abcdef"}`)
		}
	}))
	t.Cleanup(f.director.Close)
	t.Cleanup(f.relay.Close)
	f.writeIntent("run-1", f.now.Add(time.Hour))
	f.setStatus(false)
	var err error
	f.publisher, err = NewPublisher(Config{IntentPath: f.intent, LiveRoot: f.root, StatusURL: f.director.URL + "/api/status",
		IngestURL: f.relay.URL, Token: "fixture-token-0123456789", Now: func() time.Time { return f.now }})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) writeIntent(run string, expires time.Time) {
	f.t.Helper()
	body := fmt.Sprintf(`{"schemaVersion":1,"runId":%q,"kind":"dungeon","title":"Dire Maul West","startedAt":%q,
		"expiresAt":%q,"audience":"private","delaySeconds":30,
		"views":[{"source":"Arlen","id":"priest","label":"Arlen · priest"}]}`,
		run, f.now.Add(-time.Minute).Format(time.RFC3339), expires.Format(time.RFC3339))
	temporary := f.intent + ".tmp"
	if err := os.WriteFile(temporary, []byte(body), 0o600); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Rename(temporary, f.intent); err != nil {
		f.t.Fatal(err)
	}
}

// setStatus serves a director status with private fields that must never
// reach the relay.
func (f *fixture) setStatus(audio bool) { f.setSafe(audio, true) }

func (f *fixture) setSafe(audio, safe bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status = fmt.Sprintf(`{"rulesFile":"/secret/rules.lua","streams":[
		{"name":"Arlen","port":8611,"live":true,"score":42.4,"reason":"private reason","clipFile":"/secret/clip.mp4",
		 "tap":{"state":"live","spool":"/secret/spool","audio":%v,"epoch":3,"publicSafe":%v}},
		{"name":"Other","port":8612,"live":true,"score":99,"tap":{"state":"live","audio":false,"epoch":1}}]}`, audio, safe)
}

// media writes a live directory holding segments first..last of epoch 3.
func (f *fixture) media(name string, first, last int, init []byte, firstFlags uint32) {
	f.t.Helper()
	directory := filepath.Join(f.root, name)
	os.MkdirAll(directory, 0o755)
	os.WriteFile(filepath.Join(directory, "init-3.mp4"), init, 0o644)
	list := "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:2\n#EXT-X-MEDIA-SEQUENCE:" + fmt.Sprint(first) +
		"\n#EXT-X-INDEPENDENT-SEGMENTS\n#EXT-X-MAP:URI=\"init-3.mp4\"\n"
	for index := first; index <= last; index++ {
		segment := fmt.Sprintf("seg-3-%06d.m4s", index)
		os.WriteFile(filepath.Join(directory, segment), fragment(1, firstFlags, fmt.Sprint("frame ", index)), 0o644)
		list += "#EXTINF:2.000000,\n" + segment + "\n"
	}
	os.WriteFile(filepath.Join(directory, "index.m3u8"), []byte(list), 0o644)
}

func (f *fixture) tick() {
	f.publisher.Tick(context.Background())
	f.publisher.steps.Wait()
}

func (f *fixture) hits(substring string) (found []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, hit := range f.relayHits {
		if strings.Contains(hit, substring) {
			found = append(found, hit)
		}
	}
	return found
}

func (f *fixture) viewState() (string, string) {
	_, out := f.publisher.snapshot()
	if len(out.Views) == 0 {
		return "", ""
	}
	return out.Views[0].State, out.Views[0].Reason
}

var video = initSegment(track(1, "vide"))

func TestPublishesOnlyNewMediaOfAllowlistedViews(t *testing.T) {
	f := newFixture(t)
	f.media("Arlen", 1, 3, video, keyframe)
	f.media("Other", 1, 3, video, keyframe)
	f.tick()
	if got := f.hits("/objects/"); len(got) != 0 {
		t.Fatalf("media already buffered before approval was uploaded: %v", got)
	}
	f.media("Arlen", 1, 5, video, keyframe)
	f.media("Other", 1, 5, video, keyframe)
	f.tick()
	prefix := "/v1/runs/run-1/generations/gen-0123456789abcdef/views/priest/"
	if got := f.hits("PUT " + prefix + "objects/"); len(got) != 3 { // init and segments 4 and 5
		t.Fatalf("uploads = %v", got)
	}
	var commit commitRequest
	if err := json.Unmarshal(f.bodies["POST "+prefix+"commit"], &commit); err != nil {
		t.Fatal(err)
	}
	if commit.Batch != 1 || !commit.Discontinuity || commit.Priority != 42 || len(commit.Segments) != 2 ||
		commit.Segments[0].DurationMs != 2000 || !strings.HasSuffix(commit.Init.Name, ".mp4") {
		t.Fatalf("commit = %+v", commit)
	}
	order := f.hits(prefix)
	if !strings.HasSuffix(order[len(order)-1], "/commit") {
		t.Fatalf("the batch was committed before its objects: %v", order)
	}
	f.publisher.Heartbeat(context.Background())
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, hit := range f.directorHits {
		if hit != "GET /api/status" {
			t.Fatalf("the publisher sent the director %q", hit)
		}
	}
	for request, body := range f.bodies {
		for _, private := range []string{"secret", "8611", "private reason", "Arlen\"", "Other", "spool"} {
			if strings.Contains(request, "Other") || (!strings.Contains(request, "/objects/") && strings.Contains(string(body), private)) {
				t.Fatalf("%s carries private text %q: %s", request, private, body)
			}
		}
	}
	if state, _ := f.viewStateLocked(); state != statePublishing {
		t.Fatalf("state = %s", state)
	}
}

func (f *fixture) viewStateLocked() (string, string) {
	var out beat
	for request, body := range f.bodies {
		if strings.HasSuffix(request, "/heartbeat") {
			json.Unmarshal(body, &out)
		}
	}
	if len(out.Views) != 1 || out.Sequence == 0 {
		return "", ""
	}
	return out.Views[0].State, out.Views[0].Reason
}

func TestRefusesAudio(t *testing.T) {
	f := newFixture(t)
	f.setStatus(true)
	f.media("Arlen", 1, 3, video, keyframe)
	f.tick()
	f.media("Arlen", 1, 4, video, keyframe)
	f.tick()
	if state, reason := f.viewState(); state != stateRefused || reason != "audio_track_present" || len(f.hits("/objects/")) != 0 {
		t.Fatalf("a view the director reports audio for: %s %s %v", state, reason, f.hits("/objects/"))
	}
	// The media is checked too, whatever the status says.
	f.setStatus(false)
	withSound := initSegment(track(1, "vide"), track(2, "soun"))
	f.media("Arlen", 1, 4, withSound, keyframe)
	f.tick()
	f.media("Arlen", 1, 5, withSound, keyframe)
	f.tick()
	if state, reason := f.viewState(); state != stateDropped || reason != "init_rejected" || len(f.hits("/objects/")) != 0 {
		t.Fatalf("an initialization segment with a sound track: %s %s %v", state, reason, f.hits("/objects/"))
	}
}

func TestDropsInsteadOfQueueing(t *testing.T) {
	for name, test := range map[string]struct {
		last   int
		flags  uint32
		age    time.Duration
		reason string
	}{
		"backlog":      {last: 9, flags: keyframe, reason: "backlog"},
		"stale":        {last: 4, flags: keyframe, age: time.Minute, reason: "stale_media"},
		"not keyframe": {last: 4, flags: nonKeyframe, reason: "segment_rejected"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.media("Arlen", 1, 3, video, keyframe)
			f.tick()
			f.media("Arlen", 1, test.last, video, test.flags)
			f.now = f.now.Add(test.age)
			f.writeIntent("run-1", f.now.Add(time.Hour))
			f.tick()
			if test.age > 0 {
				f.tick() // the rewritten intent opened a new session; this tick sets its watermark
				f.media("Arlen", 1, test.last+1, video, test.flags)
				old := f.now.Add(-test.age)
				os.Chtimes(filepath.Join(f.root, "Arlen", fmt.Sprintf("seg-3-%06d.m4s", test.last+1)), old, old)
				f.tick()
			}
			if state, reason := f.viewState(); state != stateDropped || reason != test.reason || len(f.hits("/commit")) != 0 {
				t.Fatalf("state %s %s, commits %v", state, reason, f.hits("/commit"))
			}
			// A dropped view stays out, then starts again from fresh media only.
			f.media("Arlen", 1, 12, video, keyframe)
			f.tick()
			if len(f.hits("/commit")) != 0 {
				t.Fatal("a dropped view published during its time out")
			}
		})
	}
}

func TestRejectsUnsafeFiles(t *testing.T) {
	f := newFixture(t)
	f.media("Arlen", 1, 3, video, keyframe)
	f.tick()
	f.media("Arlen", 1, 4, video, keyframe)
	secret := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(secret, fragment(1, keyframe, "private"), 0o600)
	link := filepath.Join(f.root, "Arlen", "seg-3-000004.m4s")
	os.Remove(link)
	if err := os.Symlink(secret, link); err != nil {
		t.Fatal(err)
	}
	f.tick()
	if state, reason := f.viewState(); state != stateDropped || reason != "segment_unreadable" || len(f.hits(".m4s")) != 0 {
		t.Fatalf("a symlinked segment: %s %s %v", state, reason, f.hits(".m4s"))
	}
}

func TestRevocationLatchesTheRun(t *testing.T) {
	f := newFixture(t)
	f.media("Arlen", 1, 3, video, keyframe)
	f.tick()
	f.mu.Lock()
	f.relayStatus = http.StatusGone
	f.mu.Unlock()
	f.publisher.Heartbeat(context.Background())
	f.mu.Lock()
	f.relayStatus = 0
	sent := len(f.relayHits)
	f.mu.Unlock()
	f.media("Arlen", 1, 4, video, keyframe)
	f.now = f.now.Add(time.Minute)
	f.tick()
	f.tick()
	f.publisher.Heartbeat(context.Background())
	if got := len(f.hits("")); got != sent || !strings.Contains(f.publisher.Report(), "revoked") {
		t.Fatalf("the publisher contacted the relay %d more times after revocation: %s", got-sent, f.publisher.Report())
	}
	// Only a new run id is a new request to the relay.
	f.writeIntent("run-2", f.now.Add(time.Hour))
	f.tick()
	if len(f.hits("/v1/runs/run-2/session")) != 1 {
		t.Fatal("a new run id did not ask the relay for a session")
	}
}

func TestExpiredOrMissingIntentIsOffline(t *testing.T) {
	f := newFixture(t)
	f.media("Arlen", 1, 3, video, keyframe)
	f.tick()
	f.now = f.now.Add(2 * time.Hour)
	f.media("Arlen", 1, 4, video, keyframe)
	sent := len(f.hits(""))
	f.tick()
	f.publisher.Heartbeat(context.Background())
	if len(f.hits("")) != sent || !strings.Contains(f.publisher.Report(), "expired") {
		t.Fatalf("an expired intent kept publishing: %s", f.publisher.Report())
	}
	os.Remove(f.intent)
	f.tick()
	if !strings.HasPrefix(f.publisher.Report(), "offline: intent:") {
		t.Fatal(f.publisher.Report())
	}
}

func TestConfigRefusesOpenEndpoints(t *testing.T) {
	root := t.TempDir()
	good := Config{LiveRoot: root, StatusURL: "http://127.0.0.1:8790/api/status", IngestURL: "https://relay.example/ingest", Token: "0123456789abcdef"}
	if err := good.validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Config){
		"remote director":  func(c *Config) { c.StatusURL = "http://192.0.2.1:8790/api/status" },
		"control path":     func(c *Config) { c.StatusURL = "http://127.0.0.1:8790/api/control" },
		"plain http relay": func(c *Config) { c.IngestURL = "http://relay.example/ingest" },
		"url credentials":  func(c *Config) { c.IngestURL = "https://user:pw@relay.example/ingest" },
		"short token":      func(c *Config) { c.Token = "short" },
	} {
		bad := good
		change(&bad)
		if bad.validate() == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
