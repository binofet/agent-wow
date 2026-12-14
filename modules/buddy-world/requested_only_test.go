package buddyworld

import (
	"context"
	"testing"
	"time"

	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// Warsong Gulch shape: flag stand and dropped flags (game objects) and the
// spirit guide (creature), asked for in one call.
func requestedOnlyFixture(t *testing.T) *Service {
	t.Helper()
	s := NewIndependentService(1)
	now := time.Unix(1000, 0)
	s.now = func() time.Time { return now }
	packet(t, s, opcode.SMSGLoginVerifyWorld, login())
	packet(t, s, opcode.SMSGUpdateObject, createFixture(1, vitalFields()))
	for i, entry := range []uint32{179830, 179785, 179786, 186234} {
		guid := uint64(0xf110000000000000) | uint64(entry)<<24 | uint64(i+1)
		packet(t, s, opcode.SMSGUpdateObject, gameObjectFixture(guid, map[int]uint32{3: entry, 0x11: 24<<8 | 1}))
	}
	for i, entry := range []uint32{13117, 23537} {
		fields := npcFields(0)
		fields[3] = entry
		packet(t, s, opcode.SMSGUpdateObject, objectFixture(uint64(0xf130000000000000)|uint64(entry)<<24|uint64(i+1), 3, fields))
	}
	return s
}

func TestRequestedOnlyAnswersEveryListedEntryAndNothingElse(t *testing.T) {
	s := requestedOnlyFixture(t)
	full, err := s.Snapshot(context.Background(), &worldv1.SnapshotRequest{GameObjectEntry: 179830})
	if err != nil || full.Self == nil || full.VisitRevision == 0 {
		t.Fatal(full, err)
	}
	request := &worldv1.SnapshotRequest{GameObjectEntry: 179830, GameObjectEntries: []uint32{179785, 179786, 179830}, CreatureEntries: []uint32{13117}, RequestedOnly: true}
	r, err := s.Snapshot(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	var objects []uint32
	for _, o := range r.RequestedGameObjects {
		objects = append(objects, o.Entry)
	}
	if len(objects) != 3 || len(r.RequestedCreatures) != 1 || r.RequestedCreatures[0].Entry != 13117 {
		t.Fatal(objects, r.RequestedCreatures)
	}
	// Same objects, same order and content as the full snapshot gives them.
	listed, _ := s.Snapshot(context.Background(), &worldv1.SnapshotRequest{GameObjectEntries: []uint32{179785, 179786, 179830}, CreatureEntries: []uint32{13117}})
	for i := range r.RequestedGameObjects {
		if !proto.Equal(r.RequestedGameObjects[i], listed.RequestedGameObjects[i]) {
			t.Fatal(r.RequestedGameObjects[i], listed.RequestedGameObjects[i])
		}
	}
	if !proto.Equal(r.RequestedCreatures[0], listed.RequestedCreatures[0]) {
		t.Fatal(r.RequestedCreatures[0], listed.RequestedCreatures[0])
	}
	// Only the lookups, revision and counters are filled.
	want := &worldv1.SnapshotResponse{RequestedGameObjects: r.RequestedGameObjects, RequestedCreatures: r.RequestedCreatures,
		VisitRevision: full.VisitRevision, IgnoredPackets: full.IgnoredPackets, MalformedPackets: full.MalformedPackets,
		ObservedPackets: full.ObservedPackets, LastOpcode: full.LastOpcode, LastParseError: full.LastParseError}
	if !proto.Equal(r, want) {
		t.Fatalf("requested_only carried more than the lookups:\n%v", r)
	}
	if proto.Size(r)*4 > proto.Size(full) {
		t.Fatalf("requested_only is %d bytes, full %d", proto.Size(r), proto.Size(full))
	}
}

func TestEntryListsKeepNearest32PerEntryAndValidate(t *testing.T) {
	s := NewIndependentService(1)
	s.now = func() time.Time { return time.Unix(1000, 0) }
	packet(t, s, opcode.SMSGLoginVerifyWorld, login())
	packet(t, s, opcode.SMSGUpdateObject, createFixture(1, vitalFields()))
	for i := uint64(1); i <= 40; i++ {
		packet(t, s, opcode.SMSGUpdateObject, gameObjectFixture(uint64(0xf110000000000000)|uint64(186234)<<24|i, map[int]uint32{3: 186234, 0x11: 10<<8 | 1}))
	}
	packet(t, s, opcode.SMSGUpdateObject, gameObjectFixture(uint64(0xf110000000000000)|uint64(179830)<<24|99, map[int]uint32{3: 179830, 0x11: 24<<8 | 1}))
	r, err := s.Snapshot(context.Background(), &worldv1.SnapshotRequest{GameObjectEntries: []uint32{186234, 179830}, RequestedOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	counts := map[uint32]int{}
	for _, o := range r.RequestedGameObjects {
		counts[o.Entry]++
	}
	if counts[186234] != 32 || counts[179830] != 1 {
		t.Fatal(counts)
	}
	// Faction only, 40 creatures of 40 different entries: still 32 in all.
	for i := uint64(1); i <= 40; i++ {
		fields := npcFields(0)
		fields[3] = 2000 + uint32(i)
		fields[0x37] = 35
		packet(t, s, opcode.SMSGUpdateObject, objectFixture(uint64(0xf130000000000000)|uint64(2000+i)<<24|i, 3, fields))
	}
	byFaction, err := s.Snapshot(context.Background(), &worldv1.SnapshotRequest{CreatureFactionTemplate: 35, RequestedOnly: true})
	if err != nil || len(byFaction.RequestedCreatures) != 32 {
		t.Fatal(len(byFaction.GetRequestedCreatures()), err)
	}
	tooMany := make([]uint32, 17)
	for i := range tooMany {
		tooMany[i] = uint32(i + 1)
	}
	for _, request := range []*worldv1.SnapshotRequest{{GameObjectEntries: []uint32{0}}, {CreatureEntries: []uint32{0x1000000}}, {GameObjectEntries: tooMany}} {
		if got, e := s.Snapshot(context.Background(), request); got != nil || status.Code(e) != codes.InvalidArgument {
			t.Fatal(request, got, e)
		}
	}
}

func BenchmarkSnapshotEntryLookup(b *testing.B) {
	t := &testing.T{}
	s := requestedOnlyFixture(t)
	for i := uint64(1); i <= 60; i++ {
		fields := npcFields(0)
		fields[3] = 1000 + uint32(i)
		packet(t, s, opcode.SMSGUpdateObject, objectFixture(uint64(0xf130000000000000)|uint64(1000+i)<<24|i, 3, fields))
	}
	for _, mode := range []struct {
		name string
		only bool
	}{{"full", false}, {"requested_only", true}} {
		b.Run(mode.name, func(b *testing.B) {
			request := &worldv1.SnapshotRequest{GameObjectEntry: 179830, RequestedOnly: mode.only}
			b.ReportAllocs()
			for range b.N {
				r, _ := s.Snapshot(context.Background(), request)
				b.SetBytes(int64(proto.Size(r)))
			}
		})
	}
}
