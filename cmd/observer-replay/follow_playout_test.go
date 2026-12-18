package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
)

func TestFollowPlayoutGroundTiming(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// A follower at the live edge can read the next ordinary heartbeat
		// 150–240 ms after its timestamp even with perfectly steady movement.
		who := ViewCharacter{GUID: 3, Name: "Joel", Race: 1, Class: 1}
		pose := ViewPose{MapID: 0, X: 10, Y: 20, Z: 30}
		src, out := io.Pipe()
		defer out.Close()
		epoch := time.Now()
		feed := followCapture{character: who, startedAt: epoch, reader: bufio.NewReader(src)}
		server, viewer := net.Pipe()
		defer server.Close()
		defer viewer.Close()
		done := make(chan error, 1)
		server.SetWriteDeadline(epoch.Add(5 * time.Second))
		go func() {
			defer src.Close()
			done <- feed.stream(t.Context(), &worldWire{Conn: server}, nil)
		}()
		conn := worldconn.New(viewer)
		read := func(op uint16, want []byte) {
			t.Helper()
			viewer.SetReadDeadline(time.Now().Add(time.Second))
			got, b, err := conn.ReadPacket()
			if err != nil || op != got || !bytes.Equal(want, b) {
				t.Fatalf("at %s got %#x (%v), want original %#x and body", time.Since(epoch), got, err, op)
			}
		}
		enc := json.NewEncoder(out)
		seq := 0
		send := func(at, lag int, dir string, op uint16, b []byte) {
			t.Helper()
			time.Sleep(time.Until(epoch.Add(time.Duration(at+lag) * time.Millisecond)))
			seq++
			if err := enc.Encode(map[string]any{"atMs": at, "atUs": 1000 * at, "sequence": seq, "direction": dir, "opcode": op, "payload": b}); err != nil {
				t.Fatal(err)
			}
		}
		position := liveWorldPosition(pose)
		create := liveSelfCreate(who, pose, 0)
		off := append(packedGUID(who.GUID), 0)
		send(0, 150, "server", opcode.SMSGLoginVerifyWorld, position)
		read(opcode.SMSGLoginVerifyWorld, position)
		send(1, 160, "server", opcode.SMSGUpdateObject, create)
		read(opcode.SMSGUpdateObject, create)
		read(opcode.SMSGClientControlUpdate, off)
		move := gaitSampleAt(t, 3, pose, 1, 1000)
		send(1000, 185, "client", opcode.MSGMoveStartForward, move)
		read(opcode.MSGMoveStartForward, move)
		start := time.Now()
		if start.Sub(epoch) != 1250*time.Millisecond {
			t.Fatalf("first step at %s, want 1.25s", start.Sub(epoch))
		}
		for i, lag := range []int{160, 210, 240, 180} {
			dt := 120 * (i + 1)
			pose.X += .84
			step := gaitSampleAt(t, 3, pose, 1, uint32(1000+dt))
			send(1000+dt, lag, "client", opcode.MSGMoveHeartbeat, step)
			read(opcode.MSGMoveHeartbeat, step)
			if got := time.Since(start); got != time.Duration(dt)*time.Millisecond {
				t.Fatalf("incorrect stride timing: %s", got)
			}
		}
		// A genuine backlog still places the watched player at the recorded
		// point. Peer movement must remain the original server packet.
		pose.X++
		step := gaitSampleAt(t, 3, pose, 1, 1600)
		send(1600, 800, "client", opcode.MSGMoveHeartbeat, step)
		read(opcode.MSGMoveTeleportAck, liveSelfMove(who, pose, 0, 1600))
		read(opcode.SMSGClientControlUpdate, off)
		peer := gaitSampleAt(t, 7, pose, 1, 1630)
		send(1630, 770, "server", opcode.MSGMoveHeartbeat, peer)
		read(opcode.MSGMoveHeartbeat, peer)
		// Catch-up consumes no extra playout time. An overdue forced spline
		// still owns its full duration from delivery, on the same clock.
		pose.X++
		step = gaitSampleAt(t, 3, pose, 1, 1720)
		send(1720, 680, "client", opcode.MSGMoveHeartbeat, step)
		read(opcode.MSGMoveTeleportAck, liveSelfMove(who, pose, 1, 1720))
		read(opcode.SMSGClientControlUpdate, off)
		if time.Since(epoch) != 2400*time.Millisecond {
			t.Fatal("backlog was retimed")
		}
		origin := pose
		origin.X--
		spline := liveFacingSplineDuration(3, origin, pose, 5, 200)
		send(1900, 500, "server", opcode.SMSGMonsterMove, spline)
		read(opcode.SMSGMonsterMove, spline)
		send(2100, 300, "client", opcode.MSGMoveHeartbeat, gaitSampleAt(t, 3, pose, 1, 2100))
		step = gaitSampleAt(t, 3, pose, 1, 2400)
		send(2400, 160, "client", opcode.MSGMoveHeartbeat, step)
		read(opcode.MSGMoveHeartbeat, step)
		if time.Since(epoch) != 2650*time.Millisecond {
			t.Fatal("spline did not use the presentation clock")
		}
		// A long gap in the source remains a discontinuity even at live speed.
		pose.X++
		step = gaitSampleAt(t, 3, pose, 1, 3100)
		send(3100, 200, "client", opcode.MSGMoveHeartbeat, step)
		read(opcode.MSGMoveTeleportAck, liveSelfMove(who, pose, 2, 3100))
		read(opcode.SMSGClientControlUpdate, off)
		if err := enc.Encode(map[string]bool{"complete": true}); err != nil {
			t.Fatal(err)
		}
		if err := <-done; !errors.Is(err, errObservedEnded) {
			t.Fatal(err)
		}
	})
}
