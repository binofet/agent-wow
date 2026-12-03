package buddyworld

import (
	"encoding/binary"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"math"
	"testing"
)

func TestCreatureObservedModelFieldsAndLifecycle(t *testing.T) {
	s := NewService(1)
	packet(t, s, opcode.SMSGLoginVerifyWorld, login())
	fields := npcFields(0)
	fields[unitDisplayID] = 5489
	fields[unitNativeDisplayID] = 5489
	fields[unitMountDisplayID] = 0
	fields[4] = mathFloatBits(1.5)
	fields[unitBytes1] = 0
	r := packet(t, s, opcode.SMSGUpdateObject, objectFixture(npcGUID, 3, fields))
	c := r.NearbyCreatures[0]
	if c.DisplayId == nil || *c.DisplayId != 5489 || c.NativeDisplayId == nil || *c.NativeDisplayId != 5489 || c.MountDisplayId == nil || *c.MountDisplayId != 0 || c.Scale == nil || *c.Scale != 1.5 || c.UnitBytes_1 == nil || *c.UnitBytes_1 != 0 {
		t.Fatal("lost observed fields", c)
	}
	bad := append(deltaFixture(npcGUID, map[int]uint32{unitDisplayID: 123}), 0xff)
	r = packet(t, s, opcode.SMSGUpdateObject, bad)
	if r.NearbyCreatures[0].GetDisplayId() != 5489 {
		t.Fatal("malformed update committed")
	}
	r = packet(t, s, opcode.SMSGUpdateObject, deltaFixture(npcGUID, map[int]uint32{unitDisplayID: 0, unitMountDisplayID: 0, unitBytes1: 7, unitHealth: 0}))
	c = r.NearbyCreatures[0]
	if c.DisplayId == nil || *c.DisplayId != 0 || c.GetUnitBytes_1() != 7 || c.Health != 0 {
		t.Fatal("known zero/death lost", c)
	}
	r = packet(t, s, opcode.SMSGDestroyObject, append(binary.LittleEndian.AppendUint64(nil, npcGUID), 0))
	if len(r.NearbyCreatures) != 0 {
		t.Fatal("destroy retained model", r)
	}
	r = packet(t, s, opcode.SMSGNewWorld, login())
	if len(r.NearbyCreatures) != 0 {
		t.Fatal("new visit retained model", r)
	}
	// A record without an observed CREATE/model has no default model metadata.
	c = creatureSnapshot(&observed{}, &s.state, s.now())
	if c.DisplayId != nil || c.NativeDisplayId != nil || c.MountDisplayId != nil || c.Scale != nil || c.UnitBytes_1 != nil {
		t.Fatal("invented unknown fields", c)
	}
}

func TestCreatureModelScaleRejectsNonfiniteAndInvalid(t *testing.T) {
	s := NewService(1)
	for _, value := range []float32{0, -1, float32(math.NaN()), float32(math.Inf(1))} {
		p := observed{}
		p.known[4] = true
		p.fields[4] = math.Float32bits(value)
		if c := creatureSnapshot(&p, &s.state, s.now()); c.Scale != nil {
			t.Fatalf("invalid scale exposed %v", value)
		}
	}
}

func TestCreatureModelScalePreservesFinitePositive(t *testing.T) {
	s := NewService(1)
	for _, v := range []float32{0.0001, 101, math.MaxFloat32} {
		p := observed{}
		p.known[4] = true
		p.fields[4] = math.Float32bits(v)
		c := creatureSnapshot(&p, &s.state, s.now())
		if c.Scale == nil || *c.Scale != v {
			t.Fatalf("observed finite positive scale changed: %v", c)
		}
	}
}
