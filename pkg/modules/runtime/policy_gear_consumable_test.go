package modrt

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	inventoryv1 "github.com/agent-wow/agent-wow/modules/buddy-inventory/api"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// The stock gear export decides the same with or without consumableContext,
// on live inventories of a Dire Maul mage, a Warsong player and a questing
// companion read from their clients' public RPC on 14 December 2026. So
// leaving consumableContext out of its input changes no decision.
func TestStockGearExportDoesNotReadConsumableContextOnLiveInventories(t *testing.T) {
	m, _ := gearInputManager(t)
	host, err := m.StartPolicy(context.Background(), followFallbackBundle(t))
	if err != nil {
		t.Fatal(err)
	}
	defer host.close()
	paths, _ := filepath.Glob(filepath.Join("testdata", "inventory", "*.json.gz"))
	if len(paths) < 3 {
		t.Fatal("live inventories missing", paths)
	}
	withContext := 0
	for _, path := range paths {
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		reader, _ := gzip.NewReader(file)
		raw, err := io.ReadAll(reader)
		file.Close()
		if err != nil {
			t.Fatal(err)
		}
		var full map[string]any
		if err := json.Unmarshal(raw, &full); err != nil {
			t.Fatal(err)
		}
		if full["consumableContext"] != nil {
			withContext++
		}
		without := map[string]any{}
		for k, v := range full {
			if k != "consumableContext" {
				without[k] = v
			}
		}
		_, _, a, errA := host.gearDecision(context.Background(), map[string]any{"inventory": full})
		_, _, b, errB := host.gearDecision(context.Background(), map[string]any{"inventory": without})
		if errA != nil || errB != nil {
			t.Fatal(path, errA, errB)
		}
		if items, _ := a["items"].([]any); len(items) == 0 {
			t.Fatal(path, "the export decided no items", a)
		}
		if !reflect.DeepEqual(a, b) {
			t.Fatalf("%s: the gear export depends on consumableContext", path)
		}
	}
	if withContext < 2 {
		t.Fatal("too few live inventories carry a consumableContext", withContext)
	}
}

// A read that differs only in consumableContext (aura timers count down on
// every read) reuses the decoration, carries the current context, and equals
// a fresh decoration of that read.
func TestGearStateCacheIgnoresConsumableTimers(t *testing.T) {
	m, peer := gearInputManager(t)
	host, err := m.StartPolicy(context.Background(), followFallbackBundle(t))
	if err != nil {
		t.Fatal(err)
	}
	defer host.close()
	aura := func(remaining uint32) *inventoryv1.ConsumableContext {
		return &inventoryv1.ConsumableContext{SelfAuras: &actionsv1.PlayerAuras{Complete: true,
			Auras: []*actionsv1.ObservedAura{{SpellId: 10157, RemainingMs: remaining}}}}
	}
	peer.mu.Lock()
	peer.state.ConsumableContext = aura(1478424)
	peer.mu.Unlock()
	first := readGearState(t, m)
	if first.GearContext.PolicyRevision == "" || first.ConsumableContext.GetSelfAuras().GetAuras()[0].RemainingMs != 1478424 {
		t.Fatal("first read not decorated or lost its consumable context", first.GearContext, first.ConsumableContext)
	}
	peer.mu.Lock()
	peer.state.ConsumableContext = aura(1477369)
	peer.mu.Unlock()
	second := readGearState(t, m)
	if got := gearEvaluationCount(t, host); got != 1 {
		t.Fatalf("a consumable timer re-ran the gear export: %d evaluations", got)
	}
	if second.ConsumableContext.GetSelfAuras().GetAuras()[0].RemainingMs != 1477369 {
		t.Fatal("a served decoration carried the old consumable context", second.ConsumableContext)
	}
	host.gearStateCache.Store(nil)
	fresh := readGearState(t, m)
	if gearEvaluationCount(t, host) != 2 || !proto.Equal(second, fresh) {
		t.Fatalf("the served decoration differs from a fresh one\nserved %s\n fresh %s", protojson.Format(second), protojson.Format(fresh))
	}
	// Without a consumable context nothing is added.
	peer.mu.Lock()
	peer.state.ConsumableContext = nil
	peer.mu.Unlock()
	if none := readGearState(t, m); none.ConsumableContext != nil {
		t.Fatal("a consumable context appeared from nowhere", none.ConsumableContext)
	}
}
