package main

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

type followBlockedWrite struct {
	net.Conn
	started chan struct{}
	failure error
	release <-chan struct{}
}

func (c *followBlockedWrite) Write(p []byte) (int, error) {
	close(c.started)
	if c.failure != nil {
		<-c.release
		return 0, c.failure
	}
	return c.Conn.Write(p)
}

func TestFollowCaptureBlockedWriteTerminalCause(t *testing.T) {
	writeFailure := errors.New("independent write failure")
	for _, tc := range []struct {
		name                    string
		cause, errorWrite, want error
	}{
		{"relay cancellation", context.Canceled, nil, context.Canceled},
		{"viewer disconnect", errObservedViewerDisconnected, nil, errObservedViewerDisconnected},
		{"malformed viewer", errInvalidViewerPacketSize, nil, errInvalidViewerPacketSize},
		{"uncanceled closed socket", nil, nil, io.ErrClosedPipe},
		{"unrelated failure during cancellation", context.Canceled, writeFailure, writeFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			file, err := os.Create(filepath.Join(t.TempDir(), "capture"))
			if err != nil {
				t.Fatal(err)
			}
			at := int64(0)
			feed := &followCapture{file: file, character: ViewCharacter{GUID: 3, Name: "Joel"}, startedAt: time.Now(), bootstrap: []capturePacket{{AtUS: &at, Direction: "server", Opcode: opcode.SMSGLoginVerifyWorld, Payload: liveWorldPosition(ViewPose{MapID: 429})}}}
			server, client := net.Pipe()
			defer server.Close()
			defer client.Close()
			started := make(chan struct{})
			released := make(chan struct{})
			wire := &followBlockedWrite{Conn: server, started: started, failure: tc.errorWrite, release: released}
			stop := context.AfterFunc(ctx, func() { _ = server.Close() })
			defer stop()
			terminal := make(chan error, 1)
			feed.onEnd = func(err error) { terminal <- err }
			done := make(chan error, 1)
			go func() { done <- feed.send(ctx, &worldWire{Conn: wire}) }()
			select {
			case <-started:
			case <-time.After(time.Second):
				t.Fatal("write never entered")
			}
			if tc.cause != nil {
				cancel(tc.cause)
			} else {
				_ = server.Close()
			}
			close(released)
			select {
			case err := <-done:
				if !errors.Is(err, tc.want) {
					t.Fatalf("send=%v want %v", err, tc.want)
				}
			case <-time.After(time.Second):
				t.Fatal("blocked write did not finish")
			}
			if err := <-terminal; !errors.Is(err, tc.want) {
				t.Fatalf("terminal=%v want %v", err, tc.want)
			}
		})
	}
}
