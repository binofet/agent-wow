package spellcatalog

import "testing"

// The elixir/flask classification comes from the realm's spell groups: battle
// elixirs and guardian elixirs coexist, and a flask belongs to both groups and
// therefore replaces both. Potion health/mana restore comes from the on-use
// spell's effects. These are observations for the consumables policy.
func TestConsumableCategoryFor(t *testing.T) {
	c := Default()
	cases := []struct {
		id   uint32
		want ConsumableCategory
	}{
		{17626, ConsumableFlask},           // flask in battle+guardian groups
		{28518, ConsumableFlask},           // flask
		{2367, ConsumableBattleElixir},     // battle elixir (group 1 only)
		{673, ConsumableGuardianElixir},    // guardian elixir (group 2 only)
		{439, ConsumableHealthRestore},     // Healing Potion (effect kind 10)
		{436, ConsumableManaRestore},       // Restore Mana (effect kind 30)
		{99999999, ConsumableUnclassified}, // unknown spell
		{0, ConsumableUnclassified},        // zero id
	}
	for _, tc := range cases {
		if got := c.ConsumableCategoryFor(tc.id); got != tc.want {
			t.Errorf("ConsumableCategoryFor(%d) = %v, want %v", tc.id, got, tc.want)
		}
	}
}

func TestConsumableCategoryString(t *testing.T) {
	cases := []struct {
		cat  ConsumableCategory
		want string
	}{
		{ConsumableUnclassified, "unclassified"},
		{ConsumableHealthRestore, "health_restore"},
		{ConsumableManaRestore, "mana_restore"},
		{ConsumableBattleElixir, "battle_elixir"},
		{ConsumableGuardianElixir, "guardian_elixir"},
		{ConsumableFlask, "flask"},
	}
	for _, tc := range cases {
		if got := tc.cat.String(); got != tc.want {
			t.Errorf("ConsumableCategory(%d).String() = %q, want %q", tc.cat, got, tc.want)
		}
	}
}

// A nil catalog must not panic and must classify everything as unclassified.
func TestConsumableCategoryForNilCatalog(t *testing.T) {
	var c *Catalog
	if got := c.ConsumableCategoryFor(17626); got != ConsumableUnclassified {
		t.Errorf("nil catalog ConsumableCategoryFor = %v, want unclassified", got)
	}
}
