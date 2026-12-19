package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/internal/observercapture"
	"github.com/agent-wow/agent-wow/pkg/auth"
	"github.com/agent-wow/agent-wow/pkg/world"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
	"github.com/agent-wow/agent-wow/pkg/worldrpc"
)

// Exercise char play's actual re-entry closure. Only realm discovery and
// world traffic are simulated. No game account, launcher or viewer is used.
func TestPlayCaptureSelfRelog(t *testing.T) {
	for _, mode := range []string{"flag", "environment", "off", "legacy", "exhausted", "renamed"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("AGENT_WOW_OBSERVER_LIVE_CAPTURE", "")
			t.Setenv("AGENT_WOW_OBSERVER_LIVE_CAPTURE_MAX_BYTES", "")
			listener, err := worldrpc.Listen(context.Background(), "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("AGENT_WOW_WORLDRPC_HOST", "127.0.0.1")
			t.Setenv("AGENT_WOW_WORLDRPC_PORT", strconv.Itoa(listener.Addr().(*net.TCPAddr).Port))
			setupCharacterRealm(t)
			w := newRelogWorld(t)
			type visit struct {
				session *world.Session
				id      string
			}
			var visits []visit
			deps := characterCommands{play: func(ctx context.Context, r auth.Realm, _ *auth.Session, selector string, logger *slog.Logger, opts world.Options) (playSession, error) {
				if len(visits) == 0 && selector != "Mira" || len(visits) > 0 && selector != "99" {
					t.Errorf("wrong selector %q", selector)
				}
				left, right := net.Pipe()
				go w.serve(right, "complete")
				if opts.ObserverLiveCapturePath != "" {
					opts.ObserverLiveCaptureSelection = &observercapture.SyntheticSelection{Race: 1, Class: 4, Level: uint8(40 + len(visits))}
				}
				name := "Mira"
				if mode == "renamed" && len(visits) == 1 {
					name = "Nira"
				}
				session, err := world.Enter(ctx, worldconn.New(left), world.Realm{ID: r.ID, Name: r.Name}, world.Character{GUID: 99, Name: name}, logger, opts)
				if err != nil {
					return nil, err
				}
				data, err := session.InvokeJSON(ctx, "session.describe", nil)
				var identity struct{ SessionID string }
				if err != nil || json.Unmarshal(data, &identity) != nil || identity.SessionID == "" {
					t.Error("missing session identity")
				}
				visits = append(visits, visit{session, identity.SessionID})
				return session, nil
			}}
			dir := t.TempDir()
			base := filepath.Join(dir, "observer.ndjson")
			args := []string{"play", "Mira"}
			switch mode {
			case "flag", "renamed":
				args = append(args, "--observer-live-capture", base)
			case "environment":
				t.Setenv("AGENT_WOW_OBSERVER_LIVE_CAPTURE", base)
			case "legacy":
				args = append(args, "--observer-capture", base)
			case "exhausted":
				args = append(args, "--observer-live-capture", base, "--observer-live-capture-max-bytes", "600")
			}
			c := deps.command()
			c.SetArgs(args)
			log := readyWriter{make(chan []byte, 128)}
			c.SetErr(log)
			if err := listener.Close(); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			exit := make(chan error, 1)
			go func() { exit <- c.ExecuteContext(ctx) }()
			url := ""
			for url == "" {
				select {
				case line := <-log.messages:
					if bytes.Contains(line, []byte("event=ready")) {
						for _, s := range strings.Fields(string(line)) {
							if v, ok := strings.CutPrefix(s, "rpc_url="); ok {
								url = v
							}
						}
					}
				case err := <-exit:
					t.Fatalf("startup: %v", err)
				case <-ctx.Done():
					t.Fatal("no ready event")
				}
			}
			for range 2 {
				if r := postParams(t, url, "session.relog", `{"reason":"fixture"}`); !bytes.Contains(r, []byte(`"status":"relog_requested"`)) {
					t.Fatal(string(r))
				}
				for {
					state := postParams(t, url, "session.relog_status", `{}`)
					if bytes.Contains(state, []byte(`"inFlight":null`)) {
						if !bytes.Contains(state, []byte(`"outcome":"completed"`)) {
							t.Fatal(string(state))
						}
						break
					}
					if ctx.Err() != nil {
						t.Fatal("relog stalled")
					}
					time.Sleep(5 * time.Millisecond)
				}
			}
			postRPC(t, url, "session.logout")
			if err := <-exit; err != nil {
				t.Fatal(err)
			}
			logins, logouts := w.counts()
			if len(visits) != 3 || len(logins) != 3 || len(logouts) != 3 {
				t.Fatal(visits, logins, logouts)
			}
			want := map[string]int{}
			for i, v := range visits {
				if err := v.session.Close(); err != nil {
					t.Fatal(err)
				}
				want[v.id] = 40 + i
			}
			others, err := filepath.Glob(filepath.Join(dir, "relog-*", "observer.ndjson"))
			if err != nil {
				t.Fatal(err)
			}
			if mode == "legacy" || mode == "off" || mode == "exhausted" {
				if len(others) != 0 {
					t.Fatalf("unexpected relog capture in %s", mode)
				}
				if _, err := os.Stat(base); os.IsNotExist(err) != (mode == "off") {
					t.Fatal(mode, err)
				}
				return
			}
			if mode == "renamed" {
				delete(want, visits[1].id)
			}
			if len(others) != len(want)-1 {
				t.Fatalf("unexpected number of relog recordings: %d", len(others))
			}
			for index, file := range append([]string{base}, others...) {
				data, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				rows := bytes.Split(bytes.TrimSpace(data), []byte{'\n'})
				var h struct {
					SessionID, Format string
					Character         struct{ GUID, Name string }
					Selection         struct{ Level int }
				}
				if len(rows) < 3 || json.Unmarshal(rows[0], &h) != nil || h.Format != observercapture.LiveFormat || h.Character.GUID != "99" || h.Character.Name != "Mira" || h.Selection.Level != want[h.SessionID] || h.Selection.Level == 0 || (index == 0) != (h.SessionID == visits[0].id) || !bytes.Contains(rows[1], []byte(`"sequence":1`)) || string(rows[len(rows)-1]) != `{"complete":true}` {
					t.Fatalf("bad capture on entry %d: %+v", index, h)
				}
				delete(want, h.SessionID)
			}
			if len(want) != 0 {
				t.Fatal("missing fresh session")
			}
		})
	}
}

func TestRelogObserverOptions(t *testing.T) {
	original := auth.Realm{ID: 7, Name: "Test", Address: "one.invalid:8085"}
	opts := world.Options{ObserverLiveCapturePath: "observer.ndjson", ObserverLiveCaptureSeries: &observercapture.LiveSeries{}, EntryTimeout: time.Minute}
	logger := slog.New(slog.DiscardHandler)
	for _, field := range []string{"id", "name", "address", "population"} {
		target := original
		switch field {
		case "id":
			target.ID++
		case "name":
			target.Name = "Other"
		case "address":
			target.Address = "two.invalid:8085"
		case "population":
			target.Population++
		}
		got := relogObserverOptions(opts, original, target, logger)
		expected := opts
		if field != "population" {
			expected.ObserverLiveCapturePath = ""
			expected.ObserverLiveCaptureSeries = nil
		}
		if got != expected {
			t.Errorf("unexpected re-entry options after %s change", field)
		}
	}
}
