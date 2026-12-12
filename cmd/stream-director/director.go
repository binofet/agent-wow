package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// RosterRow is the part of a fleet roster the director uses.
type RosterRow struct {
	Name    string `json:"name"`
	Faction string `json:"faction"`
	Class   string `json:"class"`
	GUID    string `json:"guid"`
	RPCPort int    `json:"rpcPort"`
}

func loadRoster(path string, only []string) ([]RosterRow, error) {
	encoded, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var document struct {
		Rows []RosterRow `json:"rows"`
	}
	if err := json.Unmarshal(encoded, &document); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	wanted := map[string]bool{}
	for _, name := range only {
		wanted[strings.ToLower(name)] = true
	}
	var rows []RosterRow
	seen := map[string]bool{}
	for _, row := range document.Rows {
		key := strings.ToLower(row.Name)
		if row.Name == "" || row.RPCPort <= 0 || seen[key] || !safeName.MatchString(row.Name) {
			return nil, fmt.Errorf("%s: every row needs a unique plain name and an rpcPort", path)
		}
		seen[key] = true
		if len(wanted) == 0 || wanted[key] {
			rows = append(rows, row)
		}
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("%s: no matching characters", path)
	}
	return rows, nil
}

type managed struct {
	row      RosterRow
	tap      *Tap
	buffer   *LiveBuffer
	sel      Stream
	observed bool
	note     string // the last thing that went wrong for this stream
}

type Director struct {
	mu       sync.Mutex
	rules    *Rules
	streams  []*managed
	client   *http.Client
	started  time.Time
	lastTick time.Time
	now      func() time.Time
}

func NewDirector(rows []RosterRow, rules *Rules, spoolRoot, liveRoot, clipRoot, ffmpeg, libPath string) *Director {
	director := &Director{rules: rules, client: &http.Client{Timeout: 3 * time.Second}, started: time.Now(), now: time.Now}
	ledger := &Ledger{path: filepath.Join(clipRoot, "ledger.ndjson")}
	for _, row := range rows {
		key := strings.ToLower(row.Name)
		live := filepath.Join(liveRoot, row.Name)
		director.streams = append(director.streams, &managed{row: row,
			tap:    &Tap{Name: row.Name, SpoolRoot: filepath.Join(spoolRoot, key), LiveDir: live, FFmpeg: ffmpeg, LibPath: libPath},
			buffer: &LiveBuffer{Name: row.Name, LiveDir: live, ClipRoot: clipRoot, Ledger: ledger},
			sel:    Stream{Name: row.Name, Mode: ModeAuto}})
	}
	return director
}

// Run taps every stream and makes a recording decision each PollSeconds until
// the context ends, then closes every open clip.
func (d *Director) Run(ctx context.Context) {
	var taps sync.WaitGroup
	for _, stream := range d.streams {
		taps.Add(2)
		go func() { defer taps.Done(); stream.tap.Run(ctx) }()
		go func() {
			defer taps.Done()
			ticker := time.NewTicker(400 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case now := <-ticker.C:
					stream.buffer.Poll(now)
				}
			}
		}()
	}
	for ctx.Err() == nil {
		d.Tick(ctx)
		d.mu.Lock()
		wait := seconds(d.rules.Settings.PollSeconds)
		d.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
	taps.Wait()
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, stream := range d.streams {
		stream.buffer.StopClip(d.now(), "director_stopped")
		stream.sel.Recording = false
	}
}

// Tick observes, scores and applies one round of start/stop decisions.
func (d *Director) Tick(ctx context.Context) {
	agents := d.observe(ctx)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.rules.Reload()
	settings := d.rules.Settings
	now := d.now()
	scores := d.rules.Score(now, agents)
	elapsed := now.Sub(d.lastTick)
	if d.lastTick.IsZero() {
		elapsed = 0
	}
	d.lastTick = now
	selection := make([]*Stream, len(d.streams))
	for index, stream := range d.streams {
		stream.observed = agents[index].Encounter != nil || agents[index].Status != nil
		stream.sel.Live = stream.buffer.Live(now, seconds(settings.LiveGoneSeconds))
		stream.sel.Lost = !stream.buffer.Live(now, seconds(settings.LostSeconds))
		d.syncClip(stream)
		scored := scores[stream.row.Name]
		stream.sel.Observe(now, elapsed, scored.Score, scored.Reason, settings)
		selection[index] = &stream.sel
	}
	byName := map[string]*managed{}
	for _, stream := range d.streams {
		byName[stream.row.Name] = stream
	}
	for _, action := range Decide(now, selection, settings) {
		stream := byName[action.Name]
		if action.Start {
			d.startClip(stream, now, action.Trigger, settings.PrerollSeconds)
		} else {
			stream.buffer.StopClip(now, action.Reason)
		}
	}
	if settings.MaxClipSeconds > 0 {
		for _, stream := range d.streams {
			if entry, open, _ := stream.buffer.Clip(); open && entry.Seconds >= settings.MaxClipSeconds {
				stream.buffer.StopClip(now, "max_length")
				trigger := stream.sel.Trigger
				if !strings.HasPrefix(trigger, "continued: ") {
					trigger = "continued: " + trigger
				}
				since := stream.sel.RecSince
				d.startClip(stream, now, trigger, 0)
				stream.sel.RecSince = since // One recording in several files.
			}
		}
	}
}

// syncClip notices a clip that ended by itself, for example because the live
// muxer restarted, so the selection can start a fresh one.
func (d *Director) syncClip(stream *managed) {
	_, open, lost := stream.buffer.Clip()
	if stream.sel.Recording && !open {
		stream.sel.Recording = false
		if lost != "" {
			stream.note = "clip ended: " + lost
		}
	}
}

func (d *Director) startClip(stream *managed, now time.Time, trigger string, preroll float64) {
	if _, err := stream.buffer.StartClip(now, trigger, preroll); err != nil {
		stream.sel.Recording = false
		stream.note = err.Error()
		return
	}
	stream.sel.Recording, stream.sel.Trigger = true, trigger
	if stream.sel.RecSince.IsZero() || !stream.sel.RecSince.Equal(now) {
		stream.sel.RecSince = now
	}
	stream.note = ""
}

// Control applies an operator's one-line command to a named character.
func (d *Director) Control(action, name string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var stream *managed
	for _, candidate := range d.streams {
		if strings.EqualFold(candidate.row.Name, name) {
			stream = candidate
		}
	}
	if stream == nil {
		return "", fmt.Errorf("no character named %q", name)
	}
	now, settings := d.now(), d.rules.Settings
	d.syncClip(stream)
	live := stream.buffer.Live(now, seconds(settings.LiveGoneSeconds))
	begin := func(trigger string) (string, error) {
		if stream.sel.Recording {
			return stream.row.Name + " is already recording; it is now kept (" + trigger + ")", nil
		}
		if !live {
			return "", fmt.Errorf("%s has no live view to record (%s)", stream.row.Name, stream.tap.Status().State)
		}
		d.startClip(stream, now, trigger, settings.PrerollSeconds)
		if !stream.sel.Recording {
			return "", fmt.Errorf("%s: %s", stream.row.Name, stream.note)
		}
		entry, _, _ := stream.buffer.Clip()
		return "recording " + stream.row.Name + " to " + entry.File, nil
	}
	switch action {
	case "start":
		stream.sel.HoldUntil, stream.sel.ManualUntil = time.Time{}, now.Add(seconds(settings.ManualSeconds))
		return begin("manual")
	case "pin":
		stream.sel.Mode, stream.sel.HoldUntil = ModePinned, time.Time{}
		return begin("pinned")
	case "stop":
		stream.sel.Mode, stream.sel.ManualUntil = ModeAuto, time.Time{}
		stream.sel.HoldUntil = now.Add(seconds(settings.HoldSeconds))
		stream.sel.Recording = false
		if entry, stopped := stream.buffer.StopClip(now, "manual_stop"); stopped {
			return fmt.Sprintf("stopped %s: %s (%.0f s, %s)", stream.row.Name, entry.File, entry.Seconds, humanBytes(entry.Bytes)), nil
		}
		return stream.row.Name + " was not recording; the director leaves it alone for " +
			seconds(settings.HoldSeconds).String(), nil
	case "unpin", "auto":
		stream.sel.Mode, stream.sel.HoldUntil, stream.sel.ManualUntil = ModeAuto, time.Time{}, time.Time{}
		return stream.row.Name + " is back under the director's rules", nil
	}
	return "", fmt.Errorf("unknown action %q (start, stop, pin, unpin, auto)", action)
}

// observe asks every client for its public observations in parallel. Clients
// are only read: the director never sends a gameplay request.
func (d *Director) observe(ctx context.Context) []Agent {
	agents := make([]Agent, len(d.streams))
	var wait sync.WaitGroup
	for index, stream := range d.streams {
		row := stream.row
		agents[index] = Agent{Name: row.Name, Faction: row.Faction, Class: row.Class, GUID: row.GUID, Port: row.RPCPort}
		for _, call := range []struct {
			method string
			into   *any
		}{{"buddy-actions.status", &agents[index].Status},
			{"buddy-actions.encounter_observation", &agents[index].Encounter},
			{"buddy-battleground.state", &agents[index].Battleground}} {
			wait.Add(1)
			go func() {
				defer wait.Done()
				*call.into = d.rpc(ctx, row.RPCPort, call.method)
			}()
		}
	}
	wait.Wait()
	return agents
}

func (d *Director) rpc(ctx context.Context, port int, method string) any {
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": map[string]any{}})
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/rpc", port), bytes.NewReader(body))
	if err != nil {
		return nil
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := d.client.Do(request)
	if err != nil {
		return nil
	}
	defer response.Body.Close()
	var reply struct {
		Result any `json:"result"`
	}
	if response.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(response.Body, 16<<20)).Decode(&reply) != nil {
		return nil
	}
	return reply.Result
}

type StreamStatus struct {
	Name        string    `json:"name"`
	Faction     string    `json:"faction"`
	Class       string    `json:"class"`
	Port        int       `json:"port"`
	Observed    bool      `json:"observed"`
	Live        bool      `json:"live"`
	Tap         TapStatus `json:"tap"`
	Buffered    float64   `json:"bufferedSeconds"`
	Score       float64   `json:"score"`
	Raw         float64   `json:"rawScore"`
	Reason      string    `json:"reason"`
	Mode        Mode      `json:"mode"`
	HeldSeconds float64   `json:"heldSeconds,omitempty"`
	Recording   bool      `json:"recording"`
	Trigger     string    `json:"trigger,omitempty"`
	ClipFile    string    `json:"clipFile,omitempty"`
	ClipSeconds float64   `json:"clipSeconds,omitempty"`
	ClipBytes   int64     `json:"clipBytes,omitempty"`
	Note        string    `json:"note,omitempty"`
}

type Status struct {
	Uptime       float64        `json:"uptimeSeconds"`
	Live         int            `json:"live"`
	Recording    int            `json:"recording"`
	BytesWritten int64          `json:"bytesWritten"`
	BytesPerHour float64        `json:"bytesPerHour"`
	RulesFile    string         `json:"rulesFile"`
	RulesLoaded  string         `json:"rulesLoaded"`
	RulesError   string         `json:"rulesError,omitempty"`
	Settings     Settings       `json:"settings"`
	Streams      []StreamStatus `json:"streams"`
}

func (d *Director) Status() Status {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	status := Status{Uptime: now.Sub(d.started).Seconds(), RulesFile: d.rules.path,
		RulesLoaded: d.rules.LoadedAt.UTC().Format(time.RFC3339), RulesError: d.rules.Error, Settings: d.rules.Settings}
	for _, stream := range d.streams {
		row := StreamStatus{Name: stream.row.Name, Faction: stream.row.Faction, Class: stream.row.Class,
			Port: stream.row.RPCPort, Observed: stream.observed, Tap: stream.tap.Status(),
			Live:     stream.buffer.Live(now, seconds(d.rules.Settings.LiveGoneSeconds)),
			Buffered: stream.buffer.BufferedSeconds(), Score: stream.sel.Score, Raw: stream.sel.Raw,
			Reason: stream.sel.Reason, Mode: stream.sel.Mode, Note: stream.note}
		if now.Before(stream.sel.HoldUntil) {
			row.HeldSeconds = stream.sel.HoldUntil.Sub(now).Seconds()
		}
		if entry, open, _ := stream.buffer.Clip(); open {
			row.Recording, row.Trigger = true, entry.Trigger
			row.ClipFile, row.ClipSeconds, row.ClipBytes = entry.File, entry.Seconds, entry.Bytes
			status.Recording++
		}
		if row.Live {
			status.Live++
		}
		status.BytesWritten += stream.buffer.Written()
		status.Streams = append(status.Streams, row)
	}
	if status.Uptime > 0 {
		status.BytesPerHour = float64(status.BytesWritten) / status.Uptime * 3600
	}
	return status
}

func humanBytes(value int64) string {
	switch {
	case value >= 1<<30:
		return fmt.Sprintf("%.2f GB", float64(value)/(1<<30))
	case value >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(value)/(1<<20))
	}
	return fmt.Sprintf("%d kB", value>>10)
}
