package main

import (
	"encoding/binary"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/creaturequery"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func TestObservationCreatureNames(t *testing.T) {
	templates, err := creatureTemplates()
	if err != nil || len(templates) != 29918 {
		t.Fatalf("templates %d: %v", len(templates), err)
	}
	for entry, body := range templates {
		meta, err := creaturequery.Decode(body)
		if err != nil || meta.Entry != entry {
			t.Fatalf("invalid creature template %d: %v", entry, err)
		}
	}
	sink := new(equipmentSink)
	world := &worldWire{Conn: sink}
	query := func(body []byte, want string) {
		t.Helper()
		sink.out.Reset()
		done, err := handleViewerRequest(world, opcode.CMSGCreatureQuery, body)
		if err != nil || done {
			t.Fatalf("query ended connection: %v", err)
		}
		reply := sink.out.Bytes()
		if want == "" {
			if len(reply) != 0 {
				t.Fatal("attributed an unknown or stale creature")
			}
			return
		}
		if len(reply) < 8 || int(binary.BigEndian.Uint16(reply))+2 != len(reply) ||
			binary.LittleEndian.Uint16(reply[2:]) != opcode.SMSGCreatureQueryResponse {
			t.Fatal("missing or malformed creature reply")
		}
		got, err := creaturequery.Decode(reply[4:])
		if err != nil || got.Entry != binary.LittleEndian.Uint32(body) || got.Name != want ||
			got.CreatureType != 6 || got.Rank != 1 {
			t.Fatalf("got %+v, %v, want %s", got, err, want)
		}
	}
	unit := func(id, display uint32) liveObservedUnit {
		return liveObservedUnit{
			GUID: 0xf130000000000001 | uint64(id)<<24, Entry: id, DisplayID: &display,
			Present: true, MapKnown: true, PositionKnown: true, ViewPose: ViewPose{MapID: 429, X: 1},
		}
	}
	publish := func(rows ...liveObservedUnit) {
		t.Helper()
		snapshot := liveSnapshot{NearbyCreatures: rows}
		frame := liveFrame{pose: ViewPose{MapID: 429}, scene: snapshot.scene(429, 1)}
		frame.creatures = frame.observedCreatures(rows)
		if err := world.replacePublicNames(liveFrame{}, frame); err != nil {
			t.Fatal(err)
		}
	}
	a, b := unit(11471, 14365), unit(11487, 14384)
	first := creaturequery.Request(a.Entry, a.GUID)
	second := creaturequery.Request(b.Entry, b.GUID)
	query(first, "")
	publish(a, b)
	query(first, "Eldreth Apparition")
	query(second, "Magister Kalendris")
	for _, bad := range [][]byte{nil, first[:11], append(first, 0), creaturequery.Request(a.Entry, b.GUID),
		creaturequery.Request(a.Entry, a.GUID+1), creaturequery.Request(a.Entry, 0)} {
		query(bad, "")
	}
	publish(b)
	query(first, "")
	other := a
	other.MapID = 0
	publish(other)
	query(first, "")
	other = unit(a.Entry, 14384)
	publish(other)
	query(first, "")
	other.NativeDisplayID = a.DisplayID
	publish(other)
	query(first, "Eldreth Apparition")
	other.Entry = b.Entry
	publish(other, a)
	query(first, "")
	publish(other)
	query(creaturequery.Request(b.Entry, a.GUID), "")
	publish(a)
	if err := world.replacePublicNames(liveFrame{}, liveFrame{}); err != nil {
		t.Fatal(err)
	}
	query(first, "")
}
