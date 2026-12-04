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
	g.observeServer(capturePacket{Opcode: opcode.SMSGLoginVerifyWorld, Payload: liveWorldPosition(start)})
	if !g.observeServer(capturePacket{Opcode: opcode.SMSGUpdateObject, Payload: liveSelfCreate(actor, start, 0)}) {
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
		g.observeServer(capturePacket{Opcode: op, Payload: body})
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
	server(opcode.SMSGMonsterMove, liveFacingSplineGUID(3, p, p, 2))
	check(opcode.MSGMoveHeartbeat, 0)
	stop := liveFacingSplineGUID(3, p, p, 2)
	server(opcode.SMSGMonsterMove, append(stop[:len(self)+17], 1))
	check(opcode.MSGMoveHeartbeat, opcode.MSGMoveTeleportAck)
	server(opcode.SMSGMoveKnockBack, append(self, make([]byte, 20)...))
	check(opcode.MSGMoveHeartbeat, 0)
	check(opcode.MSGMoveFallLand, 0)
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
