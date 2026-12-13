package modrt

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	moddisc "github.com/agent-wow/agent-wow/pkg/modules/discovery"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/proto"
)

// TestStockDecideCost measures what one policy tick of the stock encounter
// bundle costs in the Lua host, for a synthetic body in a party of five with
// a given number of engaged creatures. It is a measurement, not a check: run
// it with POLICY_COST=1. It times the two parts the policy host owns: taking
// the observation into the Lua VM (Enqueue) and the decision itself (step,
// with an action sink that confirms at once). Building the observation in the
// actions module and sending packets are not in it.
func TestStockDecideCost(t *testing.T) {
	if os.Getenv("POLICY_COST") == "" {
		t.Skip("set POLICY_COST=1 to measure")
	}
	args := []string{"-B", filepath.Join("..", "..", "..", "dev", "encounter-bundle")}
	if os.Getenv("POLICY_COST") == "control" {
		args = append(args, "--control")
	}
	bundle, err := exec.Command("python3", args...).Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, creatures := range []int{0, 4, 12, 30} {
		enqueue, decide, actions := stockDecideCost(t, string(bundle), creatures, 400)
		report := func(name string, d []time.Duration) string {
			sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
			at := func(q float64) float64 { return float64(d[int(q*float64(len(d)-1))].Microseconds()) / 1000 }
			return fmt.Sprintf("%s ms: median %.2f  p90 %.2f  p99 %.2f  max %.2f", name, at(0.5), at(0.9), at(0.99), at(1))
		}
		t.Logf("creatures %2d  ticks %d  actions proposed %d\n    %s\n    %s", creatures, len(decide), actions, report("observation into Lua", enqueue), report("decide", decide))
	}
}

func stockDecideCost(t *testing.T, source string, creatures, ticks int) (enqueue, decide []time.Duration, actions int) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	registry, err := moddisc.Load(filepath.Join("..", "..", "..", "modules"))
	if err != nil {
		t.Fatal(err)
	}
	m := New(registry, nil, nil)
	m.started, m.dir = true, "/synthetic/cost"
	m.session.Identity = modsession.Identity{CharacterGUID: 4}
	alive := true
	tick := 0
	conn, err := grpc.NewClient("passthrough:///cost", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithUnaryInterceptor(func(_ context.Context, method string, _, reply any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
		if method != actionsv1.BuddyActions_EncounterObservation_FullMethodName {
			return nil
		}
		observed := &actionsv1.EncounterObservationResponse{SessionId: "cost", SelfGuid: 4, VisitId: 7, HostRequested: proto.Bool(true),
			MapId: proto.Uint32(429), SpellbookKnown: true, NearbyCreaturesComplete: true, MeleeKnown: true,
			Players: map[string]*actionsv1.EncounterPlayer{}, Targets: map[string]*actionsv1.EncounterCreature{}, Spells: map[string]*actionsv1.EncounterSpell{},
			Navigation: &actionsv1.NavigationObservation{OwnerGuid: 3}}
		for guid := uint64(1); guid <= 5; guid++ {
			// Health moves a little every tick so nothing is a repeat.
			observed.Players[strconv.FormatUint(guid, 10)] = &actionsv1.EncounterPlayer{Guid: guid, Present: true, AliveKnown: true, Alive: &alive,
				HealthKnown: true, Health: uint32(600 + (tick*37+int(guid)*91)%400), MaxHealth: 1000, PowerKnown: true, Power: 800, MaxPower: 1000,
				PositionKnown: true, X: 10 + float32(guid), Y: 20, Z: 3, MapKnown: true, MapId: proto.Uint32(429), MovementKnown: true,
				ClassKnown: true, ClassId: uint32([]int{1, 5, 8, 9, 3}[guid-1]), InCombat: creatures > 0}
		}
		for i := 0; i < creatures; i++ {
			guid := uint64(17379391032182243329) + uint64(i)
			observed.Targets[strconv.FormatUint(guid, 10)] = &actionsv1.EncounterCreature{Guid: guid, Entry: 2604 + uint32(i%3), Present: true, AliveKnown: true, Alive: &alive,
				HealthKnown: true, Health: uint32(900 - (tick*13+i*7)%500), MaxHealth: 1000, PositionKnown: true, X: 12 + float32(i%6), Y: 28 + float32(i/6), Z: 3,
				Attackable: true, Engaged: i < 6}
		}
		for i, id := range []uint32{133, 116, 2050, 2061, 139, 17, 589, 585, 8092, 527, 528, 552, 586, 1243, 976, 14914} {
			capability := "offense"
			if i >= 2 && i <= 5 {
				capability = "heal"
			}
			observed.Spells[strconv.FormatUint(uint64(id), 10)] = &actionsv1.EncounterSpell{Known: true, Ready: true, Capability: capability}
		}
		mergeLivenessReply(reply, observed)
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, inst := range m.instances {
		inst.healthy, inst.conn = true, conn
	}
	p, err := m.StartPolicy(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	defer m.cancel()
	resolve := func(action map[string]any) (PolicyDispatch, error) {
		actions++
		return PolicyDispatch{Module: actionsModule, Send: func(context.Context) (behavior.ActionOutcome, map[string]any) {
			return behavior.ActionConfirmed, map[string]any{"phase": "synthetic_confirmed"}
		}}, nil
	}
	for tick = 1; tick <= ticks; tick++ {
		observed, err := p.manager.readPolicyObservation(ctx, "cost", encounterObservationMethod)
		if err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		sequence, err := p.Enqueue(behavior.Event{Kind: "encounter_observation", Value: observed})
		if err != nil {
			t.Fatal(err)
		}
		entered := time.Now()
		text := strconv.FormatUint(sequence, 10)
		at := context.WithValue(ctx, policyEncounterVisitKey{}, policyEncounterObservation{visit: 7, sequence: text})
		_, _, err = p.step(at, map[string]any{"kind": "encounter", "observationSequence": text}, resolve, false)
		done := time.Now()
		if err != nil && tick == 1 {
			t.Logf("first tick: %v", err)
		}
		if tick > 20 { // let the VM warm up
			enqueue = append(enqueue, entered.Sub(started))
			decide = append(decide, done.Sub(entered))
		}
	}
	p.close()
	return enqueue, decide, actions
}
