package main

// The persistent request-loop mode serves many bounded evaluate/validate/describe
// requests from one long-lived process, so a task runner pays process-start cost
// once instead of once per decision. Every request still runs the exact same
// stateless evaluation path as the one-shot modes: the Lua source arrives with the
// request (hot reload keeps working), each request gets a fresh VM under the same
// budgets, and a rejected request answers with its real reason instead of killing
// the loop. Framing is one JSON header line per request, optionally followed by one
// raw JSON value line; every answer is one JSON status line plus, on success, one
// value line whose bytes are exactly what the one-shot encoder would have written.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	"github.com/agent-wow/agent-wow/pkg/behavior"
	moddisc "github.com/agent-wow/agent-wow/pkg/modules/discovery"
)

// serverRequest is one request header. Source and the JSON value travel with the
// request so a persistent process never caches policy state between decisions.
type serverRequest struct {
	Mode        string `json:"mode"`
	Source      string `json:"source"`
	Method      string `json:"method"`
	HasValue    bool   `json:"hasValue"`
	ExecMs      *int64 `json:"execMs"`
	ExecProfile string `json:"execProfile"`
}

// serverStatus answers one request. A false OK carries the evaluator's real reason
// so the caller can raise the same typed rejection the one-shot mode would produce.
type serverStatus struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

const (
	// headerSlack covers JSON escaping of the source string inside the header line.
	headerSlack = 1 << 20
	valueSlack  = 1 << 20
)

// resolveExecution mirrors the one-shot flag resolution exactly: an explicit
// millisecond budget always wins; the environment widens the standalone default
// only when the caller names neither a millisecond budget nor the session profile.
func resolveExecution(execMs *int64, execProfile string) (time.Duration, error) {
	if execProfile != "" && execProfile != "standalone" && execProfile != "session" {
		return 0, errors.New("unknown execution profile")
	}
	if execMs != nil && execProfile != "" {
		return 0, errors.New("choose execution profile or explicit milliseconds")
	}
	if execMs != nil {
		if *execMs < 0 || *execMs > int64((1<<63-1)/time.Millisecond) {
			return 0, errors.New("Lua execution budget must be nonnegative and fit a duration")
		}
		return time.Duration(*execMs) * time.Millisecond, nil
	}
	if execProfile == "session" {
		return behavior.DefaultSessionExecutionLimit, nil
	}
	if raw := os.Getenv(defaultExecutionMSEnv); raw != "" {
		ms, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || ms <= 0 {
			return 0, errors.New(defaultExecutionMSEnv + " must be a positive number of milliseconds")
		}
		return time.Duration(ms) * time.Millisecond, nil
	}
	return 0, nil
}

// serverDispatcher holds the process-wide configuration and the lazily loaded
// module registry. The registry is immutable checked-in metadata, so one load is
// equivalent to the one-shot mode's per-call load for any real module bundle.
type serverDispatcher struct {
	modules     string
	jsonLimit   int
	valueBytes  int
	sourceLimit int
	registry    *moddisc.Registry
	registryErr error
}

func (d *serverDispatcher) loadRegistry() (*moddisc.Registry, error) {
	if d.registry == nil && d.registryErr == nil {
		d.registry, d.registryErr = moddisc.Load(d.modules)
	}
	return d.registry, d.registryErr
}

// handle runs one request through the same evaluation path as the one-shot modes
// and returns the value to encode, or the evaluator's real error.
func (d *serverDispatcher) handle(req serverRequest, valueRaw []byte) (any, error) {
	switch req.Mode {
	case "evaluate", "evaluate-runtime":
		executionLimit, err := resolveExecution(req.ExecMs, req.ExecProfile)
		if err != nil {
			return nil, err
		}
		code := req.Source
		if len(code) > d.sourceLimit {
			return nil, fmt.Errorf("bounded policy source required (configured limit %d bytes)", d.sourceLimit)
		}
		if len(valueRaw) > d.jsonLimit {
			return nil, fmt.Errorf("bounded JSON input required (configured limit %d bytes)", d.jsonLimit)
		}
		input := map[string]any{}
		decoder := json.NewDecoder(bytes.NewReader(valueRaw))
		decoder.UseNumber()
		if err := decoder.Decode(&input); err != nil {
			return nil, err
		}
		if decoder.Decode(new(any)) != io.EOF {
			return nil, errors.New("one bounded JSON input required")
		}
		options := behavior.SessionOptions{SourceBytes: d.sourceLimit, ValueBytes: d.valueBytes, ExecutionLimit: executionLimit}
		if req.Mode == "evaluate-runtime" {
			return evaluateRuntimeSource(code, input, options)
		}
		return behavior.EvaluateSourceContext(context.Background(), code, input, options)
	case "validate":
		registry, err := d.loadRegistry()
		if err != nil {
			return nil, err
		}
		canonical, err := validate(registry, req.Method, json.RawMessage(valueRaw))
		if err != nil {
			return nil, err
		}
		return canonical, nil
	case "describe":
		registry, err := d.loadRegistry()
		if err != nil {
			return nil, err
		}
		catalog := registry.Catalog()
		if req.Method != "" {
			catalog, err = catalog.ForMethod(req.Method)
		}
		if err != nil {
			return nil, err
		}
		return catalog, nil
	default:
		return nil, errors.New("unknown mode")
	}
}

// readBoundedLine reads one newline-terminated line, refusing anything longer than
// max bytes. A clean end of input on the very first read returns io.EOF.
func readBoundedLine(reader *bufio.Reader, max int) ([]byte, error) {
	var line []byte
	for {
		chunk, err := reader.ReadSlice('\n')
		line = append(line, chunk...)
		if err == nil {
			return bytes.TrimSuffix(line, []byte("\n")), nil
		}
		if err == bufio.ErrBufferFull {
			if len(line) > max {
				return nil, fmt.Errorf("request line exceeds the bounded protocol limit (%d bytes)", max)
			}
			continue
		}
		if len(line) == 0 && errors.Is(err, io.EOF) {
			return nil, io.EOF
		}
		return nil, err
	}
}

// runServer serves bounded requests from stdin until the caller closes it. A
// per-request evaluation failure answers ok:false and keeps the loop alive; only a
// framing failure or end of input ends the process, which the caller treats as a
// reason to restart or fall back to one-shot evaluation.
func runServer(in io.Reader, out io.Writer, modules string, valueBytes, sourceBytes int) error {
	if valueBytes < 0 {
		return errors.New("JSON value budget must not be negative")
	}
	limit, err := behavior.SourceLimit(sourceBytes)
	if err != nil {
		return err
	}
	dispatcher := &serverDispatcher{
		modules:     modules,
		valueBytes:  valueBytes,
		sourceLimit: limit,
		jsonLimit:   behavior.MaxJSONBytes,
	}
	if valueBytes > 0 {
		dispatcher.jsonLimit = valueBytes
	}
	reader := bufio.NewReaderSize(in, 64*1024)
	writer := bufio.NewWriter(out)
	encoder := json.NewEncoder(writer)
	headerMax := limit + headerSlack
	valueMax := dispatcher.jsonLimit + valueSlack
	for {
		headerLine, err := readBoundedLine(reader, headerMax)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return writer.Flush()
			}
			return err
		}
		var req serverRequest
		if err := json.Unmarshal(headerLine, &req); err != nil {
			return fmt.Errorf("server request header: %w", err)
		}
		var valueRaw []byte
		if req.HasValue {
			valueRaw, err = readBoundedLine(reader, valueMax)
			if err != nil {
				return err
			}
		}
		value, handleErr := dispatcher.handle(req, valueRaw)
		if handleErr != nil {
			if err := encoder.Encode(serverStatus{OK: false, Error: handleErr.Error()}); err != nil {
				return err
			}
			if err := writer.Flush(); err != nil {
				return err
			}
			continue
		}
		if err := encoder.Encode(serverStatus{OK: true}); err != nil {
			return err
		}
		if err := encoder.Encode(value); err != nil {
			return err
		}
		if err := writer.Flush(); err != nil {
			return err
		}
	}
}
