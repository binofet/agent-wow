package modrt

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"net"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	inventoryv1 "github.com/agent-wow/agent-wow/modules/buddy-inventory/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	moddisc "github.com/agent-wow/agent-wow/pkg/modules/discovery"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/encoding/protojson"
)

// BenchmarkObservationFeedRead measures one policy tick's inventory observation
// read: readPolicyObservation for "buddy-inventory.state". One iteration runs a
// buddy-inventory peer GetState over an in-process bufconn, then
// decorateGearState's deterministic marshal/unwrap prelude, then converts the
// state with invokeJSON's protojson.Marshal(EmitUnpopulated) and
// readPolicyObservation's json.Unmarshal into the returned observation map.
//
// No Lua policy is attached, so decorateGearState returns after its prelude and
// no gear_evaluation runs here; the Lua gear decoration is benchmarked
// separately in policy_gear_cache_bench_test.go. The fixture is a fully
// populated body state built in code, never a live recording.
//
// Run with:
//
//	nice -n 19 go test -run '^$' -bench BenchmarkObservationFeedRead -benchmem -count=3 ./pkg/modules/runtime/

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

// cpuPerOp reports process CPU time per iteration (all goroutines, GC
// included), which stays meaningful when the machine is loaded and wall time
// per iteration is not.
func cpuPerOp(b *testing.B) func() {
	var start syscall.Rusage
	syscall.Getrusage(syscall.RUSAGE_SELF, &start)
	return func() {
		var end syscall.Rusage
		syscall.Getrusage(syscall.RUSAGE_SELF, &end)
		used := time.Duration(end.Utime.Nano()+end.Stime.Nano()-start.Utime.Nano()-start.Stime.Nano()) * time.Nanosecond
		b.ReportMetric(float64(used.Nanoseconds())/float64(b.N), "cpu-ns/op")
	}
}

// BenchmarkObservationConversion compares the two ways a policy observation
// map is made from a module's answer: the protojson text decoded by
// encoding/json, and the direct conversion. The answers are the encounter
// observation and the inventory state, filled with every field.
//
//	nice -n 19 go test -run '^$' -bench BenchmarkObservationConversion -benchmem ./pkg/modules/runtime/
func BenchmarkObservationConversion(b *testing.B) {
	registry, err := moddisc.Load(filepath.Join("..", "..", "..", "modules"))
	if err != nil {
		b.Fatal(err)
	}
	for _, method := range []string{"buddy-actions.encounter_observation", "buddy-inventory.state"} {
		module, alias, _ := strings.Cut(method, ".")
		definition, _ := registry.Lookup(module)
		rpc, _ := definition.RPC(alias)
		answer := newCallMessage(rpc.Descriptor().Output())
		fillObservation(rand.New(rand.NewPCG(3, 5)), answer.ProtoReflect(), 0, false)
		b.Run(alias+"/protojson_text", func(b *testing.B) {
			b.ReportAllocs()
			defer cpuPerOp(b)()
			for i := 0; i < b.N; i++ {
				body, err := protojson.MarshalOptions{Resolver: definition.Types(), EmitUnpopulated: true}.Marshal(answer)
				if err != nil {
					b.Fatal(err)
				}
				var observed map[string]any
				if err := json.Unmarshal(body, &observed); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(alias+"/direct", func(b *testing.B) {
			b.ReportAllocs()
			defer cpuPerOp(b)()
			for i := 0; i < b.N; i++ {
				if _, err := observationValue(answer.ProtoReflect(), definition.Types()); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
