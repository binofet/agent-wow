package buddyworld

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/behavior"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/encoding/protojson"
)

func unitRevisionRemoval(guid uint64, outOfRange bool) (uint32, []byte) {
	b := new(bytes.Buffer)
	if outOfRange {
		u32(b, 1)
		b.WriteByte(4)
		u32(b, 1)
		b.Write(packedFixture(guid))
		return opcode.SMSGUpdateObject, b.Bytes()
	}
	_ = binary.Write(b, binary.LittleEndian, guid)
	b.WriteByte(0)
	return opcode.SMSGDestroyObject, b.Bytes()
}

func unitRevisionCreate(guid uint64, typ byte, xyz [3]float32) []byte {
	fields := npcFields(2)
	fields[objectEntry] = 11459
	b := objectFixture(guid, typ, fields)
	offset := 4 + 1 + len(packedFixture(guid)) + 1 + 2 + 10
	for i, value := range xyz {
		binary.LittleEndian.PutUint32(b[offset+i*4:], math.Float32bits(value))
	}
	return b
}

func unitRevisionMove(guid uint64, start, destination [3]float32, duration uint32) []byte {
	b := new(bytes.Buffer)
	b.Write(packedFixture(guid))
	b.WriteByte(0)
	for _, value := range start {
		f32(b, value)
	}
	u32(b, 123)
	b.WriteByte(0)
	u32(b, 0)
	u32(b, duration)
	u32(b, 1)
	for _, value := range destination {
		f32(b, value)
	}
	return b.Bytes()
}

func TestUnitPoseRevisionReacquisitionKeepsLuaFloorAndBreaksContinuity(t *testing.T) {
	// Observed second-fight lifecycle: tree17 -> DESTROY08:34:07.549 ->
	// CREATE08:35:16.018 -> valid MONSTER_MOVE08:35:17.191. Coordinates and
	// durations below are decoded semantics, not copied raw capture payloads.
	const guid uint64 = 17379391154272862408
	for _, outOfRange := range []bool{false, true} {
		s := NewService(1)
		now := time.Unix(1000, 0)
		s.now = func() time.Time { return now }
		packet(t, s, opcode.SMSGLoginVerifyWorld, login())
		old := [3]float32{6.5018, 342.149, -4.985803}
		create := unitRevisionCreate(guid, 3, old)
		packet(t, s, opcode.SMSGUpdateObject, create)
		for i := 0; i < 16; i++ {
			packet(t, s, opcode.SMSGMonsterMove, unitRevisionMove(guid, old, old, 14893))
		}
		if s.state.creatures[guid].positionRevision != 17 {
			t.Fatal("fixture did not establish the observed revision floor")
		}
		code, err := os.ReadFile("../../behaviors/encounter-patrol.lua")
		if err != nil {
			t.Fatal(err)
		}
		lua := "local m=(function()\n" + string(code) + "\nend)();return {decide=function(v)return m.observe(v)end}"
		var memory any
		observe := func() map[string]any {
			t.Helper()
			targets := map[string]any{}
			if p := s.state.creatures[guid]; p != nil {
				encoded, err := (protojson.MarshalOptions{EmitDefaultValues: true}).Marshal(creatureSnapshot(p, &s.state, now))
				if err != nil {
					t.Fatal(err)
				}
				var value map[string]any
				if err := json.Unmarshal(encoded, &value); err != nil {
					t.Fatal(err)
				}
				targets[strconv.FormatUint(guid, 10)] = value
			}
			out, err := behavior.EvaluateSourceContext(context.Background(), lua, map[string]any{
				"nowMs": now.Sub(time.Unix(999, 0)).Milliseconds(), "memory": memory,
				"specification": map[string]any{"freshnessMs": 10000},
				"observation":   map[string]any{"sessionId": "same-native-session", "selfGuid": "1", "visitId": "1", "mapId": 0, "players": map[string]any{}, "targets": targets},
			}, behavior.SessionOptions{ExecutionLimit: 250 * time.Millisecond})
			if err != nil {
				t.Fatal(err)
			}
			memory = out
			return out["entities"].(map[string]any)[strconv.FormatUint(guid, 10)].(map[string]any)
		}
		observe()
		now = now.Add(8661 * time.Millisecond)
		op, payload := unitRevisionRemoval(guid, outOfRange)
		packet(t, s, op, payload)
		if row := observe(); row["continuous"] != false || row["velocity"] != nil {
			t.Fatal("known absence did not break motion continuity", row)
		}
		now = now.Add(68470 * time.Millisecond)
		start := [3]float32{108.497, 226.132, -4.9858065}
		packet(t, s, opcode.SMSGCompressedUpdateObject, compressed(t, unitRevisionCreate(guid, 3, start)))
		p := s.state.creatures[guid]
		if p == nil {
			t.Fatal("valid recreated unit is absent")
		}
		if p.positionRevision <= 17 || !p.positionKnown || !p.positionAt.Equal(now) {
			t.Fatalf("recreated revision=%d known=%t sourceTime=%s", p.positionRevision, p.positionKnown, p.positionAt)
		}
		if row := observe(); row["fresh"] != true || row["velocity"] != nil {
			t.Fatal("first reacquired pose invented continuous velocity", row)
		}
		now = now.Add(1173 * time.Millisecond)
		packet(t, s, opcode.SMSGMonsterMove, unitRevisionMove(guid, start, [3]float32{82.7994, 214.571, -4.9858027}, 10145))
		if row := observe(); row["fresh"] != true || row["velocitySource"] != "finite_difference" || row["velocity"] == nil {
			t.Fatal("two new received poses did not restore measured motion", row)
		}
	}
}

func TestUnitPoseRevisionNewVisitResetsRetiredScene(t *testing.T) {
	s := splineRig(t)
	s.state.creatures[npcGUID].positionRevision = 17
	op, payload := unitRevisionRemoval(npcGUID, false)
	packet(t, s, op, payload)
	before := s.state.visitRevision
	packet(t, s, opcode.SMSGTransferPending, []byte{0, 0, 0, 0})
	if s.state.visitRevision != before || s.state.retiredUnitRevision != 17 {
		t.Fatal("transfer pending lost the old visit revision floor")
	}
	packet(t, s, opcode.SMSGNewWorld, login())
	if s.state.visitRevision != before+1 {
		t.Fatal("new world did not advance visit")
	}
	packet(t, s, opcode.SMSGUpdateObject, objectFixture(npcGUID, 3, npcFields(2)))
	if p := s.state.creatures[npcGUID]; p.positionRevision != 1 {
		t.Fatal("retired scene revisions leaked into a new visit", p)
	}
}

func TestUnitPoseRevisionEvictedPublicPlayerReacquiresAboveFloor(t *testing.T) {
	s := NewService(1)
	now := time.Unix(1000, 0)
	s.now = func() time.Time { return now }
	packet(t, s, opcode.SMSGLoginVerifyWorld, login())
	for guid := uint64(1001); guid <= 1064; guid++ {
		packet(t, s, opcode.SMSGUpdateObject, objectFixture(guid, 4, vitalFields()))
	}
	s.state.nearbyPlayers[1064].positionRevision = 17
	packet(t, s, opcode.SMSGUpdateObject, objectFixture(2, 4, vitalFields()))
	if s.state.nearbyPlayers[1064] != nil || s.state.retiredUnitRevision != 17 {
		t.Fatal("public-player eviction forgot its received pose revision")
	}
	now = now.Add(time.Second)
	packet(t, s, opcode.SMSGUpdateObject, objectFixture(1064, 4, vitalFields()))
	if p := s.state.nearbyPlayers[1064]; p == nil || p.positionRevision <= 17 {
		t.Fatal("fresh public-player recreation regressed its pose revision")
	}
}

func TestUnitPoseRevisionMalformedRetirementRollsBackAndExistingCreateKeepsOwnCounter(t *testing.T) {
	s := splineRig(t)
	const other = npcGUID + 1
	packet(t, s, opcode.SMSGUpdateObject, objectFixture(other, 3, npcFields(2)))
	s.state.creatures[npcGUID].positionRevision = 17
	s.state.creatures[other].positionRevision = 3
	op, remove := unitRevisionRemoval(npcGUID, true)
	bad := append(append([]byte{}, remove...), 255)
	binary.LittleEndian.PutUint32(bad, 2)
	packet(t, s, op, bad)
	if s.state.creatures[npcGUID] == nil || s.state.retiredUnitRevision != 0 {
		t.Fatal("malformed removal committed its revision floor or absence")
	}
	packet(t, s, op, remove)
	if s.state.retiredUnitRevision != 17 {
		t.Fatal("valid removal did not retire its revision")
	}
	packet(t, s, opcode.SMSGUpdateObject, objectFixture(other, 3, npcFields(2)))
	if s.state.creatures[other].positionRevision != 4 {
		t.Fatal("an existing record inherited an unrelated retired counter")
	}
	bad = append(objectFixture(npcGUID, 3, npcFields(2)), 255)
	binary.LittleEndian.PutUint32(bad, 2)
	packet(t, s, opcode.SMSGUpdateObject, bad)
	if s.state.creatures[npcGUID] != nil || s.state.retiredUnitRevision != 17 {
		t.Fatal("malformed recreation committed a pose or lost its floor")
	}
}

func TestUnitPoseRevisionExhaustedFloorCannotWrapOrMutatePose(t *testing.T) {
	s := splineRig(t)
	s.state.creatures[npcGUID].positionRevision = math.MaxUint64
	op, remove := unitRevisionRemoval(npcGUID, false)
	packet(t, s, op, remove)
	before := s.malformed
	packet(t, s, opcode.SMSGUpdateObject, objectFixture(npcGUID, 3, npcFields(2)))
	if s.state.creatures[npcGUID] != nil || s.malformed != before+1 || s.state.retiredUnitRevision != math.MaxUint64 {
		t.Fatal("exhausted retired revision wrapped into a new pose")
	}
	now := time.Unix(1000, 0)
	p := &observed{positionRevision: math.MaxUint64, positionKnown: true, positionAt: now, x: 1, y: 2, z: 3}
	if err := position(p, 9, 8, 7, 0, now.Add(time.Second)); err == nil || p.positionRevision != math.MaxUint64 ||
		!p.positionAt.Equal(now) || p.x != 1 || p.y != 2 || p.z != 3 {
		t.Fatal("revision exhaustion partially changed an accepted pose")
	}
}
