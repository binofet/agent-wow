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
	commitStatus int // answer to commits only
	publisher    *Publisher

	source     string
	work       string
	worldPhase string    // what the recorder's status says; "" removes the file
	worldSince time.Time // recordingStartedAt
	worldAge   time.Duration
}

// world writes the recorder status the publisher finds through the spool.
func (f *fixture) world() {
	path := filepath.Join(f.work, "recording-status.json")
	if f.worldPhase == "" {
		os.Remove(path)
		return
	}
	body := fmt.Sprintf(`{"at":%f,"character":"Arlen","phase":%q,"video":{"captureHealth":{}}`,
		float64(f.now.Add(-f.worldAge).UnixNano())/1e9, f.worldPhase)
	if f.worldPhase == "recording" || f.worldPhase == "stopping" {
		body += fmt.Sprintf(`,"recordingStartedAt":%f`, float64(f.worldSince.UnixNano())/1e9)
	}
	os.WriteFile(path+".tmp", []byte(body+"}"), 0o644)
	os.Rename(path+".tmp", path)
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
			if f.commitStatus != 0 {
				w.WriteHeader(f.commitStatus)
				return
			}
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
	f.work, f.worldPhase, f.worldSince = t.TempDir(), "recording", f.now.Add(-time.Minute)
	spool := t.TempDir()
	os.WriteFile(filepath.Join(spool, "origin.json"), []byte(fmt.Sprintf(`{"video":"v.mkv","work":%q}`, f.work)), 0o644)
	f.status = fmt.Sprintf(`{"rulesFile":"/secret/rules.lua","streams":[
		{"name":"Arlen","port":8611,"live":true,"score":42.4,"reason":"private reason","clipFile":"/secret/clip.mp4",
		 "tap":{"state":"live","spool":%q,"audio":true,"epoch":3}},
		{"name":"Other","port":8612,"live":true,"score":99,"tap":{"state":"live","audio":false,"epoch":1}}]}`, spool)
	var err error
	f.publisher, err = NewPublisher(Config{IntentPath: f.intent, LiveRoot: f.root, StatusURL: f.director.URL + "/api/status",
		IngestURL: f.relay.URL, Token: "fixture-token-0123456789", MaxBacklog: 4, Now: func() time.Time { return f.now }})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) writeIntentFor(source string) {
	f.source = source
	f.writeIntent("run-1", f.now.Add(time.Hour))
}

func (f *fixture) writeIntent(run string, expires time.Time) {
	f.t.Helper()
	if f.source == "" {
		f.source = "Arlen"
	}
	body := fmt.Sprintf(`{"schemaVersion":1,"runId":%q,"kind":"dungeon","title":"Dire Maul West","startedAt":%q,
		"expiresAt":%q,"audience":"private","delaySeconds":30,
		"views":[{"source":%q,"id":"priest","label":"Arlen · priest"}]}`,
		run, f.now.Add(-time.Minute).Format(time.RFC3339), expires.Format(time.RFC3339), f.source)
	temporary := f.intent + ".tmp"
	if err := os.WriteFile(temporary, []byte(body), 0o600); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Rename(temporary, f.intent); err != nil {
		f.t.Fatal(err)
	}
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
		f.finished(name, index, f.now.Add(-4*time.Second))
		list += "#EXTINF:2.000000,\n" + segment + "\n"
	}
	os.WriteFile(filepath.Join(directory, "index.m3u8"), []byte(list), 0o644)
}

// finished sets when the muxer completed a segment.
func (f *fixture) finished(name string, index int, at time.Time) {
	os.Chtimes(filepath.Join(f.root, name, fmt.Sprintf("seg-3-%06d.m4s", index)), at, at)
}

func (f *fixture) tick() {
	f.world()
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
		for _, private := range []string{"secret", "8611", "private reason", "Arlen\"", "Other", "spool", f.work, "/tmp"} {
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

func TestGameAudioIsCopiedButOtherTracksAreRefused(t *testing.T) {
	f := newFixture(t)
	withSound := initSegment(track(1, "vide"), track(2, "soun"))
	f.media("Arlen", 1, 3, withSound, keyframe)
	f.tick()
	f.media("Arlen", 1, 4, withSound, keyframe)
	f.tick()
	if state, _ := f.viewState(); state != statePublishing || len(f.hits("/commit")) != 1 {
		t.Fatalf("a view with one sound track: %s", state)
	}
	twoSounds := initSegment(track(1, "vide"), track(2, "soun"), track(3, "soun"))
	f.media("Arlen", 1, 5, twoSounds, keyframe)
	f.tick()
	if state, reason := f.viewState(); state != stateDropped || reason != "init_rejected" || len(f.hits("/commit")) != 1 {
		t.Fatalf("an initialization segment with a third track: %s %s", state, reason)
	}
}

// The recorder's status is the only thing that makes a view publishable.
func TestOnlyAViewInTheWorldIsPublished(t *testing.T) {
	for name, test := range map[string]struct {
		phase  string
		age    time.Duration
		break_ func(f *fixture)
		reason string
	}{
		"login":                  {phase: "awaiting_login", reason: "not_in_world"},
		"world bootstrap":        {phase: "awaiting_world_bootstrap", reason: "not_in_world"},
		"framing":                {phase: "framing", reason: "not_in_world"},
		"stopping":               {phase: "stopping", reason: "not_in_world"},
		"failed":                 {phase: "failed", reason: "not_in_world"},
		"no status":              {phase: "", reason: "world_signal_missing"},
		"recorder silent":        {phase: "recording", age: 8 * time.Second, reason: "world_signal_stale"},
		"status from the future": {phase: "recording", age: -time.Minute, reason: "world_signal_stale"},
		"other character": {phase: "recording", reason: "world_signal_missing", break_: func(f *fixture) {
			f.status = strings.Replace(f.status, `"name":"Arlen"`, `"name":"Arlem"`, 1)
			os.Rename(filepath.Join(f.root, "Arlen"), filepath.Join(f.root, "Arlem"))
			f.writeIntentFor("Arlem")
		}},
		"no spool": {phase: "recording", reason: "world_signal_missing", break_: func(f *fixture) {
			f.status = strings.Replace(f.status, `"spool":"`, `"spool":"relative`, 1)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.withSlate()
			f.worldPhase, f.worldAge = test.phase, test.age
			f.media("Arlen", 1, 3, video, keyframe)
			if test.break_ != nil {
				test.break_(f)
			}
			f.tick()
			f.media(map[bool]string{true: "Arlem", false: "Arlen"}[name == "other character"], 1, 5, video, keyframe)
			f.tick()
			commits := f.commits()
			if state, reason := f.viewState(); state != stateRefused || reason != test.reason || len(commits) != 1 || !commits[0].Slate {
				t.Fatalf("state %s %s, commits %+v", state, reason, commits)
			}
			if got := f.hits("PUT "); len(got) != 2 {
				t.Fatalf("live media was uploaded: %v", got)
			}
		})
	}
}

// Around a restart the buffer can still hold frames from before the client
// was in the world, and the recorder notices a disconnect up to a second
// late. Neither kind of frame may be sent.
func TestFramesAroundARestartAreNotSent(t *testing.T) {
	f := newFixture(t)
	slate := f.withSlate()
	f.worldPhase = "awaiting_login"
	f.media("Arlen", 1, 3, video, keyframe)
	f.tick() // slate
	// The recorder reports the world one second ago. Segments 4 to 6 were
	// finished 8, 6 and 4 seconds after that moment minus their two
	// seconds of content: only one that began at least six seconds in is sent.
	f.worldPhase, f.worldSince = "recording", f.now.Add(-time.Second)
	f.tick() // watermark at 3
	f.now = f.now.Add(12 * time.Second)
	f.media("Arlen", 1, 6, video, keyframe)
	entered := f.worldSince
	f.finished("Arlen", 4, entered.Add(4*time.Second))         // began 2 s in
	f.finished("Arlen", 5, entered.Add(6*time.Second))         // began 4 s in
	f.finished("Arlen", 6, entered.Add(8500*time.Millisecond)) // began 6.5 s in
	f.tick()
	live := func() (out []commitRequest) {
		for _, commit := range f.commits() {
			if !commit.Slate {
				out = append(out, commit)
			}
		}
		return out
	}
	if got := live(); len(got) != 1 || len(got[0].Segments) != 1 || !got[0].Discontinuity || got[0].Init.Name == slate.Init.Name {
		t.Fatalf("only the settled segment may be sent, as a break from the slate: %+v", got)
	}
	// A segment finishes now. The recorder's latest word is from the same
	// moment, which is not yet late enough to vouch for it.
	f.media("Arlen", 4, 7, video, keyframe)
	f.finished("Arlen", 7, f.now)
	f.tick()
	if len(live()) != 1 {
		t.Fatal("a segment was sent before the recorder confirmed the client was still in the world")
	}
	// The client had in fact dropped to the login screen: the recorder
	// says so a second later. That segment is never sent, and the slate returns.
	f.now = f.now.Add(time.Second)
	f.worldPhase = "stopping"
	before := len(f.commits())
	f.tick()
	f.now = f.now.Add(5 * time.Second)
	f.tick()
	commits := f.commits()
	if len(live()) != 1 || len(commits) <= before || !commits[len(commits)-1].Slate {
		t.Fatalf("after the disconnect: %d live commits, last %+v", len(live()), commits[len(commits)-1])
	}
	// Had the recorder stayed in the world, the same segment goes out once
	// its confirmation is three seconds newer than the segment.
	g := newFixture(t)
	g.media("Arlen", 1, 3, video, keyframe)
	g.tick()
	g.media("Arlen", 1, 4, video, keyframe)
	g.finished("Arlen", 4, g.now.Add(-2*time.Second))
	g.tick()
	if len(g.hits("/commit")) != 0 {
		t.Fatal("sent two seconds after it finished")
	}
	g.now = g.now.Add(1500 * time.Millisecond)
	g.tick()
	if len(g.hits("/commit")) != 1 {
		t.Fatal("not sent three seconds after it finished")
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

func TestABacklogIsSentInBatchesTheRelayAccepts(t *testing.T) {
	f := newFixture(t)
	f.publisher.cfg.MaxBacklog = 6 // the command's default, above the relay's batch limit
	f.media("Arlen", 1, 3, video, keyframe)
	f.tick()
	f.media("Arlen", 1, 9, video, keyframe) // six new segments
	f.tick()
	f.tick()
	commits := f.commits()
	if state, reason := f.viewState(); state != statePublishing || len(commits) != 2 {
		t.Fatalf("state %s %s, %d commits", state, reason, len(commits))
	}
	if len(commits[0].Segments) != maxCommitSegments || len(commits[1].Segments) != 2 || commits[1].Batch != commits[0].Batch+1 {
		t.Fatalf("batches %d and %d of %d and %d segments", commits[0].Batch, commits[1].Batch,
			len(commits[0].Segments), len(commits[1].Segments))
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
	f.now = f.now.Add(4 * time.Second) // the link is as old as a confirmed segment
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

// A commit whose answer is lost keeps its number and its bytes: the same
// body is sent again, nothing else is committed meanwhile, and a number
// that was never settled is never given to other media.
func TestLostCommitAnswerIsReconciledNotReused(t *testing.T) {
	f := newFixture(t)
	f.media("Arlen", 1, 3, video, keyframe)
	f.tick()
	f.media("Arlen", 1, 4, video, keyframe)
	f.mu.Lock()
	f.commitStatus = http.StatusBadGateway // the relay may or may not have applied it
	f.mu.Unlock()
	f.tick()
	f.media("Arlen", 1, 5, video, keyframe)
	f.tick()
	f.mu.Lock()
	f.commitStatus = 0
	f.mu.Unlock()
	f.now = f.now.Add(time.Second)
	f.tick()
	f.mu.Lock()
	bodies := append([][]byte(nil), f.commitBodies...)
	f.mu.Unlock()
	if len(bodies) < 3 || string(bodies[0]) != string(bodies[1]) || string(bodies[1]) != string(bodies[2]) {
		t.Fatalf("the unanswered batch was not retried byte for byte: %d bodies", len(bodies))
	}
	if state, _ := f.viewState(); state != statePublishing {
		t.Fatalf("state after the retry was accepted: %s", state)
	}
	f.now = f.now.Add(time.Second)
	f.media("Arlen", 1, 5, video, keyframe)
	f.tick()
	commits := f.commits()
	if last := commits[len(commits)-1]; last.Batch != 2 || len(last.Segments) != 1 || last.Discontinuity {
		t.Fatalf("the batch after reconciliation = %+v", last)
	}

	// With no answer at all inside the limit, the number is burnt.
	g := newFixture(t)
	g.media("Arlen", 1, 3, video, keyframe)
	g.tick()
	g.media("Arlen", 1, 4, video, keyframe)
	g.mu.Lock()
	g.commitStatus = http.StatusBadGateway
	g.mu.Unlock()
	g.tick()
	g.now = g.now.Add(30 * time.Second)
	g.tick()
	if state, reason := g.viewState(); state != stateDropped || reason != "commit_unreconciled" {
		t.Fatalf("an unanswered batch after the limit: %s %s", state, reason)
	}
	g.mu.Lock()
	g.commitStatus = 0
	g.mu.Unlock()
	g.now = g.now.Add(time.Minute)
	g.media("Arlen", 1, 6, video, keyframe)
	g.tick()
	g.media("Arlen", 1, 7, video, keyframe)
	g.tick()
	commits = g.commits()
	if last := commits[len(commits)-1]; last.Batch == 1 || !last.Discontinuity {
		t.Fatalf("a later batch reused an unsettled number or hid the break: %+v", last)
	}
}

// A refusal that arrives late belongs to the run that sent the request.
func TestLateRefusalDoesNotStopANewerRun(t *testing.T) {
	f := newFixture(t)
	f.media("Arlen", 1, 3, video, keyframe)
	f.tick()
	f.publisher.mu.Lock()
	old := f.publisher.session
	f.publisher.mu.Unlock()
	f.now = f.now.Add(4 * time.Second)
	f.writeIntent("run-2", f.now.Add(time.Hour))
	f.tick()
	f.publisher.revoke(old, relayError{status: http.StatusGone, text: "late"})
	f.media("Arlen", 1, 4, video, keyframe)
	f.tick()
	f.media("Arlen", 1, 5, video, keyframe)
	f.tick()
	if !strings.HasPrefix(f.publisher.Report(), "run run-2") || len(f.hits("/v1/runs/run-2/generations/")) == 0 {
		t.Fatalf("the newer run was stopped by the old run's refusal: %s", f.publisher.Report())
	}
	// The refusal still ends the run it was for.
	sent := len(f.hits("/v1/runs/run-1/"))
	f.now = f.now.Add(4 * time.Second)
	f.writeIntent("run-1", f.now.Add(time.Hour))
	f.tick()
	if len(f.hits("/v1/runs/run-1/")) != sent || !strings.Contains(f.publisher.Report(), "revoked run run-1") {
		t.Fatalf("the refused run came back: %s", f.publisher.Report())
	}
}
