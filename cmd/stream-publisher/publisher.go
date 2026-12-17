package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Config holds everything the publisher is given. It has no way to send a
// command: the only director request it makes is GET StatusURL.
type Config struct {
	IntentPath string
	LiveRoot   string
	StatusURL  string // loopback only
	IngestURL  string // HTTPS, or loopback for tests
	Token      string

	Tick           time.Duration // local poll
	Heartbeat      time.Duration
	RequestTimeout time.Duration
	MaxBacklog     int           // segments a view may be behind before it is dropped
	MaxAge         time.Duration // oldest segment still worth sending
	Rejoin         time.Duration // how long a dropped view stays out
	MaxViewBitrate float64       // bits per second; 0 disables the check
	WorldStale     time.Duration // oldest recorder status still believed
	Settle         time.Duration // media this soon after entering the world is not sent
	Confirm        time.Duration // the recorder must still be in the world this long after a segment

	Slate *Slate // sent in place of a view that may not be shown; nil sends nothing

	// RunStatePath, when set, always holds one line saying whether the run is
	// live, offline or ended and why, rewritten on every change, so a run
	// that has stopped publishing is noticed from outside within a tick.
	RunStatePath string

	// Rotations names, for a source that cycles through bodies, every character
	// its recorder may show (source name, lower case, to character names). The
	// recorder must still be one of them and in the world.
	Rotations map[string][]string

	Client *http.Client
	Now    func() time.Time
	Log    func(format string, args ...any)
}

func (c *Config) defaults() {
	set := func(value *time.Duration, fallback time.Duration) {
		if *value <= 0 {
			*value = fallback
		}
	}
	set(&c.Tick, 500*time.Millisecond)
	set(&c.Heartbeat, 3*time.Second)
	set(&c.RequestTimeout, 4*time.Second)
	set(&c.MaxAge, 20*time.Second)
	set(&c.Rejoin, 30*time.Second)
	set(&c.WorldStale, 5*time.Second)
	set(&c.Settle, 6*time.Second)
	set(&c.Confirm, 3*time.Second)
	if c.MaxBacklog <= 0 {
		c.MaxBacklog = 6
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Log == nil {
		c.Log = func(string, ...any) {}
	}
	if c.Client == nil {
		c.Client = &http.Client{}
	}
	// A redirect could carry the publication token to another host.
	c.Client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
}

func loopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (c Config) validate() error {
	status, err := url.Parse(c.StatusURL)
	if err != nil || status.Scheme != "http" || !loopbackHost(status.Hostname()) || status.Path != "/api/status" || status.RawQuery != "" {
		return errors.New("--status must be http://<loopback>/api/status")
	}
	ingest, err := url.Parse(c.IngestURL)
	if err != nil || ingest.Host == "" || ingest.User != nil || ingest.RawQuery != "" || ingest.Fragment != "" ||
		!(ingest.Scheme == "https" || ingest.Scheme == "http" && loopbackHost(ingest.Hostname())) {
		return errors.New("--ingest must be an https:// URL without credentials or query")
	}
	if len(c.Token) < 16 || len(c.Token) > 512 || strings.ContainsAny(c.Token, " \t\r\n") {
		return errors.New("the publication token must be 16 to 512 characters without spaces")
	}
	info, err := os.Stat(c.LiveRoot)
	if err != nil || !info.IsDir() {
		return errors.New("--live-root must be the director's live directory")
	}
	return nil
}

// sourceRow is the only part of the director's status the publisher reads.
// Ports, reasons and clip details are never decoded, so they cannot be
// forwarded. The spool path is used locally to find the recorder's own
// status and is never sent.
type sourceRow struct {
	Name  string  `json:"name"`
	Live  bool    `json:"live"`
	Score float64 `json:"score"`
	Tap   struct {
		State string `json:"state"`
		Spool string `json:"spool"`
	} `json:"tap"`
}

// inWorld reports whether the recorder behind a view currently states that
// its client is in the world, since when, and when it last said so.
//
// The signal is the recorder's own recording-status.json, found through the
// spool the director is tapping (origin.json names the recorder's work
// directory). The recorder writes phase "recording" only after its viewer
// client has attached to the world and a decoded frame has passed its
// world-and-camera checkpoint, and rewrites it every second for as long as
// the viewer has not disconnected, the feed has not ended and no child
// process has exited. Every earlier phase (starting, awaiting the world
// bootstrap, login, framing) and every later one (stopping, stopped,
// failed) is not in the world. A missing, unreadable, mismatched or stale
// status is unknown, which is also not in the world.
func (p *Publisher) inWorld(row sourceRow, now time.Time) (since, confirmed time.Time, reason string) {
	if !filepath.IsAbs(row.Tap.Spool) {
		return since, confirmed, "world_signal_missing"
	}
	encoded, _, err := readRegular(filepath.Join(row.Tap.Spool, "origin.json"), 64<<10)
	var origin struct {
		Work string `json:"work"`
	}
	if err != nil || json.Unmarshal(encoded, &origin) != nil || !filepath.IsAbs(origin.Work) {
		return since, confirmed, "world_signal_missing"
	}
	encoded, _, err = readRegular(filepath.Join(origin.Work, "recording-status.json"), 1<<20)
	var status struct {
		At        float64 `json:"at"`
		Character string  `json:"character"`
		Phase     string  `json:"phase"`
		Started   float64 `json:"recordingStartedAt"`
	}
	if err != nil || json.Unmarshal(encoded, &status) != nil || !p.showsSource(row.Name, status.Character) {
		return since, confirmed, "world_signal_missing"
	}
	if status.Phase != "recording" || status.Started <= 0 {
		return since, confirmed, "not_in_world"
	}
	unix := func(seconds float64) time.Time { return time.Unix(0, int64(seconds*1e9)) }
	since, confirmed = unix(status.Started), unix(status.At)
	if age := now.Sub(confirmed); age > p.cfg.WorldStale || age < -2*time.Second || since.After(confirmed) {
		return since, confirmed, "world_signal_stale"
	}
	return since, confirmed, ""
}

// showsSource reports whether a recorder showing character may stand for the
// named source: the source itself, or one of its configured rotation.
func (p *Publisher) showsSource(source, character string) bool {
	if character == "" {
		return false
	}
	if strings.EqualFold(character, source) {
		return true
	}
	for _, member := range p.cfg.Rotations[strings.ToLower(source)] {
		if strings.EqualFold(character, member) {
			return true
		}
	}
	return false
}

const (
	stateWaiting    = "waiting"
	statePublishing = "publishing"
	stateDropped    = "dropped"
	stateRefused    = "refused"
)

type viewState struct {
	view IntentView

	mu          sync.Mutex
	busy        bool
	state       string
	reason      string
	priority    int
	batch       uint64 // last batch the relay accepted
	allocated   uint64 // last batch number ever used, accepted or not
	pending     *pendingCommit
	watermarked bool
	epoch       int
	last        int64 // sequence of the last committed segment
	initSent    string
	gap         bool // the next batch does not continue the previous one
	until       time.Time

	slate         bool // the last batch committed was slate
	slateNext     time.Time
	slateIndex    int
	slateSent     map[string]bool
	slateMismatch bool
}

type session struct {
	intent     Intent
	generation string
	views      []*viewState
	heartbeat  uint64
}

// Publisher copies approved, completed live objects to the relay.
type Publisher struct {
	cfg Config

	mu       sync.Mutex
	session  *session
	latched  map[string]bool // run ids the relay refused; nothing is sent for them again
	offline  string          // why nothing is being published
	run      string          // the run id of the intent last read
	retryAt  time.Time
	lastBeat time.Time
	steps    sync.WaitGroup
	// used holds the highest batch number ever used per generation and
	// view, so a session opened again on the same generation continues
	// the numbering instead of starting over.
	used map[string]uint64
}

func NewPublisher(cfg Config) (*Publisher, error) {
	cfg.defaults()
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return &Publisher{cfg: cfg, offline: "starting", latched: map[string]bool{}, used: map[string]uint64{}}, nil
}

// Run publishes until the context ends, then asks the relay for a normal end.
func (p *Publisher) Run(ctx context.Context) {
	ticker := time.NewTicker(p.cfg.Tick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			p.steps.Wait()
			p.end()
			p.mu.Lock()
			if p.offline == "" {
				p.writeRunState("ended", "the publisher stopped")
			}
			p.mu.Unlock()
			return
		case <-ticker.C:
			p.Tick(ctx)
			if p.cfg.Now().Sub(p.lastBeat) >= p.cfg.Heartbeat {
				p.lastBeat = p.cfg.Now()
				go p.Heartbeat(ctx)
			}
		}
	}
}

func (p *Publisher) goOffline(reason string) {
	if p.offline != reason {
		p.cfg.Log("offline: %s", reason)
		state := "offline"
		if p.latched[p.run] {
			state = "ended"
		}
		p.writeRunState(state, reason)
	}
	p.offline, p.session = reason, nil
}

// writeRunState replaces the run-state file with one line. A failure to
// write it is logged and does not affect publishing.
func (p *Publisher) writeRunState(state, detail string) {
	if p.cfg.RunStatePath == "" {
		return
	}
	run := p.run
	if run == "" {
		run = "-"
	}
	line := fmt.Sprintf("%s run %s %s: %s\n", p.cfg.Now().Format(time.RFC3339), run, state, strings.ReplaceAll(detail, "\n", " "))
	temporary := p.cfg.RunStatePath + ".tmp"
	if err := os.WriteFile(temporary, []byte(line), 0o644); err != nil {
		p.cfg.Log("run state: %v", err)
		return
	}
	if err := os.Rename(temporary, p.cfg.RunStatePath); err != nil {
		p.cfg.Log("run state: %v", err)
	}
}

// Tick reads the intent and status and starts at most one step per view.
// A view whose previous step is still running is left alone, so slow
// uploads show up as backlog and drop the view instead of queueing work.
func (p *Publisher) Tick(ctx context.Context) {
	now := p.cfg.Now()
	intent, err := LoadIntent(p.cfg.IntentPath, now)
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		p.goOffline(err.Error())
		return
	}
	p.run = intent.RunID
	if p.latched[intent.RunID] {
		p.goOffline("the relay revoked run " + intent.RunID + "; a new run id is required")
		return
	}
	if p.session == nil || p.session.intent.digest != intent.digest {
		p.session = nil
		if now.Before(p.retryAt) {
			return
		}
		p.retryAt = now.Add(p.cfg.Heartbeat)
		opened, err := p.open(ctx, intent)
		if err != nil {
			p.goOffline("relay session: " + err.Error())
			return
		}
		p.session, p.offline = opened, ""
		p.cfg.Log("run %s accepted by the relay with %d views", intent.RunID, len(opened.views))
		p.writeRunState("live", fmt.Sprintf("accepted by the relay with %d views", len(opened.views)))
	}
	rows, err := p.status(ctx)
	if err != nil {
		p.cfg.Log("director status: %v", err)
		return // nothing is uploaded on a tick without a status
	}
	current := p.session
	for _, view := range current.views {
		view.mu.Lock()
		start := !view.busy
		view.busy = view.busy || start
		view.mu.Unlock()
		if !start {
			continue
		}
		row, found := rows[strings.ToLower(view.view.Source)]
		p.steps.Add(1)
		go func(view *viewState) {
			defer p.steps.Done()
			defer func() {
				view.mu.Lock()
				view.busy = false
				view.mu.Unlock()
			}()
			if !p.reconcile(ctx, current, view) {
				return
			}
			p.step(ctx, current, view, row, found)
			p.slateStep(ctx, current, view, filepath.Join(p.cfg.LiveRoot, filepath.Base(view.view.Source)))
		}(view)
	}
}

func (p *Publisher) status(ctx context.Context) (map[string]sourceRow, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, p.cfg.StatusURL, nil)
	if err != nil {
		return nil, err
	}
	response, err := p.cfg.Client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", response.StatusCode)
	}
	var decoded struct {
		Streams []sourceRow `json:"streams"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 4<<20)).Decode(&decoded); err != nil {
		return nil, err
	}
	rows := map[string]sourceRow{}
	for _, row := range decoded.Streams {
		rows[strings.ToLower(row.Name)] = row
	}
	return rows, nil
}

func (v *viewState) set(state, reason string) {
	v.mu.Lock()
	v.state, v.reason = state, reason
	v.mu.Unlock()
}

func (p *Publisher) drop(view *viewState, reason string) {
	p.cfg.Log("view %s dropped: %s", view.view.ID, reason)
	view.mu.Lock()
	view.state, view.reason = stateDropped, reason
	view.watermarked, view.initSent, view.gap = false, "", true
	view.until = p.cfg.Now().Add(p.cfg.Rejoin)
	view.mu.Unlock()
}

func objectName(data []byte, extension string) (string, string) {
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	return digest[:32] + extension, digest
}

type committedObject struct {
	Name       string `json:"name"`
	SHA256     string `json:"sha256"`
	Bytes      int    `json:"bytes"`
	DurationMs int    `json:"durationMs,omitempty"`
}

type commitRequest struct {
	SchemaVersion int               `json:"schemaVersion"`
	Batch         uint64            `json:"batch"`
	Discontinuity bool              `json:"discontinuity"`
	Slate         bool              `json:"slate"`
	Priority      int               `json:"priority"`
	Init          committedObject   `json:"init"`
	Segments      []committedObject `json:"segments"`
}

// step moves one view forward by at most MaxBacklog segments.
func (p *Publisher) step(ctx context.Context, current *session, view *viewState, row sourceRow, found bool) {
	now := p.cfg.Now()
	view.mu.Lock()
	waiting := view.state == stateDropped && now.Before(view.until)
	view.priority = int(math.Max(0, math.Min(1000, math.Round(row.Score))))
	view.mu.Unlock()
	if waiting {
		return
	}
	reset := func(state, reason string) {
		view.mu.Lock()
		view.state, view.reason, view.watermarked, view.initSent, view.gap = state, reason, false, "", true
		view.mu.Unlock()
	}
	switch {
	case !found:
		reset(stateWaiting, "source_missing")
		return
	case !row.Live || row.Tap.State != "live":
		reset(stateWaiting, "source_not_live")
		return
	}
	since, confirmed, unsafe := p.inWorld(row, now)
	if unsafe != "" {
		reset(stateRefused, unsafe)
		return
	}
	directory := filepath.Join(p.cfg.LiveRoot, row.Name)
	if info, err := os.Lstat(directory); err != nil || !info.IsDir() || filepath.Base(row.Name) != row.Name {
		reset(stateWaiting, "live_directory_missing")
		return
	}
	encoded, _, err := readRegular(filepath.Join(directory, "index.m3u8"), maxPlaylistBytes)
	if err != nil {
		reset(stateWaiting, "playlist_missing")
		return
	}
	list, err := ParsePlaylist(encoded)
	if err != nil {
		p.drop(view, "playlist_rejected")
		p.cfg.Log("view %s: %v", view.view.ID, err)
		return
	}
	if len(list.Segments) == 0 {
		return
	}
	newest := list.Segments[len(list.Segments)-1].Sequence
	if !view.watermarked || view.epoch != list.Epoch {
		// Whatever was already in the buffer when publishing became
		// possible is history and is never sent.
		view.mu.Lock()
		view.watermarked, view.epoch, view.last, view.initSent, view.gap = true, list.Epoch, newest, "", true
		if view.state != statePublishing {
			view.state, view.reason = stateWaiting, "awaiting_new_media"
		}
		view.mu.Unlock()
		return
	}
	var pending []Segment
	for _, segment := range list.Segments {
		if segment.Sequence > view.last {
			pending = append(pending, segment)
		}
	}
	switch {
	case len(pending) == 0:
		return
	case pending[0].Sequence != view.last+1:
		p.drop(view, "gap")
		return
	case len(pending) > p.cfg.MaxBacklog:
		p.drop(view, "backlog")
		return
	}
	deadline, cancel := context.WithTimeout(ctx, time.Duration(len(pending)+2)*p.cfg.RequestTimeout)
	defer cancel()
	base := "/views/" + view.view.ID
	initData, err := readObject(directory, list.Init, maxInitBytes)
	if err != nil {
		p.drop(view, "init_unreadable")
		return
	}
	tracks, err := InspectInit(initData)
	if err != nil {
		p.drop(view, "init_rejected")
		p.cfg.Log("view %s: %v", view.view.ID, err)
		return
	}
	initName, initDigest := objectName(initData, ".mp4")
	var sent int64
	commit := commitRequest{SchemaVersion: 1, Batch: view.allocated + 1, Discontinuity: view.gap, Priority: view.priority,
		Init: committedObject{Name: initName, SHA256: initDigest, Bytes: len(initData)}}
	initPending := view.initSent != initName
	for _, segment := range pending {
		if len(commit.Segments) == maxCommitSegments {
			break // the rest goes in the next batch
		}
		info, err := os.Lstat(filepath.Join(directory, segment.Name))
		if err != nil || now.Sub(info.ModTime()) > p.cfg.MaxAge {
			p.drop(view, "stale_media")
			return
		}
		// A segment is finished at its modification time, so its frames
		// are no newer than that. Frames from before the client was
		// settled in the world are never sent, and a segment is sent only
		// once the recorder has confirmed, later than the segment, that
		// the client was still in the world.
		finished := info.ModTime()
		if started := finished.Add(-time.Duration(segment.Duration * float64(time.Second))); started.Before(since.Add(p.cfg.Settle)) {
			if len(commit.Segments) > 0 {
				break
			}
			view.mu.Lock()
			view.last, view.gap = segment.Sequence, true
			view.mu.Unlock()
			continue
		}
		if confirmed.Sub(finished) < p.cfg.Confirm {
			break
		}
		sent = segment.Sequence
		data, err := readObject(directory, segment.Name, maxSegmentBytes)
		if err != nil {
			p.drop(view, "segment_unreadable")
			return
		}
		if err := InspectSegment(data, tracks); err != nil {
			p.drop(view, "segment_rejected")
			p.cfg.Log("view %s %s: %v", view.view.ID, segment.Name, err)
			return
		}
		if p.cfg.MaxViewBitrate > 0 && float64(len(data))*8/segment.Duration > p.cfg.MaxViewBitrate {
			p.drop(view, "bitrate_over_limit")
			return
		}
		if initPending {
			if err := p.put(deadline, current, base+"/objects/"+initName, "video/mp4", initData, initDigest); err != nil {
				p.failed(current, view, err)
				return
			}
			initPending = false
		}
		name, digest := objectName(data, ".m4s")
		if err := p.put(deadline, current, base+"/objects/"+name, "video/iso.segment", data, digest); err != nil {
			p.failed(current, view, err)
			return
		}
		commit.Segments = append(commit.Segments, committedObject{Name: name, SHA256: digest, Bytes: len(data),
			DurationMs: int(math.Round(segment.Duration * 1000))})
	}
	if len(commit.Segments) == 0 {
		return
	}
	p.commit(deadline, current, view, commit, func() {
		view.state, view.reason, view.gap, view.slate = statePublishing, "", false, false
		view.last, view.initSent = sent, initName
	})
}

// maxCommitSegments is the most segments the relay accepts in one batch.
const maxCommitSegments = 4

// pendingCommit is a batch whose result is not known yet. Its number and
// its exact bytes belong together for good: the same bytes are retried
// until the relay answers, and the number is never given to other media.
type pendingCommit struct {
	batch   uint64
	body    []byte
	first   time.Time
	applied func() // run with the view locked once the relay has accepted the batch
}

func terminal(err error) bool {
	var refused relayError
	return errors.As(err, &refused) && (refused.status == 401 || refused.status == 403 || refused.status == 410)
}

// commit allocates the batch number and sends the batch.
func (p *Publisher) commit(ctx context.Context, current *session, view *viewState, request commitRequest, applied func()) bool {
	body, _ := json.Marshal(request)
	p.mu.Lock()
	p.used[current.generation+"/"+view.view.ID] = request.Batch
	p.mu.Unlock()
	view.mu.Lock()
	view.allocated = request.Batch
	view.pending = &pendingCommit{batch: request.Batch, body: body, first: p.cfg.Now(), applied: applied}
	view.mu.Unlock()
	return p.reconcile(ctx, current, view)
}

// reconcile settles the view's pending batch and reports whether the view
// is free for new work. An accepted batch is applied. A batch the relay
// answers with a plain refusal is over. A batch with no answer is sent
// again unchanged, which the relay treats as the same batch, and while it
// is unsettled nothing else is committed for the view. If no answer comes
// within MaxAge the publisher stops trying and cannot say whether the
// relay holds it: the number stays used, the view is dropped, and the next
// batch carries a higher number and a discontinuity, so the missing number
// is visible to the relay instead of being papered over.
func (p *Publisher) reconcile(ctx context.Context, current *session, view *viewState) bool {
	view.mu.Lock()
	pending := view.pending
	view.mu.Unlock()
	if pending == nil {
		return true
	}
	if !p.active(current) {
		return false
	}
	err := p.send(ctx, http.MethodPost, current.path("/views/"+view.view.ID+"/commit"), "application/json", pending.body, "", nil)
	var answered relayError
	switch {
	case err == nil:
		view.mu.Lock()
		pending.applied()
		view.batch, view.pending = pending.batch, nil
		view.mu.Unlock()
		return true
	case terminal(err):
		p.revoke(current, err)
	case errors.As(err, &answered) && answered.status >= 400 && answered.status < 500:
		view.mu.Lock()
		view.pending = nil
		view.mu.Unlock()
		p.drop(view, "commit_rejected")
		p.cfg.Log("view %s batch %d: %v", view.view.ID, pending.batch, err)
	case p.cfg.Now().Sub(pending.first) > p.cfg.MaxAge:
		view.mu.Lock()
		view.pending = nil
		view.mu.Unlock()
		p.drop(view, "commit_unreconciled")
		p.cfg.Log("view %s batch %d: no answer in %s; its number is not reused", view.view.ID, pending.batch, p.cfg.MaxAge)
	}
	return false
}

type relayError struct {
	status int
	text   string
}

func (e relayError) Error() string { return fmt.Sprintf("relay answered %d %s", e.status, e.text) }

// failed drops the view. A refusal of the credentials or of the generation
// ends the whole run: the publisher never retries its way back in.
func (p *Publisher) failed(current *session, view *viewState, err error) {
	if terminal(err) {
		p.revoke(current, err)
	}
	p.drop(view, "upload_failed")
	p.cfg.Log("view %s: %v", view.view.ID, err)
}

// revoke ends the run whose request was refused, and only that run. The
// refusal belongs to the session that sent the request: an answer that
// arrives after a newer run has started latches the old run id and leaves
// the newer session alone.
func (p *Publisher) revoke(origin *session, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	run := origin.intent.RunID
	p.latched[run] = true
	if p.session == origin || p.session != nil && p.session.intent.RunID == run {
		p.goOffline("the relay refused run " + run + ": " + err.Error())
	} else {
		p.cfg.Log("late refusal for ended run %s: %v", run, err)
	}
}

var generationPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{16,64}$`)

func (s *session) path(rest string) string {
	return "/v1/runs/" + s.intent.RunID + "/generations/" + s.generation + rest
}

func (p *Publisher) active(current *session) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.session == current
}

var errSessionEnded = errors.New("the session ended")

func (p *Publisher) put(ctx context.Context, current *session, path, kind string, data []byte, digest string) error {
	if !p.active(current) {
		return errSessionEnded
	}
	return p.send(ctx, http.MethodPut, current.path(path), kind, data, digest, nil)
}

func (p *Publisher) send(ctx context.Context, method, path, kind string, body []byte, digest string, into any) error {
	ctx, cancel := context.WithTimeout(ctx, p.cfg.RequestTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(p.cfg.IngestURL, "/")+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+p.cfg.Token)
	request.Header.Set("Content-Type", kind)
	if digest != "" {
		request.Header.Set("X-Content-SHA256", digest)
	}
	response, err := p.cfg.Client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return relayError{status: response.StatusCode, text: strings.TrimSpace(string(answer[:min(len(answer), 200)]))}
	}
	if into != nil {
		return json.Unmarshal(answer, into)
	}
	return nil
}

type sessionRequest struct {
	SchemaVersion int           `json:"schemaVersion"`
	RunID         string        `json:"runId"`
	Kind          string        `json:"kind"`
	Title         string        `json:"title"`
	StartedAt     string        `json:"startedAt"`
	ExpiresAt     string        `json:"expiresAt,omitempty"`
	Audience      string        `json:"audience"`
	DelaySeconds  int           `json:"delaySeconds"`
	Views         []sessionView `json:"views"`
}

type sessionView struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// open asks the relay for a generation. The relay, not the publisher,
// decides whether this run is armed; a refusal latches the run off.
func (p *Publisher) open(ctx context.Context, intent Intent) (*session, error) {
	request := sessionRequest{SchemaVersion: 1, RunID: intent.RunID, Kind: intent.Kind, Title: intent.Title,
		StartedAt: intent.StartedAt.UTC().Format(time.RFC3339Nano),
		Audience:  intent.Audience, DelaySeconds: intent.DelaySeconds}
	if intent.ExpiresAt != nil {
		request.ExpiresAt = intent.ExpiresAt.UTC().Format(time.RFC3339Nano)
	}
	opened := &session{intent: intent}
	for _, view := range intent.Views {
		request.Views = append(request.Views, sessionView{ID: view.ID, Label: view.Label})
		opened.views = append(opened.views, &viewState{view: view, state: stateWaiting, reason: "awaiting_new_media"})
	}
	body, _ := json.Marshal(request)
	var answer struct {
		Generation string `json:"generation"`
	}
	err := p.send(ctx, http.MethodPost, "/v1/runs/"+intent.RunID+"/session", "application/json", body, "", &answer)
	var refused relayError
	if errors.As(err, &refused) && (refused.status == 401 || refused.status == 403 || refused.status == 410) {
		p.latched[intent.RunID] = true
	}
	if err != nil {
		return nil, err
	}
	if !generationPattern.MatchString(answer.Generation) {
		return nil, errors.New("the relay returned no usable generation")
	}
	opened.generation = answer.Generation
	for _, view := range opened.views {
		view.allocated = p.used[opened.generation+"/"+view.view.ID]
		view.batch = view.allocated
	}
	return opened, nil
}

type beatView struct {
	ID       string `json:"id"`
	State    string `json:"state"`
	Slate    bool   `json:"slate"`
	Reason   string `json:"reason,omitempty"`
	Priority int    `json:"priority"`
	Batch    uint64 `json:"batch"`
}

type beat struct {
	SchemaVersion int        `json:"schemaVersion"`
	Sequence      uint64     `json:"sequence"`
	Views         []beatView `json:"views"`
}

func (p *Publisher) snapshot() (*session, beat) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.session == nil {
		return nil, beat{}
	}
	p.session.heartbeat++
	out := beat{SchemaVersion: 1, Sequence: p.session.heartbeat}
	for _, view := range p.session.views {
		view.mu.Lock()
		out.Views = append(out.Views, beatView{ID: view.view.ID, State: view.state, Slate: view.slate, Reason: view.reason,
			Priority: view.priority, Batch: view.batch})
		view.mu.Unlock()
	}
	return p.session, out
}

// Heartbeat tells the relay the publisher is alive and which views it is
// still feeding. With no session nothing is sent and the relay's lease runs out.
func (p *Publisher) Heartbeat(ctx context.Context) {
	current, out := p.snapshot()
	if current == nil {
		return
	}
	body, _ := json.Marshal(out)
	err := p.send(ctx, http.MethodPost, current.path("/heartbeat"), "application/json", body, "", nil)
	if terminal(err) {
		p.revoke(current, err)
	} else if err != nil {
		p.cfg.Log("heartbeat: %v", err)
	}
}

// end offers the relay a normal end naming the last batch it already holds
// for each view. It sends no media and is not retried.
func (p *Publisher) end() {
	current, out := p.snapshot()
	if current == nil {
		return
	}
	body, _ := json.Marshal(out)
	if err := p.send(context.Background(), http.MethodPost, current.path("/end"), "application/json", body, "", nil); err != nil {
		p.cfg.Log("end: %v", err)
	}
}

// Report is the publisher's own local summary for its log.
func (p *Publisher) Report() string {
	current, out := p.snapshot()
	if current == nil {
		p.mu.Lock()
		defer p.mu.Unlock()
		return "offline: " + p.offline
	}
	parts := []string{"run " + current.intent.RunID}
	for _, view := range out.Views {
		parts = append(parts, fmt.Sprintf("%s=%s%s", view.ID, view.State, map[bool]string{true: "(" + view.Reason + ")"}[view.Reason != ""]))
	}
	return strings.Join(parts, " ")
}
