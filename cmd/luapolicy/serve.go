package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// maxServeFrame bounds one request's input or source bytes. The per-mode
// budgets inside run still apply; this only keeps a bad frame from asking for
// an unbounded buffer.
const maxServeFrame = 256 << 20

// serving is set while serve runs, so a request cannot start another server
// on the same stdin. Requests are answered one at a time.
var serving bool

// serveRequest is one call of a long-lived bridge. Args are the flags the
// same call would get as its own process, without --source. When HasSource
// is set, SourceBytes bytes of policy source follow the input. A request
// header is one JSON line; InputBytes bytes of stdin input follow it.
type serveRequest struct {
	Args        []string `json:"args"`
	InputBytes  int      `json:"inputBytes"`
	HasSource   bool     `json:"hasSource"`
	SourceBytes int      `json:"sourceBytes"`
}

// serveResponse is one JSON line, followed by Bytes bytes of the output the
// call would write to stdout. OK false carries the error the call would
// print to stderr before exiting 1.
type serveResponse struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	Bytes int    `json:"bytes"`
}

// serve answers framed requests on in until it closes. Each request runs
// exactly as a separate luapolicy process would, so a runner can keep one
// process instead of starting one per decision. A malformed frame ends the
// server; the runner then starts another.
func serve(in io.Reader, out io.Writer) error {
	serving = true
	defer func() { serving = false }()
	reader := bufio.NewReaderSize(in, 1<<16)
	writer := bufio.NewWriterSize(out, 1<<16)
	for {
		line, err := reader.ReadBytes('\n')
		if err == io.EOF && len(bytes.TrimSpace(line)) == 0 {
			return nil
		}
		if err != nil {
			return err
		}
		var request serveRequest
		if err := json.Unmarshal(line, &request); err != nil {
			return fmt.Errorf("serve request header: %w", err)
		}
		if request.InputBytes < 0 || request.InputBytes > maxServeFrame || request.SourceBytes < 0 || request.SourceBytes > maxServeFrame ||
			(!request.HasSource && request.SourceBytes != 0) {
			return errors.New("serve request sizes out of bounds")
		}
		input := make([]byte, request.InputBytes)
		if _, err := io.ReadFull(reader, input); err != nil {
			return err
		}
		var code []byte
		if request.HasSource {
			code = make([]byte, request.SourceBytes)
			if _, err := io.ReadFull(reader, code); err != nil {
				return err
			}
		}
		var output bytes.Buffer
		response := serveResponse{OK: true}
		if err := serveOne(request.Args, input, &output, code); err != nil {
			response = serveResponse{Error: err.Error()}
			output.Reset()
		}
		response.Bytes = output.Len()
		header, err := json.Marshal(response)
		if err != nil {
			return err
		}
		writer.Write(append(header, '\n'))
		writer.Write(output.Bytes())
		if err := writer.Flush(); err != nil {
			return err
		}
	}
}

// serveOne runs one call. A panic, which would have ended a separate
// process, is reported as that call's error and the server keeps going.
func serveOne(args []string, input []byte, output io.Writer, code []byte) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	for _, arg := range args {
		if arg == "--source" || arg == "-source" || bytes.HasPrefix([]byte(arg), []byte("--source=")) || bytes.HasPrefix([]byte(arg), []byte("-source=")) {
			return errors.New("serve requests pass the source in the frame, not --source")
		}
	}
	return runWithSource(args, bytes.NewReader(input), output, code)
}
