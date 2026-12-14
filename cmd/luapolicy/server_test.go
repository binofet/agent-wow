package main

// The persistent request loop must answer each request with exactly the value the
// one-shot mode would have written, keep serving after a rejected request, and
// honour the same source/value/execution budgets. These tests drive runServer over
// in-memory pipes so no process is spawned; the pipes synchronize the exchange.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// serverSession speaks the request-loop protocol over a pair of pipes: the test
// writes whole requests to inW and reads replies from the buffered outR.
type serverSession struct {
	t    *testing.T
	inW  *io.PipeWriter
	outR *bufio.Reader
	done chan error
}

func startServer(t *testing.T, args ...string) *serverSession {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	s := &serverSession{t: t, inW: inW, outR: bufio.NewReader(outR), done: make(chan error, 1)}
	go func() { s.done <- run(append([]string{"--mode", "server"}, args...), inR, outW) }()
	return s
}

// request writes one header (and optional raw value) line as a single write and
// returns the decoded status plus, when ok, the value line bytes.
func (s *serverSession) request(header map[string]any, valueRaw []byte) (serverStatus, []byte) {
	s.t.Helper()
	raw, err := json.Marshal(header)
	if err != nil {
		s.t.Fatal(err)
	}
	buf := append(raw, '\n')
	if valueRaw != nil {
		buf = append(buf, valueRaw...)
		buf = append(buf, '\n')
	}
	if _, err := s.inW.Write(buf); err != nil {
		s.t.Fatalf("write failed: %v", err)
	}
	statusLine, err := s.outR.ReadBytes('\n')
	if err != nil {
		s.t.Fatalf("no status line: %v (server: %v)", err, <-s.done)
	}
	var status serverStatus
	if err := json.Unmarshal(statusLine, &status); err != nil {
		s.t.Fatalf("status line is not JSON: %v (%q)", err, statusLine)
	}
	if !status.OK {
		return status, nil
	}
	valueLine, err := s.outR.ReadBytes('\n')
	if err != nil {
		s.t.Fatalf("ok status without a value line: %v", err)
	}
	return status, bytes.TrimSuffix(valueLine, []byte("\n"))
}

func (s *serverSession) close() error {
	s.t.Helper()
	s.inW.Close()
	return <-s.done
}

func TestServerLoopEvaluatesRepeatedlyWithFreshStateAndExactValues(t *testing.T) {
	// The chunk-level counter must NOT survive between requests: each request is a
	// fresh VM, exactly like the one-shot mode.
	source := `return {decide=function(input)
  if input.required~="present" then error("actual input required") end
  return {guid=input.guid,memory=input.memory}
end}`
	s := startServer(t, "--modules", filepath.Join("..", "..", "modules"))
	defer func() {
		if err := s.close(); err != nil {
			t.Fatal("server did not exit cleanly on close:", err)
		}
	}()
	input := []byte(`{"required":"present","guid":"17379391279565179449","memory":{"stage":"observe"}}`)
	for i := 0; i < 3; i++ {
		status, value := s.request(map[string]any{"mode": "evaluate", "source": source, "hasValue": true}, input)
		if !status.OK {
			t.Fatalf("request %d rejected: %s", i, status.Error)
		}
		var got map[string]any
		if err := json.Unmarshal(value, &got); err != nil {
			t.Fatal(err)
		}
		if got["guid"] != "17379391279565179449" {
			t.Fatalf("request %d lost identity: %v", i, got)
		}
	}
	// A request whose input violates the policy reports its real reason.
	status, _ := s.request(map[string]any{"mode": "evaluate", "source": source, "hasValue": true}, []byte(`{}`))
	if status.OK || !strings.Contains(status.Error, "actual input required") {
		t.Fatalf("input-dependent fault lost its reason: %+v", status)
	}
}

func TestServerLoopKeepsServingAfterARejectedRequest(t *testing.T) {
	source := `return {decide=function(input)
  if input.boom then error("decision fault") end
  return {phase="ok"}
end}`
	s := startServer(t, "--modules", filepath.Join("..", "..", "modules"))
	defer s.close()
	status, _ := s.request(map[string]any{"mode": "evaluate", "source": source, "hasValue": true}, []byte(`{"boom":true}`))
	if status.OK || !strings.Contains(status.Error, "decision fault") {
		t.Fatalf("faulted request did not report its real reason: %+v", status)
	}
	// The next request still succeeds: a rejected decision never kills the loop.
	status, value := s.request(map[string]any{"mode": "evaluate", "source": source, "hasValue": true}, []byte(`{}`))
	if !status.OK || !strings.Contains(string(value), `"phase":"ok"`) {
		t.Fatalf("loop did not recover after a rejection: %+v %s", status, value)
	}
}

func TestServerLoopHonoursSourceAndValueBudgets(t *testing.T) {
	source := `return {decide=function(input) return {text=string.rep("x", 40*1024)} end}`
	s := startServer(t, "--modules", filepath.Join("..", "..", "modules"), "--value-bytes", "16384")
	defer s.close()
	status, _ := s.request(map[string]any{"mode": "evaluate", "source": source, "hasValue": true}, []byte(`{}`))
	if status.OK {
		t.Fatal("output escaped the configured value budget")
	}
	// An oversized source is refused with the same bounded-source reason.
	big := "return {decide=function() return {} end}\n--" + strings.Repeat("x", behavior.DefaultSourceBytes)
	status, _ = s.request(map[string]any{"mode": "evaluate", "source": big, "hasValue": true}, []byte(`{}`))
	if status.OK || !strings.Contains(status.Error, "bounded policy source required") {
		t.Fatalf("oversized source was not refused explicitly: %+v", status)
	}
}

func TestServerLoopValidateAndDescribeShareTheRegistry(t *testing.T) {
	s := startServer(t, "--modules", filepath.Join("..", "..", "modules"))
	defer s.close()
	status, value := s.request(map[string]any{"mode": "describe"}, nil)
	if !status.OK {
		t.Fatalf("describe rejected: %s", status.Error)
	}
	var catalog map[string]any
	if err := json.Unmarshal(value, &catalog); err != nil || catalog["revision"] == nil {
		t.Fatalf("describe returned no catalog: %v %s", err, value)
	}
	status, value = s.request(map[string]any{"mode": "validate", "method": "buddy-actions.travel_to", "hasValue": true},
		[]byte(`{"token":"lease","x":12,"mapId":0}`))
	if !status.OK {
		t.Fatalf("validate rejected a valid request: %s", status.Error)
	}
	if !bytes.Contains(value, []byte(`"token"`)) {
		t.Fatalf("validate did not return canonical parameters: %s", value)
	}
	status, _ = s.request(map[string]any{"mode": "validate", "method": "buddy-actions.travel_to", "hasValue": true},
		[]byte(`{"typo":12}`))
	if status.OK {
		t.Fatal("validate admitted a descriptor violation")
	}
}

func TestServerLoopAppliesPerRequestExecutionProfile(t *testing.T) {
	source := `return {decide=function() while true do end end}`
	s := startServer(t, "--modules", filepath.Join("..", "..", "modules"))
	defer s.close()
	t.Setenv(defaultExecutionMSEnv, "")
	status, _ := s.request(map[string]any{"mode": "evaluate", "source": source, "hasValue": true, "execMs": 7}, []byte(`{}`))
	if status.OK || !strings.Contains(status.Error, "(7ms configured)") {
		t.Fatalf("explicit millisecond budget was not applied: %+v", status)
	}
	status, _ = s.request(map[string]any{"mode": "evaluate", "source": source, "hasValue": true, "execProfile": "session"}, []byte(`{}`))
	if status.OK || !strings.Contains(status.Error, "("+behavior.DefaultSessionExecutionLimit.String()+" configured)") {
		t.Fatalf("session profile was not applied: %+v", status)
	}
}

func TestServerLoopExitsCleanlyOnClose(t *testing.T) {
	s := startServer(t, "--modules", filepath.Join("..", "..", "modules"))
	if err := s.close(); err != nil {
		t.Fatal("server did not exit cleanly:", err)
	}
}
