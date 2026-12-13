package world

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	classassets "github.com/agent-wow/agent-wow/behaviors"
	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// enhancementPolicySource exposes choose_enhancement through the same editable
// policy wrapper the consumable tests use, so the weapon-enhancement selector is
// exercised as the real bundled Lua rather than a reimplementation.
func enhancementPolicySource(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "behaviors", "consumables.lua"))
	if err != nil {
		t.Fatal(err)
	}
	return classassets.ClassPolicySource + "local m=(function()\n" + string(raw) + "\nend)()\nreturn {decide=function(f)return {choice=m.choose_enhancement(f.input.inventory,f.input.encounter,f.input.now)} end,on_event=m.on_event,export_state=m.export_state,import_state=m.import_state}"
}

// enhancementFixture builds a quiet, out-of-combat body carrying one temporary
// weapon-enhancement item with a main-hand weapon whose temporary enchantment
// sub-slot is known and empty.
func enhancementFixture() (map[string]any, map[string]any) {
	self := map[string]any{"present": true, "aliveKnown": true, "alive": true}
	obs := map[string]any{
		"sessionId": "enh-body", "selfGuid": "6", "visitId": "1",
		"players":    map[string]any{"6": self},
		"navigation": map[string]any{"movementOwner": map[string]any{}},
	}
	view := map[string]any{
		"sessionId": "enh-body", "selfGuid": "6", "inventoryKnown": true,
		"revision": "5", "inventoryRevision": "10", "equipmentRevision": "7", "worldVisitRevision": "3",
		"active": false,
		"items": []any{
			map[string]any{
				"metadataKnown":  true,
				"item":           map[string]any{"bag": float64(0), "slot": float64(1), "itemGuid": "4611686018427387905", "entry": float64(20744), "stackCount": float64(1)},
				"enhancementUse": map[string]any{"spellId": float64(1001), "enchantmentSlot": float64(1), "enchantmentId": float64(2820)},
			},
		},
		"equipment": []any{
			map[string]any{
				"slot": float64(15), "itemGuid": "4611686018427387910", "entry": float64(19001),
				"enhancementDetails": map[string]any{"idKnownMask": float64(2), "enchantments": []any{}},
			},
		},
	}
	return view, obs
}

func runChooseEnhancement(t *testing.T, view, obs map[string]any, now float64) (map[string]any, error) {
	t.Helper()
	host, err := behavior.NewSession(context.Background(), "enh-body", withClassModules(enhancementPolicySource(t)))
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	out, err := host.Decide(context.Background(), map[string]any{"inventory": view, "encounter": obs, "now": now})
	if err != nil {
		return nil, err
	}
	choice, _ := out.Output["choice"].(map[string]any)
	return choice, nil
}

func TestChooseEnhancementSelectsWhenTemporaryKnownMissing(t *testing.T) {
	view, obs := enhancementFixture()
	choice, err := runChooseEnhancement(t, view, obs, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if choice == nil {
		t.Fatal("expected an enhancement action for a known-missing temporary enchantment")
	}
	if choice["capability"] != "apply_item_enhancement" {
		t.Fatalf("wrong capability: %v", choice["capability"])
	}
	if choice["equipmentSlot"] != float64(15) {
		t.Fatalf("expected main-hand slot 15, got %v", choice["equipmentSlot"])
	}
	if choice["equippedItemGuid"] != "4611686018427387910" {
		t.Fatalf("wrong equipped target: %v", choice["equippedItemGuid"])
	}
	if choice["spellId"] != float64(1001) {
		t.Fatalf("wrong enhancement spell: %v", choice["spellId"])
	}
	if choice["expectedEnchantmentId"] != float64(0) {
		t.Fatalf("expected previous enchantment 0, got %v", choice["expectedEnchantmentId"])
	}
	src, _ := choice["source"].(map[string]any)
	if src == nil || src["itemGuid"] != "4611686018427387905" {
		t.Fatalf("wrong carried source: %v", choice["source"])
	}
}

func TestChooseEnhancementSkipsWhenTemporaryPresent(t *testing.T) {
	view, obs := enhancementFixture()
	eq := view["equipment"].([]any)[0].(map[string]any)
	eq["enhancementDetails"].(map[string]any)["enchantments"] = []any{
		map[string]any{"slot": float64(1), "id": float64(2820), "durationRaw": float64(3600000)},
	}
	choice, err := runChooseEnhancement(t, view, obs, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if choice != nil {
		t.Fatalf("must not re-apply over an active temporary enchantment: %v", choice)
	}
}

func TestChooseEnhancementSkipsWhenTemporarySlotUnknown(t *testing.T) {
	view, obs := enhancementFixture()
	eq := view["equipment"].([]any)[0].(map[string]any)
	eq["enhancementDetails"].(map[string]any)["idKnownMask"] = float64(0)
	choice, err := runChooseEnhancement(t, view, obs, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if choice != nil {
		t.Fatalf("must not act on an unknown temporary slot: %v", choice)
	}
}

func TestChooseEnhancementSkipsWithoutCarriedItem(t *testing.T) {
	view, obs := enhancementFixture()
	view["items"] = []any{}
	choice, err := runChooseEnhancement(t, view, obs, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if choice != nil {
		t.Fatalf("must not act without a carried enhancement item: %v", choice)
	}
}

func TestChooseEnhancementSkipsInCombat(t *testing.T) {
	view, obs := enhancementFixture()
	obs["players"].(map[string]any)["6"].(map[string]any)["inCombat"] = true
	choice, err := runChooseEnhancement(t, view, obs, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if choice != nil {
		t.Fatalf("must not enhance while in combat: %v", choice)
	}
}

func TestChooseEnhancementSkipsWhenInventoryBusy(t *testing.T) {
	view, obs := enhancementFixture()
	view["active"] = true
	choice, err := runChooseEnhancement(t, view, obs, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if choice != nil {
		t.Fatalf("must not press while an inventory operation is in flight: %v", choice)
	}
}
