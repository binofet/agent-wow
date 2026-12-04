package main

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func testGroundGait(t *testing.T) (*followGroundGait, ViewPose) {
	t.Helper()
	actor := ViewCharacter{GUID: 3, Race: 1, Class: 1}
	start := ViewPose{MapID: 1, X: 10, Y: 11, Z: 20, Orientation: 0.25}
	g := &followGroundGait{character: actor}
	g.observeServer(capturePacket{Opcode: opcode.SMSGLoginVerifyWorld, Payload: liveWorldPosition(start)}, 0)
	if !g.observeServer(capturePacket{Opcode: opcode.SMSGUpdateObject, Payload: liveSelfCreate(actor, start, 0)}, 0) {
		t.Fatal("fixture did not establish own CREATE")
	}
	return g, start
}

func gaitSample(t *testing.T, who uint64, pose ViewPose, flags uint32) []byte {
	t.Helper()
	data, err := movementinfo.MoverFrame(who, movementinfo.Info{
		Flags: flags, Time: 1, X: pose.X, Y: pose.Y, Z: pose.Z, Orientation: pose.Orientation,
	})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestFollowGaitProjectsOwnedGroundStartTurnAndStop(t *testing.T) {
	g, start := testGroundGait(t)
	second := start
	second.X += 1
	turn := second
	turn.Orientation = 1.25
	for _, row := range []struct {
		op, expected   uint16
		pose           ViewPose
		flags          uint32
		at             time.Duration
		splineDuration uint32
	}{
		{opcode.MSGMoveStartForward, opcode.MSGMoveTeleportAck, start, 1, time.Second, 0},
		{opcode.MSGMoveHeartbeat, opcode.SMSGMonsterMove, second, 1, 1150 * time.Millisecond, 150},
		{opcode.MSGMoveSetFacing, opcode.SMSGMonsterMove, turn, 0, 1350 * time.Millisecond, 1},
		{opcode.MSGMoveStop, 0, turn, 0, 1450 * time.Millisecond, 0},
	} {
		body := gaitSample(t, g.character.GUID, row.pose, row.flags)
		op, got := g.project(row.op, body, row.at, 0)
		if op != row.expected {
			t.Fatalf("projected opcode %#x, want %#x", op, row.expected)
		}
		switch op {
		case opcode.MSGMoveTeleportAck:
			if !bytes.Equal(got, liveSelfMove(g.character, row.pose, 0, 1000)) {
				t.Fatalf("first owned pose was not anchored exactly without root: %x", got)
			}
		case opcode.SMSGMonsterMove:
			previous := start
			if row.op == opcode.MSGMoveSetFacing {
				previous = second
			}
			want := liveFacingSplineDuration(g.character.GUID, previous, row.pose, g.splineID, row.splineDuration)
			if !bytes.Equal(got, want) {
				t.Fatalf("spline changed pose, heading or cadence: got %x want %x", got, want)
			}
		default:
			if got != nil {
				t.Fatal("same-pose stop replaced a finite spline unnecessarily")
			}
		}
	}
}

func TestFollowGaitReanchorsAfterUnsupportedOrDiscontinuousGround(t *testing.T) {
	for _, test := range []string{"wrong mover", "flight", "truncated", "queued", "simultaneous", "gap", "large jump"} {
		t.Run(test, func(t *testing.T) {
			g, p := testGroundGait(t)
			_, _ = g.project(opcode.MSGMoveStartForward, gaitSample(t, 3, p, 1), time.Second, 0)
			next := p
			next.X++
			at, late := 1200*time.Millisecond, time.Duration(0)
			move := gaitSample(t, 3, next, 1)
			var want uint16 = opcode.MSGMoveTeleportAck
			switch test {
			case "wrong mover":
				move, want = gaitSample(t, 7, next, 1), 0
			case "flight":
				move, want = gaitSample(t, 3, next, 0x01000000), 0
			case "truncated":
				move, want = move[:len(move)-1], 0
			case "queued":
				late = 200 * time.Millisecond
			case "simultaneous":
				at = time.Second
			case "gap":
				at = 2 * time.Second
			case "large jump":
				next.X += 30
				move = gaitSample(t, 3, next, 1)
			}
			got, _ := g.project(opcode.MSGMoveHeartbeat, move, at, late)
			if got != want {
				t.Fatalf("opcode %#x, want %#x", got, want)
			}
			if want == 0 {
				got, _ = g.project(opcode.MSGMoveHeartbeat, gaitSample(t, 3, next, 0), at+time.Second/4, 0)
				if got != opcode.MSGMoveTeleportAck {
					t.Fatalf("valid self resumption after unknown lineage did not anchor: %#x", got)
				}
			}
		})
	}
}

func TestFollowGaitYieldsToSourceControlAndEpochs(t *testing.T) {
	g, p := testGroundGait(t)
	now := time.Second
	check := func(opcodeIn, want uint16) {
		t.Helper()
		p.X++
		now += followSplineWindow
		got, _ := g.project(opcodeIn, gaitSample(t, 3, p, 0), now, 0)
		if got != want {
			t.Fatalf("sample %v opcode %#x, want %#x", now, got, want)
		}
	}
	server := func(op uint16, body []byte) {
		t.Helper()
		g.observeServer(capturePacket{Opcode: op, Payload: body}, now)
	}
	self := packedGUID(3)
	foreign := packedGUID(7)
	check(opcode.MSGMoveHeartbeat, opcode.MSGMoveTeleportAck)
	server(opcode.SMSGClientControlUpdate, append(foreign, 0))
	server(opcode.SMSGMonsterMove, liveFacingSplineGUID(7, p, p, 1))
	check(opcode.MSGMoveHeartbeat, opcode.SMSGMonsterMove)
	server(opcode.SMSGClientControlUpdate, append(self, 0))
	check(opcode.MSGMoveHeartbeat, 0)
	server(opcode.SMSGClientControlUpdate, append(self, 1))
	check(opcode.MSGMoveHeartbeat, opcode.MSGMoveTeleportAck)
	server(opcode.SMSGForceMoveRoot, binary.LittleEndian.AppendUint32(self, 0))
	check(opcode.MSGMoveHeartbeat, 0)
	server(opcode.SMSGForceMoveUnroot, binary.LittleEndian.AppendUint32(self, 1))
	check(opcode.MSGMoveHeartbeat, opcode.MSGMoveTeleportAck)
	server(opcode.SMSGMonsterMoveTransport, self)
	check(opcode.MSGMoveHeartbeat, 0)
	server(opcode.SMSGClientControlUpdate, append(self, 1))
	check(opcode.MSGMoveHeartbeat, 0)
	stop := liveFacingSplineGUID(3, p, p, 2)
	server(opcode.SMSGMonsterMove, append(stop[:len(self)+17], 1))
	check(opcode.MSGMoveHeartbeat, opcode.MSGMoveTeleportAck)
	server(opcode.SMSGMoveKnockBack, append(self, make([]byte, 20)...))
	check(opcode.MSGMoveHeartbeat, 0)
	server(opcode.SMSGClientControlUpdate, append(self, 1))
	check(opcode.MSGMoveHeartbeat, 0)
	server(opcode.SMSGForceMoveRoot, binary.LittleEndian.AppendUint32(self, 2))
	server(opcode.SMSGClientControlUpdate, append(self, 0))
	landing, err := movementinfo.MoverFrame(3, movementinfo.Info{X: p.X, Y: p.Y, Z: p.Z, Orientation: p.Orientation, FallTime: 183})
	if err != nil {
		t.Fatal(err)
	}
	if op, _ := g.project(opcode.MSGMoveFallLand, landing, now+time.Millisecond, 0); op != 0 {
		t.Fatal("landing overrode the authoritative knockback")
	}
	check(opcode.MSGMoveHeartbeat, 0)
	server(opcode.SMSGClientControlUpdate, append(self, 1))
	server(opcode.SMSGForceMoveUnroot, binary.LittleEndian.AppendUint32(self, 3))
	check(opcode.MSGMoveHeartbeat, opcode.MSGMoveTeleportAck)
	server(opcode.MSGMoveTeleportAck, liveSelfMove(g.character, p, 9, 12))
	check(opcode.MSGMoveHeartbeat, opcode.MSGMoveTeleportAck)
	server(opcode.SMSGTransferPending, binary.LittleEndian.AppendUint32(nil, p.MapID))
	check(opcode.MSGMoveHeartbeat, 0)
	server(opcode.SMSGNewWorld, liveWorldPosition(p)) // Same map is still a new visit.
	check(opcode.MSGMoveHeartbeat, 0)
	server(opcode.SMSGUpdateObject, liveSelfCreate(g.character, p, 0))
	check(opcode.MSGMoveHeartbeat, opcode.MSGMoveTeleportAck)
	server(opcode.SMSGUpdateObject, []byte{1}) // No partial lineage from a malformed batch.
	check(opcode.MSGMoveHeartbeat, 0)
}

func TestFollowGaitCutsAnActiveSplineToAnExactStopOrOverlappingPose(t *testing.T) {
	for _, input := range []uint16{opcode.MSGMoveStop, opcode.MSGMoveHeartbeat} {
		g, first := testGroundGait(t)
		next := first
		next.X++
		g.project(opcode.MSGMoveStartForward, gaitSample(t, 3, first, 1), time.Second, 0)
		op, body := g.project(opcode.MSGMoveHeartbeat, gaitSample(t, 3, next, 1), 1200*time.Millisecond, 22*time.Millisecond)
		if op != opcode.SMSGMonsterMove || !bytes.Equal(body, liveFacingSplineDuration(3, first, next, 1, 178)) {
			t.Fatalf("spline did not deduct positive lateness: %#x %x", op, body)
		}
		if input == opcode.MSGMoveHeartbeat {
			next.X += .5
		}
		op, body = g.project(input, gaitSample(t, 3, next, 0), 1250*time.Millisecond, 0)
		if op != opcode.MSGMoveTeleportAck || !bytes.Equal(body, liveSelfMove(g.character, next, 1, 1250)) || g.activeTo != 0 {
			t.Fatalf("active spline did not yield to the exact new sample: %#x %x", op, body)
		}
		if op, _ := g.project(opcode.MSGMoveStop, gaitSample(t, 3, next, 0), 1450*time.Millisecond, 0); op != 0 {
			t.Fatal("a settled duplicate STOP emitted another frame")
		}
	}
}

func TestFollowGaitUsesOnlyKnownFiniteSourceSplineExpiry(t *testing.T) {
	for _, name := range []string{"finite movement", "finite facing", "unknown tail"} {
		t.Run(name, func(t *testing.T) {
			g, prior := testGroundGait(t)
			next := prior
			next.Orientation += 1
			if name == "finite movement" {
				next.X++
			}
			body := liveFacingSplineGUID(3, prior, next, 2)
			if name == "unknown tail" {
				body = append(body, 0)
			}
			g.observeServer(capturePacket{Opcode: opcode.SMSGMonsterMove, Payload: body}, time.Second)
			sample := gaitSample(t, 3, next, 0)
			if op, _ := g.project(opcode.MSGMoveHeartbeat, sample, time.Second, 0); op != 0 {
				t.Fatal("active source spline was overwritten")
			}
			want := uint16(opcode.MSGMoveTeleportAck)
			if name == "unknown tail" {
				want = 0
			}
			if op, _ := g.project(opcode.MSGMoveHeartbeat, sample, 1250*time.Millisecond, 0); op != want {
				t.Fatalf("source spline completion opcode %#x, want %#x", op, want)
			}
		})
	}
}

func TestFollowGaitDistinctSettledStopHasNoNewGait(t *testing.T) {
	g, first := testGroundGait(t)
	next := first
	next.X++
	g.project(opcode.MSGMoveStartForward, gaitSample(t, 3, first, 1), time.Second, 0)
	g.project(opcode.MSGMoveHeartbeat, gaitSample(t, 3, next, 1), 1200*time.Millisecond, 0)
	next.X += .25
	op, body := g.project(opcode.MSGMoveStop, gaitSample(t, 3, next, 0), 1450*time.Millisecond, 0)
	if op != opcode.MSGMoveTeleportAck || !bytes.Equal(body, liveSelfMove(g.character, next, 1, 1450)) {
		t.Fatalf("settled stop did not land exactly without starting gait: %#x %x", op, body)
	}
}

func TestFollowGaitStopsOnlyForAuthorityOverTheOwnActiveSpline(t *testing.T) {
	for _, authority := range []uint16{opcode.SMSGClientControlUpdate, opcode.SMSGForceMoveRoot} {
		g, first := testGroundGait(t)
		next := first
		next.X++
		at := 1200 * time.Millisecond
		g.project(opcode.MSGMoveStartForward, gaitSample(t, 3, first, 1), time.Second, 0)
		g.project(opcode.MSGMoveHeartbeat, gaitSample(t, 3, next, 1), at, 0)
		payload := func(guid uint64) []byte {
			mover := packedGUID(guid)
			if authority == opcode.SMSGForceMoveRoot {
				return binary.LittleEndian.AppendUint32(mover, 0)
			}
			return append(mover, 0)
		}
		if stop := g.stopBeforeAuthority(capturePacket{Opcode: authority, Payload: payload(7)}, at); stop != nil {
			t.Fatal("foreign authority altered the watched avatar")
		}
		end := liveWorldPosition(next)
		want := append(liveSplinePrefix(3, end[4:16], 1), 1)
		packet := capturePacket{Opcode: authority, Payload: payload(3)}
		if stop := g.stopBeforeAuthority(packet, at); !bytes.Equal(stop, want) {
			t.Fatalf("did not stop at last known endpoint: %x, want %x", stop, want)
		}
		if stop := g.stopBeforeAuthority(packet, at); stop != nil {
			t.Fatal("repeated authority stopped a spline twice")
		}
	}
}

func TestFollowGaitStrafeStopOnlyEndsGaitWithoutTranslation(t *testing.T) {
	for _, test := range []struct {
		name  string
		at    time.Duration
		shift float32
		flags uint32
		want  uint16
	}{
		{"same pose while active", 1250 * time.Millisecond, 0, 0, opcode.MSGMoveTeleportAck},
		{"new endpoint while active", 1250 * time.Millisecond, .25, 0, opcode.MSGMoveTeleportAck},
		{"same pose after settling", 1450 * time.Millisecond, 0, 0, 0},
		{"new endpoint after settling", 1450 * time.Millisecond, .25, 0x10, opcode.MSGMoveTeleportAck},
		{"still forward", 1450 * time.Millisecond, .25, 1, opcode.SMSGMonsterMove},
		{"still backward", 1450 * time.Millisecond, .25, 2, opcode.SMSGMonsterMove},
	} {
		t.Run(test.name, func(t *testing.T) {
			g, first := testGroundGait(t)
			next := first
			next.X++
			g.project(opcode.MSGMoveStartStrafeLeft, gaitSample(t, 3, first, 4), time.Second, 0)
			g.project(opcode.MSGMoveHeartbeat, gaitSample(t, 3, next, 4), 1200*time.Millisecond, 0)
			end := next
			end.X += test.shift
			op, body := g.project(opcode.MSGMoveStopStrafe, gaitSample(t, 3, end, test.flags), test.at, 0)
			if op != test.want {
				t.Fatalf("projected opcode %#x, want %#x", op, test.want)
			}
			switch op {
			case opcode.MSGMoveTeleportAck:
				want := liveSelfMove(g.character, end, 1, uint32(test.at.Milliseconds()))
				if !bytes.Equal(body, want) || g.activeTo != 0 {
					t.Fatalf("strafe stop did not cut to its exact endpoint: %x, want %x", body, want)
				}
			case opcode.SMSGMonsterMove:
				want := liveFacingSplineDuration(3, next, end, 2, 250)
				if !bytes.Equal(body, want) {
					t.Fatalf("remaining translation lost its ordinary spline: %x, want %x", body, want)
				}
			}
		})
	}
}
