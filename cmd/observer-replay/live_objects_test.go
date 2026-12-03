package main

import (
	"bytes"
	"encoding/binary"
	"math"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func TestLiveArlenWireObjects(t *testing.T) {
	character := ViewCharacter{
		GUID: 1, Name: "Arlen", Race: 1, Class: 5, Level: 17,
		Health: 245, MaxHealth: 260, Power: 400, MaxPower: 540,
	}
	character.VisibleItems[4] = 57
	character.VisibleItems[14] = 1376
	pose := ViewPose{MapID: 0, X: -8949.95, Y: -132.493, Z: 83.5312, Orientation: 2}
	world := liveWorldPosition(pose)
	if len(world) != 20 || binary.LittleEndian.Uint32(world) != 0 || math.Float32frombits(binary.LittleEndian.Uint32(world[4:])) != pose.X {
		t.Fatalf("world entry: %x", world)
	}
	list := liveCharacterList(character, pose)
	if len(list) != 276 || !bytes.Equal(list[9:18], []byte{'A', 'r', 'l', 'e', 'n', 0, 1, 5, 0}) || list[23] != 17 {
		t.Fatalf("Arlen selection: %x", list)
	}
	created := liveSelfCreate(character, pose, 22)
	if !leadingSelfCreate([]byte{1, 1}, opcode.SMSGUpdateObject, created) || !bytes.Equal(created[20:36], world[4:]) {
		t.Fatalf("initial self create: %x", created)
	}
	const createMaskOffset = 80 // header, unit GUID, flags, movement info, speeds and low GUID
	fields := readViewTestFields(t, created[createMaskOffset:])
	for field, value := range map[int]uint32{0: 1, 0x17: 0x0501, 0x18: 245, 0x19: 400, 0x20: 260, 0x21: 540, 0x36: 17, 0x43: 49, 0x123: 57, 0x137: 1376} {
		if fields[field] != value {
			t.Fatalf("field %#x = %d, want %d", field, fields[field], value)
		}
	}
	move := liveSelfMove(character, pose, 7, 33)
	if len(move) != 36 || !bytes.Equal(move[:2], []byte{1, 1}) || binary.LittleEndian.Uint32(move[2:]) != 7 ||
		binary.LittleEndian.Uint32(move[6:]) != 0 || binary.LittleEndian.Uint32(move[12:]) != 33 ||
		!bytes.Equal(move[16:32], world[4:]) {
		t.Fatalf("stationary live self relocation: %x", move)
	}
}

func TestLiveValuesClearKnownItemsOnly(t *testing.T) {
	character := ViewCharacter{GUID: 1, Name: "Arlen", Race: 1, Class: 5, PowerKnown: true}
	character.VisibleItemsKnown[4] = true
	character.VisibleItems[14] = 1376
	values := liveSelfValues(character)
	if len(values) < 8 || !bytes.Equal(values[:7], []byte{1, 0, 0, 0, 0, 1, 1}) {
		t.Fatalf("self values block: %x", values)
	}
	fields := readViewTestFields(t, values[7:])
	want := map[int]uint32{0x19: 0, 0x21: 0, 0x123: 0, 0x137: 1376}
	if len(fields) != len(want) {
		t.Fatalf("fields: %v", fields)
	}
	for field, value := range want {
		if got, ok := fields[field]; !ok || got != value {
			t.Fatalf("field %#x = %d, %t, want %d", field, got, ok, value)
		}
	}
}

func TestLiveCharacterUsesObservedAppearance(t *testing.T) {
	character := ViewCharacter{
		GUID: 1, Name: "Arlen", Race: 1, Class: 5, Gender: 1, GenderKnown: true,
		DisplayID: 410, NativeDisplayID: 50, MountDisplayKnown: true, MountDisplayID: 0,
		CustomizationKnown: true, Skin: 3, Face: 2, HairStyle: 5, HairColor: 4, FacialHair: 1,
	}
	pose := ViewPose{MapID: 349, X: 1019, Y: -458, Z: -43, Orientation: 0.31}
	selection := liveCharacterList(character, pose)
	if !bytes.Equal(selection[15:23], []byte{1, 5, 1, 3, 2, 5, 4, 1}) {
		t.Fatalf("wrong character selection appearance: %x", selection)
	}
	for _, fields := range []map[int]uint32{
		readViewTestFields(t, liveSelfCreate(character, pose, 0)[80:]),
		readViewTestFields(t, liveSelfValues(character)[7:]),
	} {
		for field, want := range map[int]uint32{0x17: 0x010501, 0x43: 410, 0x44: 50, 0x45: 0, 0x99: 0x04050203, 0x9a: 1} {
			if got, ok := fields[field]; !ok || got != want {
				t.Fatalf("appearance field %#x = %d, %t, want %d", field, got, ok, want)
			}
		}
	}
}

func readViewTestFields(t *testing.T, body []byte) map[int]uint32 {
	t.Helper()
	blocks := int(body[0])
	data := body[1+4*blocks:]
	fields := map[int]uint32{}
	for block := 0; block < blocks; block++ {
		mask := binary.LittleEndian.Uint32(body[1+4*block:])
		for bit := 0; bit < 32; bit++ {
			if mask&(1<<bit) != 0 {
				if len(data) < 4 {
					t.Fatal("truncated value update")
				}
				fields[32*block+bit] = binary.LittleEndian.Uint32(data)
				data = data[4:]
			}
		}
	}
	if len(data) != 0 {
		t.Fatalf("trailing update fields: %x", data)
	}
	return fields
}
