package buddyworld

import (
	"context"
	"encoding/binary"
	"math"
	"strconv"
	"testing"
	"time"

	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// Retain the literal primary-protocol header/destination; append wire words,
// not a production path encoder. Count includes destination, excludes start.
func linearWords(t *testing.T, words []uint32) []byte {
	t.Helper()
	p := append([]byte(nil), splineLiteral(t, monsterLinearGolden)[:48]...)
	binary.LittleEndian.PutUint32(p[32:], uint32(len(words)+1))
	for _, word := range words {
		p = binary.LittleEndian.AppendUint32(p, word)
	}
	return p
}

func TestReceivedLinearPathKeepsStartSignedNodesAndDestination(t *testing.T) {
	s := splineRig(t)
	p := linearWords(t, []uint32{0x00801002, 0x801ffc00, 0x7fe003ff, 0xffffffff})
	r := packet(t, s, opcode.SMSGMonsterMove, p)
	c := r.QuestGivers[0]
	want := [][3]float32{{10, 20, 30}, {11.5, 21.5, 31.5}, {268, -233.75, 160}, {-243.75, 278, -95.75}, {12.25, 22.25, 32.25}, {14, 24, 34}}
	if r.MalformedPackets != 0 || !c.Trajectory.LinearPathKnown || c.Trajectory.NodeCount != 5 || len(c.Trajectory.LinearPath) != len(want) {
		t.Fatal(c.Trajectory, r.MalformedPackets)
	}
	for i, node := range c.Trajectory.LinearPath {
		if [3]float32{node.X, node.Y, node.Z} != want[i] {
			t.Fatalf("node%d: got%v want%v", i, node, want[i])
		}
	}
	beforeRevision := c.PositionRevision
	c.Trajectory.LinearPath[1].X = 999
	now := s.now()
	s.now = func() time.Time { return now.Add(2 * time.Second) }
	after, err := s.Snapshot(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	c = after.QuestGivers[0]
	if c.Trajectory.LinearPath[1].X != 11.5 || c.Trajectory.AgeMs != 2000 || c.PositionAgeMs != 2000 || c.PositionRevision != beforeRevision || c.X != 10 || c.Y != 20 || c.Z != 30 {
		t.Fatal("snapshot aliased geometry or refreshed/predicted received pose", c)
	}
}

// A rejected newer order does not commit raw fields, but its unread body
// withdraws the old path's active qualification. History is still exact.
func retainedPathAfterUnread(before *worldv1.CreatureState) *worldv1.CreatureState {
	want := proto.Clone(before).(*worldv1.CreatureState)
	want.Trajectory.LinearPathKnown = false
	return want
}

func TestReceivedLinearPathBoundsRetainNoTruncatedPath(t *testing.T) {
	for _, nodes := range []int{1, 127, 128, 129, maxBlocks} {
		t.Run(strconv.Itoa(nodes), func(t *testing.T) {
			s := splineRig(t)
			r := packet(t, s, opcode.SMSGMonsterMove, linearWords(t, make([]uint32, nodes-1)))
			v := r.QuestGivers[0].Trajectory
			if r.MalformedPackets != 0 || v.NodeCount != uint32(nodes) || !v.LinearPathKnown {
				t.Fatal(v, r.MalformedPackets)
			}
			if len(v.LinearPath) != nodes+1 {
				t.Fatal("accepted geometry was truncated/presented as complete", v)
			}
		})
	}
	s := splineRig(t)
	before := packet(t, s, opcode.SMSGMonsterMove, linearWords(t, nil)).QuestGivers[0]
	after := packet(t, s, opcode.SMSGMonsterMove, linearWords(t, make([]uint32, maxBlocks)))
	if after.MalformedPackets != 1 || !proto.Equal(retainedPathAfterUnread(before), after.QuestGivers[0]) {
		t.Fatal("accepted4097 wire nodes beyond the existing parser bound", after)
	}
}

func TestReceivedLinearPathFullyValidatesAcceptedTail(t *testing.T) {
	base := linearWords(t, nil)
	for _, nodes := range []int{2, 128, maxBlocks} {
		full := linearWords(t, make([]uint32, nodes-1))
		for _, bad := range [][]byte{full[:len(full)-1], append(append([]byte(nil), full...), 0)} {
			s := splineRig(t)
			before := packet(t, s, opcode.SMSGMonsterMove, base).QuestGivers[0]
			after := packet(t, s, opcode.SMSGMonsterMove, bad)
			if after.MalformedPackets != 1 || !proto.Equal(retainedPathAfterUnread(before), after.QuestGivers[0]) {
				t.Fatal("malformed tail partially replaced prior path", nodes, after)
			}
		}
	}
	// Every decoded point is validated, including nodes beyond the old arbitrary128 threshold.
	for _, nodes := range []int{2, 128} {
		bad := linearWords(t, make([]uint32, nodes-1))
		binary.LittleEndian.PutUint32(bad[7:], math.Float32bits(999999))
		binary.LittleEndian.PutUint32(bad[36:], math.Float32bits(999999))
		binary.LittleEndian.PutUint32(bad[len(bad)-4:], 0x400) // x=-256 -> beyond valid coordinate bounds.
		s := splineRig(t)
		before := packet(t, s, opcode.SMSGMonsterMove, base).QuestGivers[0]
		after := packet(t, s, opcode.SMSGMonsterMove, bad)
		if after.MalformedPackets != 1 || !proto.Equal(retainedPathAfterUnread(before), after.QuestGivers[0]) {
			t.Fatal("invalid packed geometry escaped bounded validation", nodes, after)
		}
	}
}

func TestReceivedLinearPathUnreadSupersessionPreservesHistory(t *testing.T) {
	base := linearWords(t, []uint32{0x00801002})
	next := linearWords(t, []uint32{0x801ffc00, 0x7fe003ff})
	for _, tc := range []struct {
		name     string
		op       uint32
		payload  []byte
		withdraw bool
	}{
		{"truncated_keyed_monster", opcode.SMSGMonsterMove, next[:len(next)-1], true},
		{"truncated_keyed_transport", opcode.SMSGMonsterMoveTransport, append(packedFixture(npcGUID), 0), true},
		{"truncated_keyed_movement", opcode.MSGMoveHeartbeat, append(packedFixture(npcGUID), 0), true},
		{"malformed_keyed_lifecycle", opcode.SMSGDestroyObject, append(binary.LittleEndian.AppendUint64(nil, npcGUID), 0, 0), true},
		{"foreign_keyed_mover", opcode.SMSGMonsterMove, append(packedFixture(npcGUID+1), 0), false},
		{"undecodable_mover", opcode.SMSGMonsterMove, []byte{0xff}, true},
		{"undecodable_object_batch", opcode.SMSGUpdateObject, []byte{1, 0}, true},
		{"undecodable_compressed_batch", opcode.SMSGCompressedUpdateObject, []byte{1, 0}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := splineRig(t)
			before := packet(t, s, opcode.SMSGMonsterMove, base).QuestGivers[0]
			if !before.Trajectory.LinearPathKnown {
				t.Fatal("fixture lacks qualified received path")
			}
			after := packet(t, s, tc.op, tc.payload)
			want := before
			if tc.withdraw {
				want = retainedPathAfterUnread(before)
			}
			if after.MalformedPackets != 1 || !proto.Equal(want, after.QuestGivers[0]) {
				t.Fatal("unread supersession changed history or retained active path", after)
			}
			// A harmless later value cannot restore a superseded movement proof.
			after = packet(t, s, opcode.SMSGUpdateObject, deltaFixture(npcGUID, map[int]uint32{unitHealth: 99}))
			if after.QuestGivers[0].Trajectory.LinearPathKnown == tc.withdraw {
				t.Fatal("unrelated vitals changed path qualification", after.QuestGivers[0])
			}
			if fresh := packet(t, s, opcode.SMSGMonsterMove, next).QuestGivers[0]; !fresh.Trajectory.LinearPathKnown || fresh.Trajectory.NodeCount != 3 {
				t.Fatal("new complete received order failed to establish its own path", fresh)
			}
		})
	}
}

func TestReceivedLinearPathUnreadScopeMatchesExistingMovementInvalidation(t *testing.T) {
	for _, batch := range []bool{false, true} {
		t.Run(strconv.FormatBool(batch), func(t *testing.T) {
			s := splineRig(t)
			other := npcGUID + 1
			packet(t, s, opcode.SMSGUpdateObject, objectFixture(other, 3, npcFields(2)))
			path := linearWords(t, []uint32{0x00801002})
			packet(t, s, opcode.SMSGMonsterMove, path)
			otherPath := append(packedFixture(other), path[len(packedFixture(npcGUID)):]...)
			packet(t, s, opcode.SMSGMonsterMove, otherPath)
			before := creatureLookup(t, s, npcGUID).RequestedCreature
			otherBefore := creatureLookup(t, s, other).RequestedCreature
			if !before.Trajectory.LinearPathKnown || !otherBefore.Trajectory.LinearPathKnown {
				t.Fatal("fixture lacks two qualified paths")
			}
			op, payload := uint32(opcode.SMSGMonsterMove), append(packedFixture(npcGUID), 0)
			if batch {
				op, payload = opcode.SMSGUpdateObject, []byte{1, 0}
			}
			packet(t, s, op, payload)
			if after := creatureLookup(t, s, npcGUID).RequestedCreature; !proto.Equal(retainedPathAfterUnread(before), after) {
				t.Fatal("keyed mover history changed or path stayed qualified", after)
			}
			wantOther := otherBefore
			if batch {
				wantOther = retainedPathAfterUnread(otherBefore)
			}
			if after := creatureLookup(t, s, other).RequestedCreature; !proto.Equal(wantOther, after) {
				t.Fatal("unread failure invalidated the wrong creature scope", after)
			}
		})
	}
}

func TestReceivedLinearPathQualificationsAndReplacement(t *testing.T) {
	for _, flags := range []uint32{0, 0x1000, 0x4000, 0x08000000, linearPathFlags} {
		s := splineRig(t)
		p := linearWords(t, nil)
		binary.LittleEndian.PutUint32(p[24:], flags)
		if v := packet(t, s, opcode.SMSGMonsterMove, p).QuestGivers[0].Trajectory; !v.LinearPathKnown || len(v.LinearPath) != 2 {
			t.Fatal("known linear flag lost received geometry", flags, v)
		}
	}
	for _, flags := range []uint32{0x200, 0x400, 0x800, 0x2000, 0x40000, 0x80000, 0x100000, 0x200000, 0x400000, 0x800000, 0x1000000, 0x2000000, 0x4000000, 0x10000000} {
		s := splineRig(t)
		packet(t, s, opcode.SMSGMonsterMove, linearWords(t, nil))
		r := packet(t, s, opcode.SMSGMonsterMove, monsterSplineFixture(0, flags))
		v := r.QuestGivers[0].Trajectory
		if r.MalformedPackets != 0 || v.LinearPathKnown || len(v.LinearPath) != 0 || v.NodeCount == 0 {
			t.Fatal("unsafe/unknown mode retained the previous linear geometry", flags, v)
		}
	}
	s := splineRig(t)
	packet(t, s, opcode.SMSGMonsterMove, linearWords(t, nil))
	v := packet(t, s, opcode.SMSGMonsterMove, splineLiteral(t, monsterStopGolden)).QuestGivers[0].Trajectory
	if !v.Stopped || v.LinearPathKnown || len(v.LinearPath) != 0 || v.NodeCount != 0 {
		t.Fatal("STOP retained a superseded path", v)
	}
	// The existing CREATE parser does not retain its actual nodes. Endpoints
	// alone must never manufacture a path.
	p := *s.state.creatures[npcGUID]
	recordCreateSpline(&p, movementinfo.ObjectSpline{Duration: 1000, Nodes: 4, Destination: [3]float32{14, 24, 34}}, s.now())
	v = creatureSnapshot(&p, &s.state, s.now()).Trajectory
	if v.LinearPathKnown || len(v.LinearPath) != 0 {
		t.Fatal("CREATE synthesized unretained path geometry", v)
	}
}

func TestReceivedLinearPathTransportAndCopyOnWriteIsolation(t *testing.T) {
	s := splineRig(t)
	plain := linearWords(t, []uint32{0x00801002})
	transport := append([]byte(nil), plain[:6]...)
	transport = append(transport, packedFixture(0x100000001)...)
	transport = append(transport, 2)
	transport = append(transport, plain[6:]...)
	v := packet(t, s, opcode.SMSGMonsterMoveTransport, transport).QuestGivers[0].Trajectory
	if !v.TransportRelative || v.LinearPathKnown || len(v.LinearPath) != 0 {
		t.Fatal("transport-relative path presented as world geometry", v)
	}
	packet(t, s, opcode.SMSGMonsterMove, plain)
	copy := s.state.clone()
	copy.target(npcGUID).trajectory.linearPath.points[1][0] = 999
	if s.state.creatures[npcGUID].trajectory.linearPath.points[1][0] != 11.5 {
		t.Fatal("copy-on-write changed committed creature path")
	}
	packet(t, s, opcode.SMSGUpdateObject, createFixture(1, vitalFields()))
	packet(t, s, opcode.SMSGMonsterMove, selfSplinePacket(t, monsterLinearGolden))
	// Packet provenance consumes the transient own header. Exercise that
	// pre-consumption copy boundary explicitly using the received geometry.
	original := s.state
	original.players[0].receivedSplineHeader = original.players[0].trajectory
	copy = original.clone()
	copy.players[0].trajectory.linearPath.points[1][0] = 999
	copy.players[0].receivedSplineHeader.linearPath.points[1][1] = 999
	if original.players[0].trajectory.linearPath.points[1][0] != 11.5 || original.players[0].receivedSplineHeader.linearPath.points[1][1] != 21.5 {
		t.Fatal("own received header/path leaked across transactional copies")
	}
}

func TestReceivedLinearPathPublicFieldNumbers(t *testing.T) {
	d := (&worldv1.CreatureTrajectory{}).ProtoReflect().Descriptor().Fields()
	for number, name := range map[int]string{14: "linear_path_known", 15: "linear_path", 16: "node_count"} {
		if f := d.ByName(protoreflect.Name(name)); f == nil || int(f.Number()) != number {
			t.Fatal("trajectory field contract changed", name, f)
		}
	}
}
