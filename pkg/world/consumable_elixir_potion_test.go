package world

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	classassets "github.com/agent-wow/agent-wow/behaviors"
	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// elixirPolicySource exposes the PR 3 selectors through the same editable policy
// wrapper the enhancement tests use, so choose_elixir_or_flask and
// choose_combat_potion are exercised as the real bundled Lua rather than a
// reimplementation. decide returns both selector results; the combat state of the
// fixture naturally separates them (elixirs require quiet/out of combat, potions
// require in combat).
func elixirPolicySource(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "behaviors", "consumables.lua"))
	if err != nil {
		t.Fatal(err)
	}
	return classassets.ClassPolicySource + "local m=(function()\n" + string(raw) + "\nend)()\nreturn {decide=function(f)local inv,enc,now=f.input.inventory,f.input.encounter,f.input.now;return {elixir=m.choose_elixir_or_flask(inv,enc,now),potion=m.choose_combat_potion(inv,enc,now)} end,on_event=m.on_event,export_state=m.export_state,import_state=m.import_state}"
}

func runElixirPotion(t *testing.T, view, obs map[string]any, now float64) (map[string]any, map[string]any, error) {
	t.Helper()
	host, err := behavior.NewSession(context.Background(), "cp-body", withClassModules(elixirPolicySource(t)))
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	out, err := host.Decide(context.Background(), map[string]any{"inventory": view, "encounter": obs, "now": now})
	if err != nil {
		return nil, nil, err
	}
	elixir, _ := out.Output["elixir"].(map[string]any)
	potion, _ := out.Output["potion"].(map[string]any)
	return elixir, potion, nil
}

// consumableItem builds one carried item whose on-use spell carries the category.
func consumableItem(entry float64, slot float64, guid string, category string, spell float64, cooldownMs float64) map[string]any {
	spellRow := map[string]any{"spellId": spell, "category": category}
	if cooldownMs > 0 {
		spellRow["categoryCooldownMs"] = cooldownMs
	}
	return map[string]any{
		"metadataKnown": true,
		"item":          map[string]any{"bag": float64(0), "slot": slot, "itemGuid": guid, "entry": entry, "stackCount": float64(1)},
		"consumable":    map[string]any{"spells": []any{spellRow}},
	}
}

func quietObs() map[string]any {
	return map[string]any{
		"sessionId": "cp-body", "selfGuid": "6", "visitId": "1",
		"players":    map[string]any{"6": map[string]any{"present": true, "aliveKnown": true, "alive": true}},
		"navigation": map[string]any{"movementOwner": map[string]any{}},
	}
}

func combatObs(health, maxHealth, power, maxPower float64) map[string]any {
	self := map[string]any{"present": true, "aliveKnown": true, "alive": true, "inCombat": true,
		"healthKnown": true, "health": health, "maxHealth": maxHealth}
	if maxPower > 0 {
		self["powerKnown"] = true
		self["powerType"] = float64(0)
		self["power"] = power
		self["maxPower"] = maxPower
	}
	return map[string]any{
		"sessionId": "cp-body", "selfGuid": "6", "visitId": "1",
		"players":    map[string]any{"6": self},
		"navigation": map[string]any{"movementOwner": map[string]any{}},
	}
}

func baseView(items ...map[string]any) map[string]any {
	rows := make([]any, 0, len(items))
	for _, item := range items {
		rows = append(rows, item)
	}
	return map[string]any{
		"sessionId": "cp-body", "selfGuid": "6", "inventoryKnown": true,
		"inventoryRevision": "10", "active": false,
		"consumableContext": map[string]any{},
		"items":             rows,
	}
}

func TestChooseElixirOrFlaskPrefersFlaskOutOfCombat(t *testing.T) {
	view := baseView(consumableItem(20744, 1, "4611686018427387905", "flask", 17626, 0))
	obs := quietObs()
	elixir, _, err := runElixirPotion(t, view, obs, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if elixir == nil {
		t.Fatal("expected a flask press out of combat while carrying a flask")
	}
	if elixir["capability"] != "consume" || elixir["spellId"] != float64(17626) {
		t.Fatalf("wrong flask action: %v", elixir)
	}
}

func TestChooseElixirOrFlaskUsesElixirsWhenNoFlaskCarried(t *testing.T) {
	view := baseView(
		consumableItem(20745, 1, "4611686018427387906", "battle_elixir", 2367, 0),
		consumableItem(20746, 2, "4611686018427387907", "guardian_elixir", 673, 0),
	)
	obs := quietObs()
	// First press: battle elixir (flask not carried).
	elixir, _, err := runElixirPotion(t, view, obs, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if elixir == nil || elixir["spellId"] != float64(2367) {
		t.Fatalf("expected a battle elixir press first, got %v", elixir)
	}
}

func TestChooseElixirOrFlaskNeverStacksFlaskWithElixirs(t *testing.T) {
	// A flask aura is already active: no elixir may be pressed.
	view := baseView(consumableItem(20745, 1, "4611686018427387906", "battle_elixir", 2367, 0))
	view["consumableContext"] = map[string]any{"flaskAuraActive": true}
	obs := quietObs()
	elixir, _, err := runElixirPotion(t, view, obs, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if elixir != nil {
		t.Fatalf("must not press an elixir while a flask aura is active: %v", elixir)
	}
}

func TestChooseElixirOrFlaskStopsWhenBothElixirsActive(t *testing.T) {
	view := baseView(
		consumableItem(20745, 1, "4611686018427387906", "battle_elixir", 2367, 0),
		consumableItem(20746, 2, "4611686018427387907", "guardian_elixir", 673, 0),
	)
	view["consumableContext"] = map[string]any{"battleElixirAuraActive": true, "guardianElixirAuraActive": true}
	obs := quietObs()
	elixir, _, err := runElixirPotion(t, view, obs, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if elixir != nil {
		t.Fatalf("must not press elixirs when both auras are already active: %v", elixir)
	}
}

func TestChooseElixirOrFlaskFlaskPendingHoldsElixirs(t *testing.T) {
	// Carrying only elixirs, but a flask press just went out (pending). Within the
	// grace window an elixir must not be pressed even though no flask aura is seen.
	view := baseView(consumableItem(20745, 1, "4611686018427387906", "battle_elixir", 2367, 0))
	obs := quietObs()
	host, err := behavior.NewSession(context.Background(), "cp-body", withClassModules(elixirPolicySource(t)))
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	// Press 1: a flask is carried -> flask chosen, pending set.
	flaskView := baseView(consumableItem(20744, 1, "4611686018427387905", "flask", 17626, 0))
	out, err := host.Decide(context.Background(), map[string]any{"inventory": flaskView, "encounter": obs, "now": float64(1000)})
	if err != nil {
		t.Fatal(err)
	}
	if out.Output["elixir"] == nil {
		t.Fatal("expected a flask press")
	}
	// Press 2 (within grace): only elixirs carried now; pending must hold them off.
	out, err = host.Decide(context.Background(), map[string]any{"inventory": view, "encounter": obs, "now": float64(2000)})
	if err != nil {
		t.Fatal(err)
	}
	if out.Output["elixir"] != nil {
		t.Fatalf("a pending flask must hold elixirs off within the grace window: %v", out.Output["elixir"])
	}
}

func TestChooseCombatPotionHealsAtLowHealth(t *testing.T) {
	view := baseView(consumableItem(20747, 1, "4611686018427387908", "health_restore", 439, 10000))
	obs := combatObs(30, 100, 0, 0) // 30% health < 50%
	_, potion, err := runElixirPotion(t, view, obs, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if potion == nil {
		t.Fatal("expected a healing potion at low health in combat")
	}
	action, _ := potion["action"].(map[string]any)
	if action == nil || action["spellId"] != float64(439) || action["capability"] != "consume" {
		t.Fatalf("wrong healing potion action: %v", potion)
	}
	if potion["cooldownMs"] != float64(10000) {
		t.Fatalf("expected the observed 10000ms potion cooldown, got %v", potion["cooldownMs"])
	}
}

func TestChooseCombatPotionManaAtLowMana(t *testing.T) {
	view := baseView(consumableItem(20748, 1, "4611686018427387909", "mana_restore", 436, 60000))
	obs := combatObs(100, 100, 20, 100) // full health, 20% mana < 50%
	_, potion, err := runElixirPotion(t, view, obs, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if potion == nil {
		t.Fatal("expected a mana potion at low mana in combat")
	}
	action, _ := potion["action"].(map[string]any)
	if action == nil || action["spellId"] != float64(436) {
		t.Fatalf("wrong mana potion action: %v", potion)
	}
}

func TestChooseCombatPotionSkipsWhenHealthyOrOutOfCombat(t *testing.T) {
	view := baseView(consumableItem(20747, 1, "4611686018427387908", "health_restore", 439, 10000))
	// Healthy in combat: no potion.
	healthy := combatObs(90, 100, 0, 0)
	_, potion, err := runElixirPotion(t, view, healthy, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if potion != nil {
		t.Fatalf("must not potion at high health: %v", potion)
	}
	// Low health but out of combat: no combat potion (elixir path owns that).
	outOfCombat := quietObs()
	_, potion, err = runElixirPotion(t, view, outOfCombat, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if potion != nil {
		t.Fatalf("must not use a combat potion out of combat: %v", potion)
	}
}
