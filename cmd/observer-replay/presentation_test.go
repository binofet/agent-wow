package main

import (
	"encoding/json"
	"testing"
)

func observedGearCharacter(t *testing.T) ViewCharacter {
	t.Helper()
	var appearance liveAppearance
	if err := json.Unmarshal([]byte(`{"playerFlags":3072,"visibleItems":[{"slot":15,"entryId":19019,"packedEnchantment":18548588},{"slot":0,"entryId":0,"packedEnchantment":0},{"slot":16,"packedEnchantment":0}]}`), &appearance); err != nil {
		t.Fatal(err)
	}
	return withObservedVisibleItems(ViewCharacter{GUID: 3, Race: 1, Class: 1}, &appearance)
}

func TestPresentationDefaultFaithfulAndHideModes(t *testing.T) {
	c := observedGearCharacter(t)
	normal, err := loadPresentation("normal", "normal", "")
	if err != nil {
		t.Fatal(err)
	}
	if got := normal.character(c); got != c {
		t.Fatal("normal mode changed observed gear")
	}
	for _, tc := range []struct{ gear, enchants string }{{"hide", "normal"}, {"normal", "hide"}} {
		p, err := loadPresentation(tc.gear, tc.enchants, "")
		if err != nil {
			t.Fatal(err)
		}
		got := p.character(c)
		if !got.VisibleEnchantmentsKnown[15] || got.VisibleEnchantments[15] != 0 {
			t.Fatal("enchant hiding failed")
		}
		if tc.gear == "hide" && (!got.VisibleItemsKnown[15] || got.VisibleItems[15] != 0) {
			t.Fatal("gear hiding failed")
		}
		if tc.gear == "normal" && got.VisibleItems[15] != c.VisibleItems[15] {
			t.Fatal("enchant hiding changed item")
		}
		if got.PlayerFlags != c.PlayerFlags || got.PlayerFlagsKnown != c.PlayerFlagsKnown {
			t.Fatal("observed hide-helm/cloak flags changed")
		}
	}
	if c.VisibleItems[15] != 19019 || c.VisibleEnchantments[15] != 18548588 {
		t.Fatal("settings mutated observations")
	}
}

func TestPresentationTypedPlayerSlotOverridesRemainLocal(t *testing.T) {
	c := observedGearCharacter(t)
	p, err := decodePresentation(viewPresentation{gear: "hide", enchants: "hide"}, []byte(`{"version":1,"players":{"3":{"gear":"normal","enchants":"normal","slots":{"15":{"entryId":0,"packedEnchantment":0},"5":{"entryId":57}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	frame := liveFrame{actor: c, scene: map[uint64]liveSceneUnit{3: {player: true, character: c}, 9: {character: ViewCharacter{GUID: 9}}}}
	rendered := p.frame(frame)
	if rendered.actor.VisibleItems[15] != 0 || rendered.actor.VisibleEnchantments[15] != 0 || rendered.actor.VisibleItems[5] != 57 {
		t.Fatal("typed override not applied")
	}
	if rendered.scene[3].character != rendered.actor {
		t.Fatal("self/nearby presentation diverged")
	}
	if frame.actor != c || frame.scene[3].character != c || rendered.scene[9].character != frame.scene[9].character {
		t.Fatal("presentation changed source or NPC")
	}
	other := c
	other.GUID = 4
	if got := p.character(other); got.VisibleItems[15] != 0 || !got.VisibleItemsKnown[15] {
		t.Fatal("unmatched player did not use global hide")
	}
}

func TestPresentationRejectsInvalidConfig(t *testing.T) {
	for _, raw := range []string{
		`{"version":2}`, `{"version":1,"unknown":true}`, `{"version":1} {}`,
		`{"version":1,"players":{"03":{}}}`, `{"version":1,"players":{"0":{}}}`,
		`{"version":1,"players":{"17379390962022744065":{}}}`,
		`{"version":1,"players":{"3":{"gear":"costume"}}}`,
		`{"version":1,"players":{"3":{"slots":{"19":{"entryId":1}}}}}`,
		`{"version":1,"players":{"3":{"slots":{"015":{"entryId":1}}}}}`,
		`{"version":1,"players":{"3":{"slots":{"15":{"entryId":-1}}}}}`,
		`{"version":1,"players":{"3":{"slots":{"15":{"packedEnchantment":4294967296}}}}}`,
	} {
		if _, err := decodePresentation(viewPresentation{}, []byte(raw)); err == nil {
			t.Fatalf("accepted invalid config %s", raw)
		}
	}
	if _, err := loadPresentation("costume", "normal", ""); err == nil {
		t.Fatal("invalid CLI mode accepted")
	}
}
