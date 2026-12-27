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
	return testGroundGaitFor(t, 3)
}

func testGroundGaitFor(t *testing.T, guid uint64) (*followGroundGait, ViewPose) {
	t.Helper()
	actor := ViewCharacter{GUID: guid, Race: 1, Class: 1}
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
	return gaitSampleAt(t, who, pose, flags, 1)
}

func gaitSampleAt(t *testing.T, who uint64, pose ViewPose, flags, clock uint32) []byte {
	t.Helper()
	data, err := movementinfo.MoverFrame(who, movementinfo.Info{
		Flags: flags, Time: clock, X: pose.X, Y: pose.Y, Z: pose.Z, Orientation: pose.Orientation,
	})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestFollowGaitRelaysContinuousOwnedGroundMovement(t *testing.T) {
	for _, guid := range []uint64{1, 3} {
		g, p := testGroundGaitFor(t, guid)
		check := func(op uint16, flags, clock uint32, at, late time.Duration) {
			t.Helper()
			original := gaitSampleAt(t, guid, p, flags, clock)
			out, body := g.relay(op, original, at, late)
			if out != op || !bytes.Equal(body, original) {
				t.Fatalf("GUID %d at %s: got %#x %x, want original %#x %x", guid, at, out, body, op, original)
			}
		}
		at := time.Second
		clock := uint32(731000)
		check(opcode.MSGMoveStartForward, 1, clock, at, 0)
		for i := 0; i < 33; i++ {
			gap := []time.Duration{214*time.Millisecond + 73*time.Microsecond, 213*time.Millisecond + 147*time.Microsecond,
				232*time.Millisecond + 19*time.Microsecond, 215*time.Millisecond + 511*time.Microsecond}[i%4]
			at += gap
			clock += uint32(gap.Milliseconds())
			p.X += .98
			p.Z -= .03
			check(opcode.MSGMoveHeartbeat, 1, clock, at, 5*time.Millisecond)
			if i == 4 {
				p.Orientation += .01
				check(opcode.MSGMoveSetFacing, 1, clock, at, 5*time.Millisecond)
			}
		}
		check(opcode.MSGMoveStartStrafeLeft, 5, clock, at, 5*time.Millisecond)
		check(opcode.MSGMoveStopStrafe, 1, clock, at, 5*time.Millisecond)
		if !g.moving {
			t.Fatal("strafe release retired retained forward motion")
		}
		check(opcode.MSGMoveStartTurnLeft, 0x11, clock, at, 5*time.Millisecond)
		check(opcode.MSGMoveStop, 0, clock, at, 5*time.Millisecond)
		if g.moving {
			t.Fatal("ordinary STOP left local prediction active")
		}
	}
}

func TestFollowGaitReanchorsAfterUnsupportedOrDiscontinuousGround(t *testing.T) {
	for _, name := range []string{"wrong mover", "flight", "truncated", "transport", "swim opcode", "jump opcode", "simultaneous", "gap", "large jump"} {
		t.Run(name, func(t *testing.T) {
			g, first := testGroundGait(t)
			const lastClock, nextClock = 411923, 412123
			g.relay(opcode.MSGMoveStartForward, gaitSampleAt(t, 3, first, 1, lastClock), time.Second, 0)
			next := first
			next.X++
			at := 1200 * time.Millisecond
			in := uint16(opcode.MSGMoveHeartbeat)
			move := gaitSampleAt(t, 3, next, 1, nextClock)
			stopAt, stopClock := next, uint32(nextClock)
			switch name {
			case "wrong mover":
				move = gaitSample(t, 7, next, 1)
			case "flight":
				move = gaitSampleAt(t, 3, next, 0x01000000, nextClock)
				stopAt, stopClock = first, lastClock
			case "truncated":
				move = move[:len(move)-1]
				stopAt, stopClock = first, lastClock
			case "transport":
				var err error
				move, err = movementinfo.MoverFrame(3, movementinfo.Info{
					Flags: 0x201, Time: nextClock, X: next.X, Y: next.Y, Z: next.Z, Orientation: next.Orientation,
					TransportPresent: true, Transport: movementinfo.Transport{GUID: 4},
				})
				if err != nil {
					t.Fatal(err)
				}
				stopAt, stopClock = first, lastClock
			case "swim opcode":
				in, stopAt, stopClock = opcode.MSGMoveStartSwim, first, lastClock
			case "jump opcode":
				in, stopAt, stopClock = opcode.MSGMoveJump, first, lastClock
			case "simultaneous":
				at = time.Second
			case "gap":
				at = 2 * time.Second
			case "large jump":
				next.X += 30
				move, stopAt = gaitSampleAt(t, 3, next, 1, nextClock), next
			}
			op, body := g.relay(in, move, at, 0)
			if name == "wrong mover" {
				if op != 0 || body != nil || !g.moving {
					t.Fatal("foreign movement changed the owned prediction")
				}
				return
			}
			want := liveSelfMove(g.character, stopAt, 0, stopClock)
			if op != opcode.MSGMoveTeleportAck || !bytes.Equal(body, want) || g.moving {
				t.Fatalf("ground prediction did not stop at the trusted pose: %#x %x, want %#x %x", op, body, opcode.MSGMoveTeleportAck, want)
			}
			move = gaitSampleAt(t, 3, next, 1, nextClock+250)
			if op, body := g.relay(opcode.MSGMoveHeartbeat, move, at+time.Second/4, 0); op != opcode.MSGMoveStartForward || !bytes.Equal(body, move) {
				t.Fatalf("valid movement did not resume after requalification: %#x %x", op, body)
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
		now += snapshotInterval
		got, _ := g.relay(opcodeIn, gaitSample(t, 3, p, 0), now, 0)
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
	check(opcode.MSGMoveHeartbeat, opcode.MSGMoveHeartbeat)
	server(opcode.SMSGClientControlUpdate, append(foreign, 0))
	server(opcode.SMSGMonsterMove, liveFacingSplineGUID(7, p, p, 1))
	check(opcode.MSGMoveHeartbeat, opcode.MSGMoveHeartbeat)
	server(opcode.SMSGClientControlUpdate, append(self, 0))
	check(opcode.MSGMoveHeartbeat, 0)
	server(opcode.SMSGClientControlUpdate, append(self, 1))
	check(opcode.MSGMoveHeartbeat, opcode.MSGMoveHeartbeat)
	server(opcode.SMSGForceMoveRoot, binary.LittleEndian.AppendUint32(self, 0))
	check(opcode.MSGMoveHeartbeat, 0)
	server(opcode.SMSGForceMoveUnroot, binary.LittleEndian.AppendUint32(self, 1))
	check(opcode.MSGMoveHeartbeat, opcode.MSGMoveHeartbeat)
	server(opcode.SMSGMonsterMoveTransport, self)
	check(opcode.MSGMoveHeartbeat, 0)
	server(opcode.SMSGClientControlUpdate, append(self, 1))
	check(opcode.MSGMoveHeartbeat, 0)
	stop := liveFacingSplineGUID(3, p, p, 2)
	server(opcode.SMSGMonsterMove, append(stop[:len(self)+17], 1))
	check(opcode.MSGMoveHeartbeat, opcode.MSGMoveHeartbeat)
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
	if op, _ := g.relay(opcode.MSGMoveFallLand, landing, now+time.Millisecond, 0); op != 0 {
		t.Fatal("landing overrode the authoritative knockback")
	}
	check(opcode.MSGMoveHeartbeat, 0)
	server(opcode.SMSGClientControlUpdate, append(self, 1))
	server(opcode.SMSGForceMoveUnroot, binary.LittleEndian.AppendUint32(self, 3))
	check(opcode.MSGMoveHeartbeat, opcode.MSGMoveHeartbeat)
	server(opcode.MSGMoveTeleportAck, liveSelfMove(g.character, p, 9, 12))
	check(opcode.MSGMoveHeartbeat, opcode.MSGMoveHeartbeat)
	server(opcode.SMSGTransferPending, binary.LittleEndian.AppendUint32(nil, p.MapID))
	check(opcode.MSGMoveHeartbeat, 0)
	server(opcode.SMSGNewWorld, liveWorldPosition(p)) // Same map is still a new visit.
	check(opcode.MSGMoveHeartbeat, 0)
	server(opcode.SMSGUpdateObject, liveSelfCreate(g.character, p, 0))
	check(opcode.MSGMoveHeartbeat, opcode.MSGMoveHeartbeat)
	server(opcode.SMSGUpdateObject, []byte{1}) // No partial lineage from a malformed batch.
	check(opcode.MSGMoveHeartbeat, 0)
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
			if op, _ := g.relay(opcode.MSGMoveHeartbeat, sample, time.Second, 0); op != 0 {
				t.Fatal("active source spline was overwritten")
			}
			want := uint16(opcode.MSGMoveHeartbeat)
			if name == "unknown tail" {
				want = 0
			}
			if op, _ := g.relay(opcode.MSGMoveHeartbeat, sample, 1250*time.Millisecond, 0); op != want {
				t.Fatalf("source spline completion opcode %#x, want %#x", op, want)
			}
		})
	}
}

func TestFollowGaitWalksOnAfterAFlightHasArrived(t *testing.T) {
	circle := midFlight(3, 3, 250)
	circle[len(packedGUID(3))+18+2] |= 0x08 // Cyclic.
	for name, test := range map[string]struct {
		body []byte
		ends bool
	}{
		"several points": {midFlight(3, 3, 250), true},
		"the last point": {midFlight(3, 1, 250), true},
		"cut off":        {midFlight(3, 3, 250)[:60], false},
		"a circle":       {circle, false},
	} {
		t.Run(name, func(t *testing.T) {
			g, ground := testGroundGait(t)
			g.observeServer(capturePacket{Opcode: opcode.SMSGMonsterMove, Payload: test.body}, time.Second)
			sample := gaitSample(t, 3, ground, 0)
			if op, _ := g.relay(opcode.MSGMoveHeartbeat, sample, 1100*time.Millisecond, 0); op != 0 {
				t.Fatal("a step in the middle of the flight")
			}
			// No packet tells of the landing.
			if op, _ := g.relay(opcode.MSGMoveHeartbeat, sample, 1250*time.Millisecond, 0); (op != 0) != test.ends {
				t.Fatalf("the first step after the landing: %#x", op)
			}
		})
	}
}

func TestFollowGaitRelaysAFirstStopAfterCreate(t *testing.T) {
	g, first := testGroundGait(t)
	first.X += .25
	body := gaitSampleAt(t, 3, first, 0, 13000)
	if op, got := g.relay(opcode.MSGMoveStop, body, time.Second, 0); op != opcode.MSGMoveStop || !bytes.Equal(got, body) || g.moving {
		t.Fatalf("first ground stop lost its original frame: %#x %x", op, got)
	}
}

func TestFollowGaitStopsOnlyForAuthorityOverTheOwnPrediction(t *testing.T) {
	for _, authority := range []uint16{opcode.SMSGClientControlUpdate, opcode.SMSGForceMoveRoot, opcode.MSGMoveRoot} {
		g, first := testGroundGait(t)
		next := first
		next.X++
		at := 1200 * time.Millisecond
		g.relay(opcode.MSGMoveStartForward, gaitSample(t, 3, first, 1), time.Second, 0)
		const recordedClock = 218412
		g.relay(opcode.MSGMoveHeartbeat, gaitSampleAt(t, 3, next, 1, recordedClock), at, 0)
		payload := func(guid uint64) []byte {
			mover := packedGUID(guid)
			switch authority {
			case opcode.SMSGForceMoveRoot:
				return binary.LittleEndian.AppendUint32(mover, 0)
			case opcode.MSGMoveRoot:
				return gaitSample(t, guid, next, 0x800)
			default:
				return append(mover, 0)
			}
		}
		if stop := g.stopBeforeAuthority(capturePacket{Opcode: authority, Payload: payload(7)}); stop != nil {
			t.Fatal("foreign authority altered the watched avatar")
		}
		want := liveSelfMove(g.character, next, 0, recordedClock)
		packet := capturePacket{Opcode: authority, Payload: payload(3)}
		if stop := g.stopBeforeAuthority(packet); !bytes.Equal(stop, want) {
			t.Fatalf("did not stop at last known endpoint: %x, want %x", stop, want)
		}
		if stop := g.stopBeforeAuthority(packet); stop != nil {
			t.Fatal("repeated authority stopped prediction twice")
		}
	}
}

func TestFollowGaitIgnoresClientAcknowledgmentsDuringPrediction(t *testing.T) {
	g, first := testGroundGait(t)
	start := gaitSampleAt(t, 3, first, 1, 52000)
	g.relay(opcode.MSGMoveStartForward, start, time.Second, 0)
	before := *g
	for _, op := range []uint16{opcode.CMSGForceMoveRootAck, opcode.CMSGForceMoveUnrootAck,
		opcode.MSGMoveTeleportAck, opcode.CMSGSetActiveMover, opcode.CMSGAttackswing} {
		if got, body := g.relay(op, start, 2*time.Second, 0); got != 0 || body != nil || *g != before {
			t.Fatalf("client-only opcode %#x entered the movement relay or altered its state", op)
		}
	}
}

// A packet that left a little late stopped the legs of a running character,
// which then slid on until its next turn.
func TestFollowGaitKeepsALateRunnerRunning(t *testing.T) {
	g, p := testGroundGait(t)
	at := time.Second
	g.relay(opcode.MSGMoveStartForward, gaitSampleAt(t, 3, p, 1, 1000), at, 0)
	for i, step := range []struct {
		op   uint16
		gap  time.Duration
		late time.Duration
	}{
		{opcode.MSGMoveHeartbeat, 100 * time.Millisecond, 110 * time.Millisecond},
		{opcode.MSGMoveSetFacing, 20 * time.Millisecond, 90 * time.Millisecond},
		{opcode.MSGMoveHeartbeat, 80 * time.Millisecond, 2 * time.Second},
	} {
		at += step.gap
		p.X += .5
		move := gaitSampleAt(t, 3, p, 1, 1000+uint32(i))
		if op, body := g.relay(step.op, move, at, step.late); op != step.op || !bytes.Equal(body, move) || !g.moving {
			t.Fatalf("step %d: a late packet became %#x %x", i, op, body)
		}
	}
}

func TestFollowGaitStartsAPlacedRunnerOnce(t *testing.T) {
	for flags, want := range map[uint32]uint16{
		0x1: opcode.MSGMoveStartForward, 0x2: opcode.MSGMoveStartBackward,
		0x4: opcode.MSGMoveStartStrafeLeft, 0x8: opcode.MSGMoveStartStrafeRight,
		0x10: opcode.MSGMoveHeartbeat, 0: opcode.MSGMoveHeartbeat,
	} {
		g, p := testGroundGait(t)
		g.relay(opcode.MSGMoveStartForward, gaitSampleAt(t, 3, p, 1, 1), time.Second, 0)
		p.X += 30
		if op, _ := g.relay(opcode.MSGMoveHeartbeat, gaitSampleAt(t, 3, p, flags, 2), 1100*time.Millisecond, 0); op != opcode.MSGMoveTeleportAck {
			t.Fatalf("flags %#x: a jump of 30 yards was not placed: %#x", flags, op)
		}
		for i, expected := range []uint16{want, opcode.MSGMoveHeartbeat} {
			p.X += .5
			at := 1200*time.Millisecond + time.Duration(i)*100*time.Millisecond
			if op, _ := g.relay(opcode.MSGMoveHeartbeat, gaitSampleAt(t, 3, p, flags, 3), at, 0); op != expected {
				t.Fatalf("flags %#x, packet %d after the placement: %#x, want %#x", flags, i, op, expected)
			}
		}
	}
}

func TestFollowGaitRelaysASwimmerWithItsDepthAndPitch(t *testing.T) {
	g, p := testGroundGait(t)
	at := time.Second
	step := func(op uint16, flags uint32, moving bool) {
		t.Helper()
		at += 200 * time.Millisecond
		p.X++
		p.Z -= .5
		body, err := movementinfo.MoverFrame(3, movementinfo.Info{Flags: flags, Time: uint32(at.Milliseconds()),
			X: p.X, Y: p.Y, Z: p.Z, Orientation: p.Orientation, Pitch: -.4, PitchPresent: flags&0x200000 != 0})
		if err != nil {
			t.Fatal(err)
		}
		if out, got := g.relay(op, body, at, 0); out != op || !bytes.Equal(got, body) || g.moving != moving {
			t.Fatalf("%#x with flags %#x came out as %#x %x, moving %v", op, flags, out, got, g.moving)
		}
	}
	step(opcode.MSGMoveStartForward, 1, true)
	step(opcode.MSGMoveStartSwim, 0x200001, true)
	step(opcode.MSGMoveSetPitch, 0x200001, true)
	step(opcode.MSGMoveHeartbeat, 0x200001, true)
	step(opcode.MSGMoveStop, 0x200000, false)
	step(opcode.MSGMoveStartAscend, 0x600000, true)
	step(opcode.MSGMoveStopAscend, 0x200000, false)
	step(opcode.MSGMoveStartForward, 0x200001, true)
	step(opcode.MSGMoveStopSwim, 1, true)
	step(opcode.MSGMoveHeartbeat, 1, true)
}

func TestFollowGaitWalksOnAfterAFearAroundACorner(t *testing.T) {
	g, p := testGroundGait(t)
	// The end in full and two points between in four bytes each.
	body := liveFacingSplineGUID(3, p, ViewPose{MapID: p.MapID, X: p.X + 5, Y: p.Y, Z: p.Z}, 1)
	head := len(packedGUID(3)) + 17
	fear := append(append([]byte{}, body[:head]...), 0)
	fear = append(fear, body[head+5:]...)
	binary.LittleEndian.PutUint32(fear[head+9:], 3)
	fear = append(fear, make([]byte, 8)...)
	g.observeServer(capturePacket{Opcode: opcode.SMSGClientControlUpdate, Payload: append(packedGUID(3), 0)}, time.Second)
	g.observeServer(capturePacket{Opcode: opcode.SMSGMonsterMove, Payload: fear}, time.Second)
	g.observeServer(capturePacket{Opcode: opcode.SMSGClientControlUpdate, Payload: append(packedGUID(3), 1)}, 1250*time.Millisecond)
	if op, _ := g.relay(opcode.MSGMoveHeartbeat, gaitSample(t, 3, p, 0), 1300*time.Millisecond, 0); op != opcode.MSGMoveHeartbeat {
		t.Fatalf("still standing after the fear: %#x", op)
	}
}
