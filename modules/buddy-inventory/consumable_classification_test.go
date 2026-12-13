package buddyinventory

import (
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
)

// TestConsumableClassificationExposesPotionElixirFlaskCategories proves PR 2's
// observation half: a subclass 1/2/3 consumable's on-use spell is reflected as a
// health or mana potion, battle/guardian elixir or flask, together with the
// shared potion cooldown category. These are data for the Lua consumables
// policy, never a decision or permission to use the item.
func TestConsumableClassificationExposesPotionElixirFlaskCategories(t *testing.T) {
	for _, tc := range []struct {
		name     string
		subclass uint32
		spell    uint32
		category string
		cooldown uint32
		coolMs   uint32
	}{
		{"healing_potion", 1, 439, "health_restore", 4, 10000},
		{"mana_potion", 1, 436, "mana_restore", 4, 60000},
		{"battle_elixir", 2, 2367, "battle_elixir", 0, 0},
		{"guardian_elixir", 2, 673, "guardian_elixir", 0, 0},
		{"flask", 3, 17626, "flask", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := fixtureInventory()
			f.a.SessionId, f.a.SelfGuid = "body", 6
			item := f.w.InventoryBags[0].Slots[0]
			item.Entry = 60001
			s.metadata[60001] = itemMetadata{known: true, entry: 60001, class: 0, subclass: tc.subclass, onUseSpells: [5]uint32{tc.spell}}
			s.queried[60001] = true
			s.session = &consumableTestSession{fakeInventory: f, auras: &actionsv1.PlayerAuras{TargetGuid: 6, Complete: true, Revision: 1}}
			view := stateInventory(t, s)
			found := false
			for _, it := range view.Items {
				if it.Item.GetEntry() != 60001 {
					continue
				}
				found = true
				cons := it.GetConsumable()
				if cons == nil || len(cons.Spells) != 1 {
					t.Fatalf("classified consumable metadata missing for entry 60001: %+v", cons)
				}
				sp := cons.Spells[0]
				if sp.SpellId != tc.spell {
					t.Errorf("spell id = %d, want %d", sp.SpellId, tc.spell)
				}
				if sp.Category != tc.category {
					t.Errorf("category = %q, want %q", sp.Category, tc.category)
				}
				if sp.CooldownCategory != tc.cooldown {
					t.Errorf("cooldown category = %d, want %d", sp.CooldownCategory, tc.cooldown)
				}
				if sp.CategoryCooldownMs != tc.coolMs {
					t.Errorf("category cooldown ms = %d, want %d", sp.CategoryCooldownMs, tc.coolMs)
				}
			}
			if !found {
				t.Fatal("item entry 60001 not present in reflected view")
			}
		})
	}
}

// TestConsumableContextExposesActiveElixirFlaskAuras proves the active-aura
// half: a flask or battle/guardian elixir aura already on self is reflected as a
// ConsumableContext flag so the Lua policy never stacks a flask on elixirs. It
// is an observation, never a permission to consume.
func TestConsumableContextExposesActiveElixirFlaskAuras(t *testing.T) {
	s, f := fixtureInventory()
	f.a.SessionId, f.a.SelfGuid = "body", 6
	item := f.w.InventoryBags[0].Slots[0]
	item.Entry = 60001
	s.metadata[60001] = itemMetadata{known: true, entry: 60001, class: 0, subclass: 3, onUseSpells: [5]uint32{17626}}
	s.queried[60001] = true
	s.session = &consumableTestSession{fakeInventory: f, auras: &actionsv1.PlayerAuras{
		TargetGuid: 6, Complete: true, Revision: 1,
		Auras: []*actionsv1.ObservedAura{
			{SpellId: 17626, CasterGuid: 6, Positive: true, Revision: 1}, // Flask of the Titans
			{SpellId: 2367, CasterGuid: 6, Positive: true, Revision: 1},  // Lesser Strength (battle elixir)
		},
	}}
	ctx := stateInventory(t, s).GetConsumableContext()
	if !ctx.GetFlaskAuraActive() {
		t.Error("active flask aura not reflected", ctx)
	}
	if !ctx.GetBattleElixirAuraActive() {
		t.Error("active battle elixir aura not reflected", ctx)
	}
	if ctx.GetGuardianElixirAuraActive() {
		t.Error("guardian elixir aura should not be active", ctx)
	}
}
