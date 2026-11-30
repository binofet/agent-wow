package gamecatalog

import "testing"

func TestSocketGemReferenceBindsItemAndActualProperty(t *testing.T) {
	g, ok := LookupSocketGem(40123, 1299)
	if !ok || g.EnchantmentID != 3526 || g.Color != 4 || g.RequiredLevel != 0 || g.RequiredSkill != 0 {
		t.Fatal(g, ok)
	}
	if _, ok := LookupSocketGem(40113, 1299); ok {
		t.Fatal("property alone cannot bind another gem item")
	}
	if _, ok := LookupSocketGem(40123, 0); ok {
		t.Fatal("missing property became gem metadata")
	}
}
