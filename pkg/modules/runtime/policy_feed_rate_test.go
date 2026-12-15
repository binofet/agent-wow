package modrt

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	inventoryv1 "github.com/agent-wow/agent-wow/modules/buddy-inventory/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	moddisc "github.com/agent-wow/agent-wow/pkg/modules/discovery"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/proto"
)

// The policy keeps its last inventory delivery and returns whatever observe
// table a "declare" event handed it, so the test drives the declaration.
const feedRatePolicy = `local s={n=0}
return {
 on_event=function(e)
  if e.kind=="inventory_observation" then s.inventory=e.sequence;s.n=s.n+1 end
  if e.kind=="declare" then s.observe=e.value.observe end
  if e.kind=="silent" then s.observe=nil end
  if e.kind=="slow" and not s.imported then while true do end end
  return true end,
 decide=function(f)return {observe=s.observe,deliveries=s.n,held=s.inventory,named=f.input.observationSequences.inventory,feeds=f.input.observationFeeds}end,
 export_state=function()return {version=1,data=s}end,
 import_state=function(c)s=c.data;s.imported=true;return true end}`

type feedRateRig struct {
	t         *testing.T
	encounter *actionsv1.EncounterObservationResponse // nil: an empty observation
	m         *Manager
	p         *SessionPolicy
	feeds     []policyFeed
	mu        sync.Mutex
	reads     map[string]int
}

func newFeedRateRig(t *testing.T) *feedRateRig {
	t.Helper()
	return newFeedRateRigWith(t, feedRatePolicy, nil)
}

func newFeedRateRigWith(t *testing.T, source string, encounter *actionsv1.EncounterObservationResponse) *feedRateRig {
	t.Helper()
	registry, err := moddisc.Load(filepath.Join("..", "..", "..", "modules"))
	if err != nil {
		t.Fatal(err)
	}
	r := &feedRateRig{t: t, m: New(registry, nil, nil), reads: map[string]int{}, encounter: encounter}
	r.m.started, r.m.dir = true, "/synthetic/rates"
	r.m.session.Identity = modsession.Identity{CharacterGUID: 4}
	for _, inst := range r.m.instances {
		inst.healthy = true
	}
	conn, err := grpc.NewClient("passthrough:///rates", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithUnaryInterceptor(
		func(_ context.Context, method string, _, reply any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
			var value proto.Message
			switch method {
			case inventoryv1.BuddyInventory_GetState_FullMethodName:
				value = &inventoryv1.State{SessionId: "rates", SelfGuid: 4, InventoryKnown: true}
				r.count("inventory")
			case inventoryv1.BuddyInventory_Rolls_FullMethodName:
				value = &inventoryv1.RollState{SessionId: "rates"}
				r.count("loot_roll")
			case actionsv1.BuddyActions_EncounterObservation_FullMethodName:
				value = &actionsv1.EncounterObservationResponse{SessionId: "rates", SelfGuid: 4, VisitId: 1, HostRequested: proto.Bool(true)}
				if r.encounter != nil {
					value = proto.Clone(r.encounter)
				}
				r.count("encounter")
			default:
				if strings.HasSuffix(method, ".encounter.v1.Lease/Renew") {
					return nil // the observation loop releases its lease when it stops
				}
				t.Errorf("unexpected method %s", method)
				return nil
			}
			mergeLivenessReply(reply, value)
			return nil
		}))
	if err != nil {
		t.Fatal(err)
	}
	r.m.instances[inventoryModule].conn, r.m.instances[actionsModule].conn = conn, conn
	if r.p, err = r.m.StartPolicyWithOptions(context.Background(), source, behavior.SessionOptions{ExecutionLimit: behavior.DefaultSessionExecutionLimit}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.p.close(); r.m.cancel(); conn.Close() })
	r.feeds = []policyFeed{{phase: "inventory", method: "buddy-inventory.state"}, {phase: "loot_roll", method: "buddy-inventory.rolls"},
		{phase: "encounter", method: encounterObservationMethod}}
	return r
}

func (r *feedRateRig) count(phase string) {
	r.mu.Lock()
	r.reads[phase]++
	r.mu.Unlock()
}

// tick runs one observation cycle and returns how many times each feed has been read so far.
func (r *feedRateRig) tick() (inventory, rolls, encounter int) {
	r.t.Helper()
	if err := r.p.stepObservation(context.Background(), "rates", r.feeds); err != nil {
		r.t.Fatal(err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reads["inventory"], r.reads["loot_roll"], r.reads["encounter"]
}

func (r *feedRateRig) declare(observe map[string]any) {
	r.t.Helper()
	if _, err := r.p.Enqueue(behavior.Event{Kind: "declare", Value: map[string]any{"observe": observe}}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *feedRateRig) decision() map[string]any {
	r.t.Helper()
	state, err := r.p.vm.State(context.Background())
	if err != nil || state.LatestDecision == nil {
		r.t.Fatal("no decision", err)
	}
	return state.LatestDecision.Output
}

func TestPolicyFeedsAreReadEveryTickWithoutADeclaration(t *testing.T) {
	r := newFeedRateRig(t)
	for i := 1; i <= 4; i++ {
		if inventory, rolls, encounter := r.tick(); inventory != i || rolls != i || encounter != i {
			t.Fatal("a feed was not read on every tick", i, inventory, rolls, encounter)
		}
	}
	out := r.decision()
	if out["deliveries"] != float64(4) || out["held"] != out["named"] {
		t.Fatal("policy did not receive every delivery", out)
	}
	if health := r.p.observationHealth.Load(); len(health.Feeds) != 3 || health.Feeds[0].NotDue || health.Feeds[1].NotDue {
		t.Fatal("health marks a read feed as not due", health.Feeds)
	}
}

func TestPolicyFeedDeclaredIntervalIsHonouredAndEveryTickReturnsAtOnce(t *testing.T) {
	r := newFeedRateRig(t)
	r.tick()
	r.declare(map[string]any{"inventory": map[string]any{"everyMs": 600}})
	r.tick() // this decision carries the declaration; it applies from the next tick
	for i := 0; i < 3; i++ {
		if inventory, rolls, encounter := r.tick(); inventory != 2 || rolls != 3+i || encounter != 3+i {
			t.Fatal("declared feed was read inside its interval, or another feed slowed", i, inventory, rolls, encounter)
		}
	}
	out := r.decision()
	feeds := out["feeds"].(map[string]any)
	inventory := feeds["inventory"].(map[string]any)
	if out["held"] != out["named"] || out["deliveries"] != float64(2) || inventory["everyMs"] != float64(600) || inventory["read"] != false {
		t.Fatal("carried sequence or feed facts are wrong", out)
	}
	if health := r.p.observationHealth.Load(); !health.Feeds[0].NotDue || health.Feeds[1].NotDue || health.Feeds[2].NotDue {
		t.Fatal("health does not name the feed that was not due", health.Feeds)
	}
	time.Sleep(650 * time.Millisecond)
	if inventory, _, _ := r.tick(); inventory != 3 {
		t.Fatal("declared feed was not read after its interval", inventory)
	}
	if inventory, _, _ := r.tick(); inventory != 3 {
		t.Fatal("interval did not restart from the read", inventory)
	}
	// Back to every tick: the decision of one tick governs the very next.
	r.declare(map[string]any{"inventory": map[string]any{"everyMs": 0}})
	if inventory, _, _ := r.tick(); inventory != 3 {
		t.Fatal("declaration applied before its own decision", inventory)
	}
	for i := 4; i <= 6; i++ {
		if inventory, _, _ := r.tick(); inventory != i {
			t.Fatal("every-tick did not take effect on the next tick", i, inventory)
		}
	}
}

func TestPolicyFeedDeclarationProblemsAreFactsNotFaults(t *testing.T) {
	r := newFeedRateRig(t)
	r.tick()
	r.declare(map[string]any{"inventory": map[string]any{"everyMs": 999999}, "loot_roll": map[string]any{"everyMs": "often"},
		"encounter": map[string]any{"everyMs": 5000}, "weather": map[string]any{"everyMs": 1000}})
	r.tick()
	inventory, rolls, encounter := r.tick()
	if inventory != 2 || rolls != 3 || encounter != 3 {
		t.Fatal("clamped interval not applied, or a stepped decision feed or an invalid one was slowed", inventory, rolls, encounter)
	}
	if fault := r.p.vm.Status().Fault; fault != "" {
		t.Fatal("a bad declaration faulted the policy", fault)
	}
	feeds := r.decision()["feeds"].(map[string]any)
	problems, _ := feeds["declarationProblems"].(map[string]any)
	if feeds["inventory"].(map[string]any)["everyMs"] != float64(10000) || len(problems) != 3 ||
		feeds["encounter"].(map[string]any)["everyMs"] != float64(5000) || problems["inventory"] != "everyMs clamped to 10000" ||
		problems["weather"] != "ignored: no such observation feed" || problems["loot_roll"] == nil {
		t.Fatal("declaration problems not reported to the next frame", feeds)
	}
	if health := r.p.observationHealth.Load(); health.FeedRates["declarationProblems"] == nil {
		t.Fatal("policy_state does not show the declaration problems", health.FeedRates)
	}
}

func TestPolicyFeedsAreAllReadAfterVMReplacement(t *testing.T) {
	r := newFeedRateRig(t)
	r.tick()
	r.declare(map[string]any{"inventory": map[string]any{"everyMs": 10000}, "loot_roll": map[string]any{"everyMs": 10000}})
	r.tick()
	if inventory, rolls, _ := r.tick(); inventory != 2 || rolls != 2 {
		t.Fatal("fixture did not slow both feeds", inventory, rolls)
	}
	// An automatic fault recovery replaces the VM: it is handed every feed on its first tick.
	if _, err := r.p.Enqueue(behavior.Event{Kind: "slow", Value: map[string]any{}}); err != nil {
		t.Fatal(err)
	}
	if err := r.p.stepObservation(context.Background(), "rates", r.feeds); err == nil {
		t.Fatal("fixture did not fault")
	}
	epoch := r.p.vm.Status().Epoch
	if inventory, rolls, _ := r.tick(); inventory != 3 || rolls != 3 || r.p.vm.Status().Epoch == epoch || r.p.vm.Status().Fault != "" {
		t.Fatal("feeds not read on the first tick after fault recovery", inventory, rolls, r.p.vm.Status())
	}
	if inventory, rolls, _ := r.tick(); inventory != 3 || rolls != 3 {
		t.Fatal("declared interval was lost by the recovery's own first read", inventory, rolls)
	}
	// An explicit reload does the same.
	if _, err := r.p.vm.Reload(context.Background(), feedRatePolicy, r.p.vm.Status().Revision); err != nil {
		t.Fatal(err)
	}
	if inventory, rolls, _ := r.tick(); inventory != 4 || rolls != 4 {
		t.Fatal("feeds not read on the first tick after reload", inventory, rolls)
	}
}

func TestPolicyRollFeedStaysOnTheTickWhileARollPressAwaitsItsReceipt(t *testing.T) {
	r := newFeedRateRig(t)
	r.tick()
	r.declare(map[string]any{"loot_roll": map[string]any{"everyMs": 10000}})
	r.tick()
	if _, rolls, _ := r.tick(); rolls != 2 {
		t.Fatal("fixture did not slow the roll feed", rolls)
	}
	r.m.policySpells.mu.Lock()
	if r.m.policySpells.active == nil {
		r.m.policySpells.active = map[string]*policySpell{}
	}
	r.m.policySpells.active["roll-token"] = &policySpell{roll: &policyRoll{requestID: "roll-1"}, origin: modsession.WriteOrigin{SessionID: "rates"}}
	r.m.policySpells.mu.Unlock()
	for i := 3; i <= 5; i++ {
		if _, rolls, _ := r.tick(); rolls != i {
			t.Fatal("roll feed left the tick while a roll press was outstanding", i, rolls)
		}
	}
	r.m.policySpells.mu.Lock()
	delete(r.m.policySpells.active, "roll-token")
	r.m.policySpells.mu.Unlock()
	if _, rolls, _ := r.tick(); rolls != 5 {
		t.Fatal("declared interval did not resume once the roll settled", rolls)
	}
}

func TestPolicyFeedDeclarationIsTheWholeTableAndSilenceKeepsIt(t *testing.T) {
	r := newFeedRateRig(t)
	r.tick()
	r.declare(map[string]any{"inventory": map[string]any{"everyMs": 10000}, "loot_roll": map[string]any{"everyMs": 10000}})
	r.tick()
	if inventory, rolls, _ := r.tick(); inventory != 2 || rolls != 2 {
		t.Fatal("fixture did not slow both feeds", inventory, rolls)
	}
	// A decision without an observe key leaves the declaration in force.
	if _, err := r.p.Enqueue(behavior.Event{Kind: "silent", Value: map[string]any{}}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if inventory, rolls, _ := r.tick(); inventory != 2 || rolls != 2 {
			t.Fatal("a decision without observe changed the declaration", inventory, rolls)
		}
	}
	// A later table that omits loot_roll returns it to every tick.
	r.declare(map[string]any{"inventory": map[string]any{"everyMs": 10000}})
	r.tick()
	if inventory, rolls, _ := r.tick(); inventory != 2 || rolls != 3 {
		t.Fatal("omitted phase kept its old interval", inventory, rolls)
	}
	// An empty table returns everything to every tick.
	r.declare(map[string]any{})
	r.tick()
	for i := 0; i < 2; i++ {
		if inventory, rolls, _ := r.tick(); inventory != 3+i || rolls != 5+i {
			t.Fatal("observe = {} did not return every feed to every tick", i, inventory, rolls)
		}
	}
	feeds := r.decision()["feeds"].(map[string]any)
	if feeds["inventory"].(map[string]any)["everyMs"] != float64(0) || feeds["declarationProblems"] != nil {
		t.Fatal("empty declaration misreported", feeds)
	}
}

func TestPolicyFeedDeclarationDoesNotOutliveItsPolicySource(t *testing.T) {
	r := newFeedRateRig(t)
	r.tick()
	r.declare(map[string]any{"inventory": map[string]any{"everyMs": 10000}, "weather": map[string]any{"everyMs": 1000}})
	r.tick()
	if inventory, _, _ := r.tick(); inventory != 2 {
		t.Fatal("fixture did not slow the feed", inventory)
	}
	// Same source, new VM: the declaration is still this policy's.
	if _, err := r.p.vm.Reload(context.Background(), feedRatePolicy, r.p.vm.Status().Revision); err != nil {
		t.Fatal(err)
	}
	r.tick() // first tick of the VM reads everything
	if inventory, _, _ := r.tick(); inventory != 3 {
		t.Fatal("same-source replacement dropped or ignored the declaration", inventory)
	}
	// Another source that declares nothing never asked for an interval.
	const other = `return {on_event=function()return true end,decide=function(f)return {feeds=f.input.observationFeeds}end,
 export_state=function()return {version=1,data={}}end,import_state=function()return true end}`
	if _, err := r.p.vm.Reload(context.Background(), other, r.p.vm.Status().Revision); err != nil {
		t.Fatal(err)
	}
	for i := 4; i <= 7; i++ {
		if inventory, _, _ := r.tick(); inventory != i {
			t.Fatal("an interval outlived the policy that declared it", i, inventory)
		}
	}
	feeds := r.decision()["feeds"].(map[string]any)
	if feeds["inventory"].(map[string]any)["everyMs"] != float64(0) || feeds["declarationProblems"] != nil {
		t.Fatal("the earlier policy's declaration or its problems are still shown", feeds)
	}
}
