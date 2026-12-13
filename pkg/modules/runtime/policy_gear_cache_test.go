package modrt

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
)

// gearEvaluationCount reports how many pure evaluations the published gear
// evaluator has run, proving whether a read reused the retained decoration or
// actually handed the state to Lua again.
func gearEvaluationCount(t testing.TB, host *SessionPolicy) uint64 {
	t.Helper()
	current := host.gearEvaluation.Load()
	current.mu.Lock()
	defer current.mu.Unlock()
	if current.runtime == nil {
		return 0
	}
	return current.runtime.Status().Evaluations
}

func TestGearStateCacheIdenticalRepeatEvaluatesLuaOnce(t *testing.T) {
	m, _ := gearInputManager(t)
	host, err := m.StartPolicy(context.Background(), followFallbackBundle(t))
	if err != nil {
		t.Fatal(err)
	}
	defer host.close()
	first := readGearState(t, m)
	if first.GearContext.PolicyError != "" || first.GearContext.PolicyRevision != host.vm.Status().Revision {
		t.Fatal("first gear read did not publish the accepted Lua revision", first.GearContext)
	}
	if got := gearEvaluationCount(t, host); got != 1 {
		t.Fatalf("first gear read evaluated Lua %d times, want 1", got)
	}
	if host.gearStateCache.Load() == nil {
		t.Fatal("accepted decoration was not retained")
	}
	second := readGearState(t, m)
	if !proto.Equal(first, second) {
		t.Fatal("repeat decoration differs from the accepted decoration")
	}
	if got := gearEvaluationCount(t, host); got != 1 {
		t.Fatalf("repeat read evaluated Lua %d times, want the retained decoration", got)
	}
}

func TestGearStateCacheChangedItemReevaluates(t *testing.T) {
	m, peer := gearInputManager(t)
	host, err := m.StartPolicy(context.Background(), followFallbackBundle(t))
	if err != nil {
		t.Fatal(err)
	}
	defer host.close()
	first := readGearState(t, m)
	if first.Items[0].ConservativeUpgrade || first.GearContext.PolicyRevision != host.vm.Status().Revision {
		t.Fatal("first gear read missing", first.Items[0], first.GearContext)
	}
	peer.mu.Lock()
	peer.state.Items[0].GearFacts.HasEnhancements = false
	peer.mu.Unlock()
	second := readGearState(t, m)
	if !second.Items[0].ConservativeUpgrade || second.Items[0].GearEquipmentSlot != 6 {
		t.Fatal("changed item did not re-evaluate through the current Lua", second.Items[0])
	}
	if got := gearEvaluationCount(t, host); got != 2 {
		t.Fatalf("changed item evaluated Lua %d times, want 2", got)
	}
}

func TestGearStateCachePolicyRevisionChangeReevaluates(t *testing.T) {
	m, _ := gearInputManager(t)
	source := followFallbackBundle(t)
	host, err := m.StartPolicy(context.Background(), source)
	if err != nil {
		t.Fatal(err)
	}
	defer host.close()
	prior := host.vm.Status().Revision
	if first := readGearState(t, m); first.GearContext.PolicyRevision != prior || gearEvaluationCount(t, host) != 1 {
		t.Fatal("first gear read missing", first.GearContext)
	}
	tuned := strings.Replace(source, "minimum_score_gain=0", "minimum_score_gain=100", 1)
	if _, err = host.Reload(context.Background(), tuned, prior); err != nil {
		t.Fatal(err)
	}
	second := readGearState(t, m)
	if second.GearContext.PolicyError != "" || second.GearContext.PolicyRevision != host.vm.Status().Revision || second.GearContext.PolicyRevision == prior {
		t.Fatal("reload did not republish the gear revision", second.GearContext, prior)
	}
	current := host.gearEvaluation.Load()
	if current.revision != host.vm.Status().Revision || gearEvaluationCount(t, host) != 1 {
		t.Fatal("reload reused the retired evaluator's retained decoration", current.revision, gearEvaluationCount(t, host))
	}
}

func TestGearStateCacheEvaluatorErrorIsNeverServedAsStaleSuccess(t *testing.T) {
	m, peer := gearInputManager(t)
	// A known no-enhancement item lets the accepted Lua export choose the
	// upgrade, so a served stale success would be visibly wrong.
	peer.mu.Lock()
	peer.state.Items[0].GearFacts.HasEnhancements = false
	peer.mu.Unlock()
	host, err := m.StartPolicy(context.Background(), followFallbackBundle(t))
	if err != nil {
		t.Fatal(err)
	}
	defer host.close()
	first := readGearState(t, m)
	if first.GearContext.PolicyRevision == "" || !first.Items[0].ConservativeUpgrade || host.gearStateCache.Load() == nil {
		t.Fatal("accepted upgrade decoration was not retained", first.GearContext, first.Items[0])
	}
	fault := `return {on_event=function(e)return true end,export_state=function()return {version=1,data={}}end,import_state=function(c)return true end,decide=function(f)return {}end,gear_evaluation=function(f)error("deliberate gear fault")end}`
	if _, err = host.Reload(context.Background(), fault, host.vm.Status().Revision); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		state := readGearState(t, m)
		if state.GearContext.PolicyRevision != "" || !strings.Contains(state.GearContext.PolicyError, "deliberate gear fault") || state.Items[0].ConservativeUpgrade {
			t.Fatal("replaced policy served a stale success or hid the fault", state.GearContext, state.Items[0])
		}
		if host.gearStateCache.Load() != nil {
			t.Fatal("evaluator error was retained as a cache entry")
		}
	}
}

func TestGearStateCacheInputDependentErrorClearsPriorSuccess(t *testing.T) {
	m, peer := gearInputManager(t)
	source := `return {on_event=function(e)return true end,export_state=function()return {version=1,data={}}end,import_state=function(c)return true end,decide=function(f)return {}end,
gear_evaluation=function(input)local it=input.inventory.items[1].item if it.stackCount==2 then error("sentinel stack fault") end
return {items={{item=it,gearEquipmentSlot=6,expectedEquippedItemGuid="4611686018427387906",gearEquipEligible=true,conservativeUpgrade=true,gearBlockedReason=""}}} end}`
	host, err := m.StartPolicy(context.Background(), source)
	if err != nil {
		t.Fatal(err)
	}
	defer host.close()
	first := readGearState(t, m)
	if !first.Items[0].ConservativeUpgrade || first.Items[0].GearEquipmentSlot != 6 || first.GearContext.PolicyRevision == "" || gearEvaluationCount(t, host) != 1 {
		t.Fatal("custom gear export did not decorate", first.Items[0], first.GearContext)
	}
	peer.mu.Lock()
	peer.state.Items[0].Item.StackCount = 2
	peer.mu.Unlock()
	fault := readGearState(t, m)
	if fault.GearContext.PolicyRevision != "" || !strings.Contains(fault.GearContext.PolicyError, "sentinel stack fault") || fault.Items[0].ConservativeUpgrade {
		t.Fatal("input-dependent fault did not surface", fault.GearContext, fault.Items[0])
	}
	if host.gearStateCache.Load() != nil {
		t.Fatal("fault left the prior success retained")
	}
	peer.mu.Lock()
	peer.state.Items[0].Item.StackCount = 1
	peer.mu.Unlock()
	third := readGearState(t, m)
	if third.GearContext.PolicyRevision != "" || third.Items[0].ConservativeUpgrade || !strings.Contains(third.GearContext.PolicyError, "sentinel stack fault") {
		t.Fatal("quarantined evaluator served the stale pre-fault success", third.GearContext, third.Items[0])
	}
	if host.gearStateCache.Load() != nil {
		t.Fatal("stale success re-entered the cache")
	}
}

func TestGearStateCacheChangedSessionIsNeverServed(t *testing.T) {
	m, peer := gearInputManager(t)
	host, err := m.StartPolicy(context.Background(), followFallbackBundle(t))
	if err != nil {
		t.Fatal(err)
	}
	defer host.close()
	if first := readGearState(t, m); first.GearContext.PolicyRevision == "" {
		t.Fatal("first gear read missing", first.GearContext)
	}
	peer.mu.Lock()
	peer.state.SessionId = "second-gear-body"
	peer.mu.Unlock()
	m.dir = "/private/second-gear-body"
	if changed := readGearState(t, m); changed.GearContext.PolicyRevision != "" || changed.Items[0].ConservativeUpgrade {
		t.Fatal("retired session served the previous body's decoration", changed.GearContext, changed.Items[0])
	}
	peer.mu.Lock()
	peer.state.SessionId = "gear-body"
	peer.mu.Unlock()
	m.dir = "/private/gear-body"
	restored := readGearState(t, m)
	if restored.GearContext.PolicyRevision != host.vm.Status().Revision || restored.GearContext.PolicyError != "" {
		t.Fatal("restored session did not receive its accepted decoration", restored.GearContext)
	}
	if got := gearEvaluationCount(t, host); got != 1 {
		t.Fatalf("session round trip evaluated Lua %d times, want the retained decoration", got)
	}
}
