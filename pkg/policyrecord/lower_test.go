package policyrecord

import (
	"encoding/json"
	"reflect"
	"testing"
)

// Lowering is the inverse of Action: a canonical action becomes the action
// object the harness already dispatches, bound to the tick's session, body
// and visit. Mapping it back up gives the same button, target and movement.
func TestLowerInvertsTheActionMapping(t *testing.T) {
	e := NewEncounter(0)
	raw := encounterFixture()
	observation, _ := e.Observe(1, 0, raw)
	spell := e.Spells.Assign(1, 133)
	three, far := 3, 28.0
	bearing, ms := 0.5, uint32(400)
	keep := &Intent{Kind: "keep"}
	for name, c := range map[string]struct {
		in         Action
		capability string
		dropped    []string
	}{
		"spell on a unit": {Action{Button: Button{Kind: "spell", Slot: &spell}, Target: Target{Kind: "unit", Slot: &three}, Move: Move{Intent: keep}}, "cast_spell", nil},
		"spell on self":   {Action{Button: Button{Kind: "spell", ID: 133}, Target: Target{Kind: "self"}, Move: Move{Intent: keep}}, "cast_spell", nil},
		"attack":          {Action{Button: Button{Kind: "attack"}, Target: Target{Kind: "unit", Slot: &three}}, "melee_start", nil},
		"stop attack":     {Action{Button: Button{Kind: "stop_attack"}, Target: Target{Kind: "keep"}}, "melee_stop", nil},
		"approach":        {Action{Button: Button{Kind: "none"}, Target: Target{Kind: "keep"}, Move: Move{Intent: &Intent{Kind: "to_unit", Slot: &three, Range: &far, LOS: true}}}, "approach_target", nil},
		"hold":            {Action{Button: Button{Kind: "none"}, Move: Move{Intent: &Intent{Kind: "hold"}}}, "stop_movement", nil},
		"step":            {Action{Button: Button{Kind: "none"}, Move: Move{Intent: &Intent{Kind: "step", Bearing: &bearing, Ms: &ms, Back: true}}}, "move_body", nil},
		// One action object per decision: the button is sent, the movement
		// intent is reported as dropped, never silently lost.
		"button and movement": {Action{Button: Button{Kind: "attack"}, Target: Target{Kind: "unit", Slot: &three}, Move: Move{Intent: &Intent{Kind: "hold"}, Keys: &Keys{Fwd: 1}}}, "melee_start", []string{"move.keys", "move.intent"}},
	} {
		lowered, dropped, err := e.Lower(c.in, raw)
		if err != nil || lowered["capability"] != c.capability || !reflect.DeepEqual(dropped, c.dropped) {
			t.Fatalf("%s: %v dropped %v err %v", name, lowered, dropped, err)
		}
		if lowered["sessionId"] != raw["sessionId"] || lowered["selfGuid"] != raw["selfGuid"] || lowered["visitId"] != raw["visitId"] || raw["sessionId"] == nil {
			t.Fatalf("%s: not bound to the tick's session, body and visit: %v", name, lowered)
		}
		// A JSON round trip is what the dispatcher sees.
		encoded, _ := json.Marshal(lowered)
		var action map[string]any
		_ = json.Unmarshal(encoded, &action)
		back, _ := e.Action(1, action, observation.Self.Pos)
		e.Normalize(&c.in)
		want := ActionKey(encode(t, c.in))
		if got := ActionKey(encode(t, back)); got[0] != want[0] || c.in.Target.Kind == "unit" && c.in.Button.Kind != "none" && got != want {
			t.Fatalf("%s: lowered then raised gives %v, want %v", name, got, want)
		}
		if in := c.in.Move.Intent; len(c.dropped) == 0 && in != nil && in.Kind != "keep" && back.Move.Intent.Kind != in.Kind {
			t.Fatalf("%s: intent %v became %v", name, in.Kind, back.Move.Intent.Kind)
		}
	}
	// Nothing to do is not an action, and a bare target change cannot be
	// carried yet.
	if lowered, dropped, err := e.Lower(Action{Button: Button{Kind: "none"}, Target: Target{Kind: "unit", Slot: &three}, Move: Move{Intent: keep}}, raw); lowered != nil || err != nil || len(dropped) != 1 {
		t.Fatal(lowered, dropped, err)
	}
	// What cannot be carried out is an error, never a guess.
	free, ground := 99, [3]float64{1, 2, 3}
	for name, bad := range map[string]Action{
		"free unit slot":   {Button: Button{Kind: "attack"}, Target: Target{Kind: "unit", Slot: &free}},
		"free spell slot":  {Button: Button{Kind: "spell", Slot: &free}, Target: Target{Kind: "self"}},
		"slot and id":      {Button: Button{Kind: "spell", Slot: &spell, ID: 116}, Target: Target{Kind: "self"}},
		"no spell":         {Button: Button{Kind: "spell"}, Target: Target{Kind: "self"}},
		"ground target":    {Button: Button{Kind: "spell", ID: 133}, Target: Target{Kind: "ground", Rel: &ground}},
		"item":             {Button: Button{Kind: "item"}},
		"travel to point":  {Button: Button{Kind: "none"}, Move: Move{Intent: &Intent{Kind: "to_point", Rel: &ground}}},
		"step lacks parts": {Button: Button{Kind: "none"}, Move: Move{Intent: &Intent{Kind: "step"}}},
	} {
		if lowered, _, err := e.Lower(bad, raw); err == nil || lowered != nil {
			t.Fatalf("%s lowered to %v", name, lowered)
		}
	}
}
