package modrt

import (
	"context"
	"net"
	"path/filepath"
	"testing"

	inventoryv1 "github.com/agent-wow/agent-wow/modules/buddy-inventory/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	moddisc "github.com/agent-wow/agent-wow/pkg/modules/discovery"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
)

// This file adds a rerunnable benchmark of one policy tick's observation path:
// reading a feed through readPolicyObservation, which is the manager's real
// ingest step (peer GetState -> decorateGearState -> protojson.Marshal with
// EmitUnpopulated -> json.Unmarshal into the map Lua is handed). The profiles
// that motivated this work put "reading observation feeds" at 22-23% of CPU and
// the gear decoration it feeds at 30% of all allocation, so this is the path the
// overnight changes (gear-state cache, identity-only session checks) act on.
//
// Run it with one command:
//
//	nice -n 19 go test -run '^$' -bench BenchmarkObservationFeedRead -benchmem -count=3 ./pkg/modules/runtime/
//
// The fixture is built in code from the same shape the recorder's encounter and
// inventory test helpers use (a fully populated body state), never from a live
// recording file. No Lua policy is attached, so decorateGearState stops after
// its marshal/identity prelude; the Lua gear_evaluation path is benchmarked
// separately in policy_gear_cache_bench_test.go.

const (
	observationBenchSessionID = "observation-bench"
	observationBenchBody      = uint64(6000000000004001)
)

// realisticObservationState builds a fully populated healer body state: 19
// equipment slots (most filled), a 24-slot bag of gear-carrying items with
// enhancement facts and destinations, and a gear context with class and
// templates. It is large enough that the proto -> JSON -> map conversion cost is
// representative of a real in-combat inventory rather than a two-item stub.
func realisticObservationState(sessionID string, selfGuid uint64) *inventoryv1.State {
	state := &inventoryv1.State{
		SessionId:         sessionID,
		SelfGuid:          selfGuid,
		Revision:          18,
		InventoryKnown:    true,
		InventoryRevision: 42,
		EquipmentKnown:    true,
		EquipmentRevision: 37,
		GearContext: &inventoryv1.GearContext{
			ClassKnown: true,
			ClassId:    5, // Priest
			Templates: map[string]*inventoryv1.GearTemplate{
				"30000": {ItemId: 30000, Available: true, ItemClass: 4, Subclass: 2, InventoryType: 22, Armor: 150, ArmorComparisonKnown: true},
				"30001": {ItemId: 30001, Available: true, ItemClass: 4, Subclass: 4, InventoryType: 5, Armor: 90, ArmorComparisonKnown: true},
				"30002": {ItemId: 30002, Available: true, ItemClass: 2, Subclass: 0, InventoryType: 18, ArmorComparisonKnown: true},
			},
		},
	}
	// Representative equipped entries per slot (0 = empty).
	equipped := []uint32{
		30000, 30001, 0, 30002, 0, 0, 30000, 30001, 0, 0, 30002, 0, 0, 30000, 0, 0, 30001, 0, 0,
	}
	for slot := uint32(0); slot < 19; slot++ {
		equip := &worldv1.EquipmentSlotState{Slot: slot, SlotKnown: true}
		if equipped[slot] != 0 {
			equip.ItemGuid = 0x4000000000000000 + uint64(slot)
			equip.Entry = equipped[slot]
			equip.StackCount = 1
			equip.MetadataKnown = true
			equip.EnhancementsKnown = true
		}
		state.Equipment = append(state.Equipment, equip)
	}
	// A 24-slot bag of gear-carrying items, every third one enhanced.
	for i := 0; i < 24; i++ {
		entry := uint32(30000 + i%3)
		item := &inventoryv1.ItemEligibility{
			Item: &inventoryv1.ItemRef{
				Bag:        uint32(i/5) + 1,
				Slot:       uint32(i % 5),
				ItemGuid:   0x4000000001000000 + uint64(i),
				Entry:      entry,
				StackCount: 1,
			},
			MetadataKnown:     true,
			GearBlockedReason: "lua_gear_evaluation_required",
			GearFacts: &inventoryv1.GearItemFacts{
				EnhancementsKnown: true,
				HasEnhancements:   i%3 == 0,
			},
		}
		if i%4 == 0 {
			item.GearFacts.Destinations = []*inventoryv1.GearDestination{{
				EquipmentSlot:            uint32(i % 19),
				ExpectedEquippedItemGuid: 0x4000000000000000 + uint64(i%19),
				Eligible:                 true,
			}}
		}
		state.Items = append(state.Items, item)
	}
	return state
}

// observationBenchmarkManager wires a live owned session whose buddy-inventory
// peer serves a realistic recorded state over an in-process bufconn, mirroring
// the gear fixture but scoped to the observation read.
func observationBenchmarkManager(b *testing.B) (*Manager, context.Context) {
	b.Helper()
	registry, err := moddisc.Load(filepath.Join("..", "..", "..", "modules"))
	if err != nil {
		b.Fatal(err)
	}
	m := New(registry, nil, nil)
	m.started, m.dir = true, "/private/"+observationBenchSessionID
	m.session.Identity = modsession.Identity{CharacterGUID: observationBenchBody}
	for _, instance := range m.instances {
		instance.healthy = true
	}
	peer := &gearInputPeer{state: realisticObservationState(observationBenchSessionID, observationBenchBody)}
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	inventoryv1.RegisterBuddyInventoryServer(server, peer)
	go server.Serve(listener)
	conn, err := grpc.NewClient("passthrough:///observation-bench",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }))
	if err != nil {
		b.Fatal(err)
	}
	m.instances["buddy-inventory"].conn = conn
	b.Cleanup(func() {
		_ = conn.Close()
		server.Stop()
	})
	return m, context.Background()
}

// BenchmarkObservationFeedRead measures one policy tick's inventory observation
// read: readPolicyObservation -> invokeJSON -> peer GetState -> decorateGearState
// prelude -> protojson.Marshal(EmitUnpopulated) -> json.Unmarshal into the map.
// This is the "reading observation feeds" path from the profiles.
func BenchmarkObservationFeedRead(b *testing.B) {
	m, ctx := observationBenchmarkManager(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		observed, err := m.readPolicyObservation(ctx, observationBenchSessionID, "buddy-inventory.state")
		if err != nil {
			b.Fatal(err)
		}
		if observed["sessionId"] != observationBenchSessionID {
			b.Fatalf("observation did not identify the session: %v", observed["sessionId"])
		}
	}
}
