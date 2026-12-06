package gamecatalog

import "testing"

func TestRawEnhancementReferenceProvenanceAndDetachedRows(t *testing.T) {
	build, index, scope, ok := EnchantmentReferenceInfo()
	if !ok || build != 12340 || index != EnchantmentReferenceSHA256 || scope != "PUBLIC_BASE_REFERENCE_NOT_CURRENT_REALM_OR_ACTIVE_EFFECT_PROOF" {
		t.Fatal(build, index, scope, ok)
	}
	for _, table := range []string{"SpellItemEnchantment", "ItemRandomProperties", "ItemRandomSuffix", "GemProperties", "SpellItemEnchantmentCondition"} {
		id := uint32(1)
		switch table {
		case "ItemRandomProperties":
			id = 100
		case "ItemRandomSuffix":
			id = 10
		case "GemProperties":
			id = 1001
		case "SpellItemEnchantmentCondition":
			id = 121
		}
		row, found := LookupEnhancementReference(table, id)
		if !found || row["id"] != float64(id) {
			t.Fatal(table, row, found)
		}
		row["id"] = float64(0)
		again, _ := LookupEnhancementReference(table, id)
		if again["id"] != float64(id) {
			t.Fatal("mutable lookup corrupted pinned reference", table)
		}
	}
	if _, ok := LookupEnhancementReference("SpellItemEnchantment", ^uint32(0)); ok {
		t.Fatal("missing definition invented")
	}
	if _, ok := LookupEnhancementReference("Other", 1); ok {
		t.Fatal("unbounded reference table exposed")
	}
}
