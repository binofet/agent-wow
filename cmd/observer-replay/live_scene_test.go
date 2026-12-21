package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"math"
	"net"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
)

func sceneFixture(t *testing.T) map[uint64]liveSceneUnit {
	t.Helper()
	var s liveSnapshot
	err := json.Unmarshal([]byte(`{"owner":{"guid":"3","present":true,"mapKnown":true,"mapId":429,"positionKnown":true,"x":2,"raceId":1,"classId":1,"healthKnown":true,"health":90,"maxHealth":100,"appearance":{"genderKnown":true,"gender":1,"displayId":50,"nativeDisplayId":50}},"nearbyPlayers":[{"guid":"4","present":true,"mapKnown":true,"mapId":429,"positionKnown":true,"x":3,"raceId":7,"classId":9,"appearance":{"genderKnown":true,"displayId":1563,"nativeDisplayId":1563}}],"nearbyCreatures":[{"guid":"17379390962022744065","entry":13280,"present":true,"mapKnown":true,"mapId":429,"positionKnown":true,"x":4,"healthKnown":true,"health":1000,"maxHealth":1000,"displayId":5489,"nativeDisplayId":5489,"mountDisplayId":0,"scale":1.5,"unitBytes1":0,"dynamicFlagsKnown":true,"dynamicFlags":0}]}`), &s)
	if err != nil {
		t.Fatal(err)
	}
	scene := s.scene(429, 1)
	if len(scene) != 3 {
		t.Fatalf("scene has %d entities: %+v", len(scene), scene)
	}
	return scene
}

func TestLiveSceneObservedModelsAndCreateWire(t *testing.T) {
	scene := sceneFixture(t)
	for guid, u := range scene {
		body := u.create(44)
		n := len(packedGUID(guid))
		wantCreate, wantFlags := byte(2), uint16(0x20)
		if u.player {
			wantCreate, wantFlags = 3, 0x60
		}
		if body[4] != wantCreate || !bytes.Equal(body[5:5+n], packedGUID(guid)) || binary.LittleEndian.Uint16(body[6+n:]) != wantFlags {
			t.Fatalf("not other living unit: %x", body)
		}
		mask := 8 + n + 30 + 36
		fields := readViewTestFields(t, body[mask:])
		if fields[0] != uint32(guid) || fields[1] != uint32(guid>>32) || fields[0x43] != u.character.DisplayID {
			t.Fatalf("identity/model mismatch %v", fields)
		}
		if _, exists := fields[0x11b]; exists {
			t.Fatal("invented nearby gear")
		}
		if u.player && body[5+n] != 4 || !u.player && (body[5+n] != 3 || fields[3] != 13280) {
			t.Fatal("wrong unit kind", fields)
		}
	}
	var s liveSnapshot
	for _, p := range []liveObservedUnit{
		{GUID: 9, Present: true, MapKnown: true, PositionKnown: true, ViewPose: ViewPose{MapID: 429}},
		{GUID: 0xf130000000000099, Present: true, MapKnown: true, PositionKnown: true, ViewPose: ViewPose{MapID: 429}},
	} {
		s.NearbyPlayers = append(s.NearbyPlayers, p)
		s.NearbyCreatures = append(s.NearbyCreatures, p)
	}
	if got := s.scene(429, 1); len(got) != 0 {
		t.Fatal("invented unknown models", got)
	}
	if got := s.scene(0, 1); len(got) != 0 {
		t.Fatal("rendered wrong map", got)
	}
}

func TestLiveSceneWireLifecycle(t *testing.T) {
	before := sceneFixture(t)
	npcID := uint64(17379390962022744065)
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
	wire := worldconn.New(client)
	sequence := liveSequence{started: time.Now()}
	run := func(previous, next map[uint64]liveSceneUnit, ops []uint16) [][]byte {
		t.Helper()
		done := make(chan error, 1)
		go func() { done <- sendLiveScene(&worldWire{Conn: server}, previous, next, &sequence) }()
		var bodies [][]byte
		for _, want := range ops {
			op, b, err := wire.ReadPacket()
			if err != nil || op != want {
				t.Fatalf("wire op %x want %x err %v", op, want, err)
			}
			bodies = append(bodies, b)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		return bodies
	}
	run(nil, before, []uint16{opcode.SMSGUpdateObject, opcode.SMSGUpdateObject, opcode.SMSGUpdateObject})
	next := map[uint64]liveSceneUnit{}
	for k, v := range before {
		next[k] = v
	}
	npc := next[npcID]
	npc.pose.X += 1
	npc.character.Health = 0
	dead := uint32(7)
	npc.bytes1 = &dead
	next[npcID] = npc
	bodies := run(before, next, []uint16{opcode.SMSGMonsterMove, opcode.SMSGUpdateObject})
	if !bytes.Equal(bodies[0][:len(packedGUID(npcID))], packedGUID(npcID)) {
		t.Fatal("NPC movement lost identity")
	}
	fields := readViewTestFields(t, bodies[1][5+len(packedGUID(npcID)):])
	if fields[0x18] != 0 || fields[0x4a] != 7 {
		t.Fatal("observed death not reflected", fields)
	}
	jump := map[uint64]liveSceneUnit{}
	for k, v := range next {
		jump[k] = v
	}
	npc = jump[npcID]
	npc.pose.X += 20
	jump[npcID] = npc
	bodies = run(next, jump, []uint16{opcode.SMSGDestroyObject, opcode.SMSGUpdateObject})
	if len(bodies[0]) != 9 || binary.LittleEndian.Uint64(bodies[0]) != npcID || bodies[0][8] != 0 {
		t.Fatal("bad remove frame")
	}
	run(jump, nil, []uint16{opcode.SMSGDestroyObject, opcode.SMSGDestroyObject, opcode.SMSGDestroyObject})
	run(nil, nil, nil)
}

func TestLiveSceneRejectsInvalidPoseAndOtherMap(t *testing.T) {
	scene := sceneFixture(t)
	var s liveSnapshot
	display := uint32(5489)
	p := liveObservedUnit{GUID: 0xf130000000000099, Present: true, MapKnown: true, PositionKnown: true, ViewPose: ViewPose{MapID: 429}, DisplayID: &display}
	s.NearbyCreatures = []liveObservedUnit{p}
	if len(s.scene(0, 1)) != 0 {
		t.Fatal("other map rendered")
	}
	p.X = float32(math.NaN())
	s.NearbyCreatures[0] = p
	if len(s.scene(429, 1)) != 0 {
		t.Fatal("invalid pose admitted")
	}
	u := scene[3]
	u.pose = p.ViewPose
	if u.create(0) != nil {
		t.Fatal("invalid pose serialized")
	}
	p.X = 1
	p.Present = false
	s.NearbyCreatures[0] = p
	if len(s.scene(429, 1)) != 0 {
		t.Fatal("absent entity retained")
	}
}

func TestLiveScenePreservesFinitePositiveModelScale(t *testing.T) {
	display := uint32(5489)
	for _, v := range []float32{0.0001, 101, math.MaxFloat32} {
		p := liveObservedUnit{GUID: 0xf130000000000099, Present: true, MapKnown: true, PositionKnown: true, ViewPose: ViewPose{MapID: 429}, DisplayID: &display, Scale: &v}
		s := liveSnapshot{NearbyCreatures: []liveObservedUnit{p}}
		u := s.scene(429, 1)[p.GUID]
		if u.scale != v {
			t.Fatalf("scale changed %v => %v", v, u.scale)
		}
	}
}

func TestLiveSceneCasterPublicAppearance(t *testing.T) {
	u := sceneFixture(t)[3]
	c := &u.character
	c.Class = 5
	c.CustomizationKnown = true
	c.Skin, c.Face, c.HairStyle, c.HairColor, c.FacialHair = 1, 2, 3, 4, 5
	c.VisibleItems[2], c.VisibleItems[4], c.VisibleItems[15] = 101, 102, 103
	c.VisibleEnchantmentsKnown[15], c.VisibleEnchantments[15] = true, 0x12340056
	n := len(packedGUID(c.GUID))
	create := u.create(0)
	values := u.values()
	if create[4] != 3 || create[5+n] != 4 || binary.LittleEndian.Uint16(create[6+n:]) != 0x60 || values[4] != 0 {
		t.Fatal("expected other player CREATE_OBJECT2 and VALUES")
	}
	for _, payload := range [][]byte{create[8+n+30+36:], values[5+n:]} {
		fields := readViewTestFields(t, payload)
		for k, want := range map[int]uint32{2: 0x19, 0x17: 0x10501, 0x43: 50, 0x44: 50, 0x99: 0x04030201, 0x9a: 5, 0x11f: 101, 0x123: 102, 0x139: 103, 0x13a: 0x12340056} {
			if fields[k] != want {
				t.Fatalf("field %#x got %#x want %#x", k, fields[k], want)
			}
		}
	}
}
