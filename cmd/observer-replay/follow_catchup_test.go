package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
)

func TestFollowCatchupSlowViewerThenLive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		server, viewer := net.Pipe()
		defer server.Close()
		defer viewer.Close()
		wire := &worldWire{Conn: server}
		feed := followCapture{startedAt: start.Add(-time.Minute - followPlayoutDelay), character: ViewCharacter{GUID: 3, Name: "Joel"},
			reader: bufio.NewReader(strings.NewReader("{\"complete\":true}\n"))}
		packet := func(at time.Duration, op uint16, body []byte) {
			us := at.Microseconds()
			feed.bootstrap = append(feed.bootstrap, capturePacket{AtUS: &us, Direction: "server", Opcode: op, Payload: body})
		}
		pos := liveWorldPosition(ViewPose{MapID: 429})
		packet(0, opcode.SMSGLoginVerifyWorld, pos)
		enable := append(packedGUID(3), 1)
		packet(0, opcode.SMSGClientControlUpdate, enable)
		for i := range 66 {
			packet(0, opcode.SMSGEmote, []byte{byte(i)})
		}
		large := bytes.Repeat([]byte{42}, 64<<10)
		packet(0, opcode.SMSGActionButtons, large)
		packet(0, opcode.SMSGEmote, []byte{77})
		// The original presentation clock should recover exactly, even after slow reads.
		packet(73*time.Second, opcode.SMSGEmote, []byte{88})
		packet(73*time.Second, opcode.SMSGEmote, []byte{99})
		done := make(chan error, 1)
		go func() { done <- feed.stream(t.Context(), wire, nil) }()
		conn := worldconn.New(viewer)
		read := func(want uint16, body []byte) {
			t.Helper()
			viewer.SetReadDeadline(time.Now().Add(2 * time.Second))
			op, b, err := conn.ReadPacket()
			if err != nil || op != want || !bytes.Equal(b, body) {
				t.Fatalf("at %s got %#x, %v instead of %#x", time.Since(start), op, err, want)
			}
		}
		// The copied client stalls on both a single frame and an inseparable control pair.
		time.Sleep(6 * time.Second)
		read(opcode.SMSGLoginVerifyWorld, pos)
		time.Sleep(6 * time.Second)
		read(opcode.SMSGClientControlUpdate, enable)
		read(opcode.SMSGClientControlUpdate, append(packedGUID(3), 0))
		burst := time.Now()
		for i := range 66 {
			read(opcode.SMSGEmote, []byte{byte(i)})
		}
		if took := time.Since(burst); took < 16*time.Millisecond || took > 30*time.Millisecond {
			t.Fatalf("small frames consumed %s", took)
		}
		read(opcode.SMSGActionButtons, large)
		before := time.Now()
		read(opcode.SMSGEmote, []byte{77})
		if time.Since(before) < 30*time.Millisecond {
			t.Fatal("oversize frame did not spend byte budget")
		}
		read(opcode.SMSGEmote, []byte{88})
		if time.Since(start) != 13*time.Second {
			t.Fatal("late writes rebased the presentation clock")
		}
		// An ordinary fresh frame gets the original five-second write bound.
		if err := <-done; !errors.Is(err, os.ErrDeadlineExceeded) || time.Since(start) != 18*time.Second {
			t.Fatalf("live bound %v at %s", err, time.Since(start))
		}
	})
}

func TestFollowCatchupStalledWrite(t *testing.T) {
	for _, abort := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			file, err := os.Create(filepath.Join(t.TempDir(), "empty"))
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			at := int64(0)
			feed := followCapture{file: file, startedAt: start.Add(-time.Minute), bootstrap: []capturePacket{{AtUS: &at, Direction: "server", Opcode: opcode.SMSGLoginVerifyWorld, Payload: liveWorldPosition(ViewPose{MapID: 429})}}}
			server, viewer := net.Pipe()
			defer server.Close()
			defer viewer.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- feed.send(ctx, &worldWire{Conn: server}) }()
			synctest.Wait()
			if abort {
				cancel()
				if err := <-done; !errors.Is(err, context.Canceled) || time.Since(start) != 0 {
					t.Fatalf("cancellation %v after %s", err, time.Since(start))
				}
			} else if err := <-done; !errors.Is(err, os.ErrDeadlineExceeded) || time.Since(start) != 20*time.Second {
				t.Fatalf("stalled write %v after %s", err, time.Since(start))
			}
		})
	}
}

func TestFollowCatchupLiveEdgeDiscardsDebtAndWaitCancels(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var p followPacer
		var wire worldWire
		start := time.Now()
		late := start.Add(-time.Minute)
		charge := func() {
			t.Helper()
			if err := p.wait(t.Context(), late, 512<<10, &wire); err != nil || !wire.catchingUp.Load() {
				t.Fatal("missing backlog", err)
			}
		}
		charge()
		// A fresh frame due in 10 ms must not inherit 250 ms of pacing.
		fresh := start.Add(10 * time.Millisecond)
		if err := p.wait(t.Context(), fresh, 1, &wire); err != nil || wire.catchingUp.Load() || !time.Now().Equal(fresh) {
			t.Fatal("fresh frame inherited pacing", err)
		}
		charge()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- p.wait(ctx, late, 1, &wire) }()
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) || !time.Now().Equal(fresh) {
			t.Fatalf("blocked pacing wait returned %v after %s", err, time.Since(fresh))
		}
	})
}
