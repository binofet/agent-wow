package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const publicRun = `{"schemaVersion":1,"runId":"run-1","kind":"experiment","title":"Party",
	"startedAt":"2026-12-16T10:00:00-07:00","audience":"public","delaySeconds":30,
	"views":[{"source":"Arlen","id":"priest","label":"Priest"}]}`

func withExpiry(value string) string {
	return strings.Replace(publicRun, `"audience"`, `"expiresAt":`+value+`,"audience"`, 1)
}

func writeRun(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestIntentExpiry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "intent.json")
	now := time.Date(2026, 12, 16, 18, 0, 0, 0, time.UTC)
	const deadline = `"2026-12-17T17:00:00Z"`
	timed := withExpiry(deadline)
	for name, body := range map[string]string{
		"public ongoing": publicRun,
		"public timed":   timed,
		"private timed":  strings.Replace(timed, "public", "private", 1),
	} {
		writeRun(t, path, body)
		intent, err := LoadIntent(path, now)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		want := "until 2026-12-17T17:00:00Z"
		if body == publicRun {
			want = "ongoing"
		}
		if got := intent.expiryLabel(); got != want {
			t.Errorf("%s: check label = %q, want %q", name, got, want)
		}
	}
	for name, body := range map[string]string{
		"private ongoing":     strings.Replace(publicRun, "public", "private", 1),
		"missing start":       strings.Replace(publicRun, `"startedAt":"2026-12-16T10:00:00-07:00",`, "", 1),
		"zero start":          strings.Replace(publicRun, "2026-12-16T10:00:00-07:00", "0001-01-01T00:00:00Z", 1),
		"future start":        strings.Replace(publicRun, "10:00:00", "11:01:01", 1),
		"start no zone":       strings.Replace(publicRun, "-07:00", "", 1),
		"duplicate start":     strings.Replace(publicRun, `"startedAt"`, `"startedAt":null,"startedAt"`, 1),
		"null":                withExpiry("null"),
		"empty":               withExpiry(`""`),
		"zero":                withExpiry(`"0001-01-01T00:00:00Z"`),
		"number":              withExpiry("0"),
		"invalid":             withExpiry(`"bad"`),
		"no zone":             withExpiry(`"2026-12-17T12:00:00"`),
		"invalid zone hour":   withExpiry(`"2026-12-18T12:00:00+24:00"`),
		"invalid zone minute": withExpiry(`"2026-12-17T12:00:00+01:60"`),
		"at start":            withExpiry(`"2026-12-16T17:00:00Z"`),
		"at now":              withExpiry(`"2026-12-16T18:00:00Z"`),
		"over 24h":            withExpiry(`"2026-12-17T17:00:00.001Z"`),
		"duplicate expiry":    withExpiry(deadline + `,"expiresAt":` + deadline),
		"null shadowed":       withExpiry(`null,"Expires\u0041t":` + deadline),
		"duplicate audience":  strings.Replace(publicRun, `"audience"`, `"audience":"private","Audience"`, 1),
		"duplicate source":    strings.Replace(publicRun, `"source"`, `"source":"Other","source"`, 1),
		"trailing data":       publicRun + "}",
	} {
		writeRun(t, path, body)
		if _, err := LoadIntent(path, now); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}

func TestRelayIntentTimestampPrecision(t *testing.T) {
	for _, tc := range []struct {
		name, start, end string
	}{
		{"whole seconds", "00", "01"},
		{"same second", "00.123456789", "00.123456791"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.now = time.Date(2026, 12, 16, 17, 0, 0, 123456790, time.UTC)
			body := withExpiry(`"2026-12-16T10:00:` + tc.end + `-07:00"`)
			body = strings.Replace(body, "10:00:00", "10:00:"+tc.start, 1)
			writeRun(t, f.intent, body)
			f.tick()
			want := `{"schemaVersion":1,"runId":"run-1","kind":"experiment","title":"Party",` +
				`"startedAt":"2026-12-16T17:00:` + tc.start + `Z","expiresAt":"2026-12-16T17:00:` + tc.end + `Z",` +
				`"audience":"public","delaySeconds":30,"views":[{"id":"priest","label":"Priest"}]}`
			if string(f.bodies["POST /v1/runs/run-1/session"]) != want {
				t.Error("relay session bytes did not retain the two UTC instants")
			}
			intent, err := LoadIntent(f.intent, f.now)
			if err != nil || intent.expiryLabel() != "until 2026-12-16T10:00:"+tc.end+"-07:00" {
				t.Error("check lost the approved deadline")
			}
		})
	}
}

func TestOngoingPublicRunKeepsOneSessionPast24Hours(t *testing.T) {
	f := newFixture(t)
	// Cross the 24-hour boundary within two adjacent heartbeat intervals.
	f.now = time.Date(2026, 12, 17, 16, 59, 59, 0, time.UTC)
	f.worldSince = f.now.Add(-time.Minute)
	writeRun(t, f.intent, publicRun)
	f.media("Arlen", 1, 3, video, keyframe)
	f.tick()
	f.publisher.Heartbeat(context.Background())
	var description map[string]json.RawMessage
	if err := json.Unmarshal(f.bodies["POST /v1/runs/run-1/session"], &description); err != nil {
		t.Fatalf("missing public session: %v", err)
	}
	if _, present := description["expiresAt"]; present || string(description["startedAt"]) != `"2026-12-16T17:00:00Z"` {
		t.Fatal("public session changed the start or added an expiry")
	}
	f.now = f.now.Add(f.publisher.cfg.Heartbeat)
	f.media("Arlen", 1, 4, video, keyframe)
	f.tick()
	f.publisher.Heartbeat(context.Background())
	if len(f.hits("/session")) != 1 || len(f.hits("/heartbeat")) != 2 || len(f.hits("/commit")) != 1 {
		t.Fatal("the ongoing session was renewed or stopped advancing")
	}
	f.worldAge = time.Minute
	f.media("Arlen", 1, 5, video, keyframe)
	f.tick()
	if _, reason := f.viewState(); reason != "world_signal_stale" || len(f.hits("/commit")) != 1 {
		t.Fatal("ongoing intent allowed stale media")
	}
	if err := os.Remove(f.intent); err != nil {
		t.Fatal(err)
	}
	sent := len(f.hits(""))
	f.tick()
	f.publisher.Heartbeat(context.Background())
	if len(f.hits("")) != sent {
		t.Fatal("removal did not stop the ongoing run")
	}
}

func TestChangedPublicIntentHonorsDeadlineAndNeverFallsBack(t *testing.T) {
	f := newFixture(t)
	f.now = time.Date(2026, 12, 16, 18, 0, 0, 0, time.UTC)
	writeRun(t, f.intent, publicRun)
	f.tick()
	f.now = f.now.Add(time.Minute)
	writeRun(t, f.intent, withExpiry(`"2026-12-16T12:00:00-07:00"`))
	f.tick()
	var description sessionRequest
	if len(f.hits("/session")) != 2 || json.Unmarshal(f.bodies["POST /v1/runs/run-1/session"], &description) != nil ||
		description.ExpiresAt != "2026-12-16T19:00:00Z" {
		t.Fatal("a changed intent did not open its own timeboxed session")
	}
	sent := len(f.hits(""))
	f.now = f.now.Add(time.Hour)
	f.tick()
	f.publisher.Heartbeat(context.Background())
	if !strings.Contains(f.publisher.Report(), "expired") || len(f.hits("")) != sent {
		t.Fatal("the expired session was renewed")
	}
	writeRun(t, f.intent, withExpiry("null"))
	f.now = f.now.Add(25 * time.Hour)
	f.tick()
	f.publisher.Heartbeat(context.Background())
	if len(f.hits("")) != sent {
		t.Fatal("an invalid one-shot intent revived the old ongoing approval")
	}
}

func TestOmittingExpiryCannotRearmRefusedRun(t *testing.T) {
	f := newFixture(t)
	f.now = time.Date(2026, 12, 16, 18, 0, 0, 0, time.UTC)
	writeRun(t, f.intent, withExpiry(`"2026-12-16T19:00:00Z"`))
	f.mu.Lock()
	f.relayStatus = http.StatusGone
	f.mu.Unlock()
	f.tick()
	f.mu.Lock()
	f.relayStatus = 0
	f.mu.Unlock()
	writeRun(t, f.intent, publicRun)
	f.now = f.now.Add(25 * time.Hour)
	f.tick()
	f.publisher.Heartbeat(context.Background())
	if len(f.hits("")) != 1 || !strings.Contains(f.publisher.Report(), "revoked") {
		t.Fatal("removing expiry rearmed a run the relay had refused")
	}
}
