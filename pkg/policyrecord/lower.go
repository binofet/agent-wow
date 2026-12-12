package policyrecord

import (
	"errors"
	"fmt"
	"strconv"
)

// Lower turns a canonical action into the action object today's harness
// dispatches, the inverse of Action. It names no new capability: the result
// goes through the same resolve, admission and send path as a Lua action.
//
// One decision carries one action object today, so a button wins over a
// movement intent in the same action; what could not be carried is returned
// in dropped. A nil map with a nil error means "no action this tick".
// raw is the encounter observation of the tick, which supplies the session,
// body and visit binding every action must repeat.
func (e *Encounter) Lower(action Action, raw map[string]any) (lowered map[string]any, dropped []string, err error) {
	bind := func(capability string) map[string]any {
		out := map[string]any{"capability": capability}
		for _, key := range []string{"sessionId", "selfGuid", "visitId"} {
			if value, ok := raw[key]; ok {
				out[key] = value
			}
		}
		return out
	}
	unit := func(slot *int) (string, error) {
		if slot == nil {
			return "", errors.New("unit slot missing")
		}
		guid, ok := e.Units.GUID(*slot)
		if !ok {
			return "", fmt.Errorf("unit slot %d is not assigned", *slot)
		}
		return strconv.FormatUint(guid, 10), nil
	}
	intent := action.Move.Intent
	moves := intent != nil && intent.Kind != "" && intent.Kind != "keep"
	if action.Move.Keys != nil {
		// No key-level actuator exists yet (spec decision 1).
		dropped = append(dropped, "move.keys")
	}
	switch action.Button.Kind {
	case "", "none":
	case "spell":
		id := action.Button.ID
		if action.Button.Slot != nil {
			slotID, ok := e.Spells.ID(*action.Button.Slot)
			if !ok || id != 0 && id != slotID {
				return nil, dropped, fmt.Errorf("spell slot %d does not hold spell %d", *action.Button.Slot, id)
			}
			id = slotID
		}
		if id == 0 {
			return nil, dropped, errors.New("spell button names no spell")
		}
		out := bind("cast_spell")
		out["spellId"] = float64(id)
		switch action.Target.Kind {
		case "unit":
			guid, err := unit(action.Target.Slot)
			if err != nil {
				return nil, dropped, err
			}
			out["targets"] = map[string]any{"mask": float64(2), "objectGuid": guid}
		case "self", "keep", "":
			out["targets"] = map[string]any{}
		default:
			return nil, dropped, fmt.Errorf("spell target kind %q cannot be lowered", action.Target.Kind)
		}
		if moves {
			dropped = append(dropped, "move.intent")
		}
		return out, dropped, nil
	case "attack":
		guid, err := unit(action.Target.Slot)
		if err != nil {
			return nil, dropped, err
		}
		out := bind("melee_start")
		out["targetGuid"] = guid
		if moves {
			dropped = append(dropped, "move.intent")
		}
		return out, dropped, nil
	case "stop_attack":
		if moves {
			dropped = append(dropped, "move.intent")
		}
		return bind("melee_stop"), dropped, nil
	default:
		return nil, dropped, fmt.Errorf("button kind %q cannot be lowered", action.Button.Kind)
	}
	if !moves {
		if action.Target.Kind == "unit" || action.Target.Kind == "self" {
			dropped = append(dropped, "target")
		}
		return nil, dropped, nil
	}
	switch intent.Kind {
	case "hold":
		return bind("stop_movement"), dropped, nil
	case "to_unit":
		guid, err := unit(intent.Slot)
		if err != nil {
			return nil, dropped, err
		}
		out := bind("approach_target")
		out["targetGuid"] = guid
		if intent.Range != nil {
			out["rangeYards"] = *intent.Range
		}
		if intent.MinRange != nil {
			out["minRangeYards"] = *intent.MinRange
		}
		if intent.Behind {
			out["behind"] = true
		}
		if intent.LOS {
			out["requireLos"] = true
		}
		return out, dropped, nil
	case "step":
		if intent.Bearing == nil || intent.Ms == nil {
			return nil, dropped, errors.New("step intent needs bearing and ms")
		}
		out := bind("move_body")
		out["bearingRadians"], out["durationMs"] = *intent.Bearing, float64(*intent.Ms)
		if intent.Jump {
			out["jump"] = true
		}
		if intent.Back {
			out["landing"] = "backpedal"
		}
		return out, dropped, nil
	}
	return nil, dropped, fmt.Errorf("move intent %q cannot be lowered", intent.Kind)
}

// Normalize completes a spell button so that it names both its slot and its
// spell. A policy may answer with either; records and comparisons carry both.
func (e *Encounter) Normalize(action *Action) {
	completeSpell(&action.Button, e.Spells.ID, e.Spells.Lookup)
}

// Normalize does the same from an observation's spell list.
func (o *Observation) Normalize(action *Action) {
	completeSpell(&action.Button, func(slot int) (uint32, bool) {
		for _, spell := range o.Spells {
			if spell.Slot == slot {
				return spell.ID, true
			}
		}
		return 0, false
	}, func(id uint32) (int, bool) {
		for _, spell := range o.Spells {
			if spell.ID == id {
				return spell.Slot, true
			}
		}
		return 0, false
	})
}

func completeSpell(button *Button, idOf func(int) (uint32, bool), slotOf func(uint32) (int, bool)) {
	if button.Kind != "spell" {
		return
	}
	if button.ID == 0 && button.Slot != nil {
		button.ID, _ = idOf(*button.Slot)
	}
	if button.Slot == nil && button.ID != 0 {
		if slot, ok := slotOf(button.ID); ok {
			button.Slot = &slot
		}
	}
}
