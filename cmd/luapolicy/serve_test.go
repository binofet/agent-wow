package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type serveCall struct {
	args   []string
	input  string
	source string // empty: no source in the frame
}

func frame(t *testing.T, call serveCall) []byte {
	t.Helper()
	header, err := json.Marshal(serveRequest{Args: call.args, InputBytes: len(call.input), HasSource: call.source != "", SourceBytes: len(call.source)})
	if err != nil {
		t.Fatal(err)
	}
	return append(append(append(header, '\n'), call.input...), call.source...)
}

// Every request served by one long-lived process answers exactly as the same
// call run as its own process: same output, same error.
func TestServeAnswersLikeSeparateCalls(t *testing.T) {
	dir := t.TempDir()
	const policy = `local calls = 0
return {decide=function(frame) calls = calls + 1 return {seen=frame.n, calls=calls, word=frame.word} end}`
	const broken = `return {decide=function(frame) return frame.missing.field end}`
	calls := []serveCall{
		{args: []string{"--mode", "evaluate"}, input: `{"n":1,"word":"a"}`, source: policy},
		{args: []string{"--mode", "evaluate", "--execution-profile", "session"}, input: `{"n":2,"word":"b\nc"}`, source: policy},
		{args: []string{"--mode", "evaluate-runtime", "--value-bytes", "65536"}, input: `{"n":3}`, source: policy},
		{args: []string{"--mode", "evaluate"}, input: `{"n":4}`, source: broken},
		{args: []string{"--mode", "evaluate"}, input: `not json`, source: policy},
		{args: []string{"--mode", "validate", "--modules", "../../modules", "--method", "buddy-actions.travel_to"}, input: `{"x":1,"y":2,"z":3}`},
		{args: []string{"--mode", "validate", "--modules", "../../modules", "--method", "buddy-actions.nope"}, input: `{}`},
		{args: []string{"--mode", "evaluate", "--execution-ms", "-1"}, input: `{}`, source: policy},
		{args: []string{"--mode", "serve"}},
		{args: []string{"--mode", "evaluate", "--source", "/etc/hostname"}, input: `{}`},
		{args: []string{"--mode", "evaluate"}, input: `{"n":5}`, source: policy},
	}
	var stream bytes.Buffer
	for _, call := range calls {
		stream.Write(frame(t, call))
	}
	var served bytes.Buffer
	if err := run([]string{"--mode", "serve"}, &stream, &served); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(&served)
	for i, call := range calls {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			t.Fatalf("call %d: no response: %v", i, err)
		}
		var response serveResponse
		if err := json.Unmarshal(line, &response); err != nil {
			t.Fatal(err)
		}
		body := make([]byte, response.Bytes)
		if _, err := io.ReadFull(reader, body); err != nil {
			t.Fatal(err)
		}
		args := call.args
		if call.source != "" {
			path := filepath.Join(dir, "policy.lua")
			if err := os.WriteFile(path, []byte(call.source), 0o600); err != nil {
				t.Fatal(err)
			}
			args = append(append([]string{}, args...), "--source", path)
		}
		var want bytes.Buffer
		var wantErr error
		switch {
		case i == 8:
			wantErr = errString("serve takes no other flags and cannot be nested")
		case i == 9:
			wantErr = errString("serve requests pass the source in the frame, not --source")
		default:
			wantErr = run(args, strings.NewReader(call.input), &want)
		}
		if wantErr != nil {
			if response.OK || response.Error != wantErr.Error() || len(body) != 0 {
				t.Fatalf("call %d: served %+v %q, separate call error %q", i, response, body, wantErr)
			}
			continue
		}
		if !response.OK || !bytes.Equal(body, want.Bytes()) {
			t.Fatalf("call %d: served %+v %q, separate call %q", i, response, body, want.Bytes())
		}
	}
	if rest, _ := io.ReadAll(reader); len(rest) != 0 {
		t.Fatalf("unexpected trailing output %q", rest)
	}
}

type errString string

func (e errString) Error() string { return string(e) }

// A malformed frame ends the server with an error instead of guessing.
func TestServeEndsOnAMalformedFrame(t *testing.T) {
	for _, stream := range []string{"not json\n", `{"args":[],"inputBytes":-1}` + "\n", `{"args":[],"inputBytes":5}` + "\n" + "ab"} {
		if err := run([]string{"--mode", "serve"}, strings.NewReader(stream), io.Discard); err == nil {
			t.Fatalf("%q: served", stream)
		}
	}
	if err := run([]string{"--mode", "serve", "--value-bytes", "5"}, strings.NewReader(""), io.Discard); err == nil {
		t.Fatal("serve accepted other flags")
	}
}
