package policyact

import "github.com/agent-wow/agent-wow/pkg/policyrecord"

// Reference policies. They exist to exercise the socket and to give a
// baseline number to compare a trained policy against; neither is meant to
// play well.

// Idle never presses anything and leaves movement alone.
func Idle() Policy {
	return Policy{Source: "ref:idle", New: func(Hello) func(Obs) *policyrecord.Action {
		return func(Obs) *policyrecord.Action {
			return &policyrecord.Action{Button: policyrecord.Button{Kind: "none"}, Target: policyrecord.Target{Kind: "keep"},
				Move: policyrecord.Move{Intent: &policyrecord.Intent{Kind: "keep"}}}
		}
	}}
}

// RepeatLast presses again whatever the body last pressed, on the unit it
// has selected, while it is in combat and not casting. It is the simplest
// policy whose answer depends on the observation.
func RepeatLast() Policy {
	return Policy{Source: "ref:repeat-last", New: func(Hello) func(Obs) *policyrecord.Action {
		idle := Idle().New(Hello{})
		var last *policyrecord.Button
		return func(o Obs) *policyrecord.Action {
			action := idle(o)
			if o.Obs == nil {
				return action
			}
			// The cast bar names the spell last pressed; remember it.
			if cast := o.Obs.Self.Casting; cast != nil {
				for _, spell := range o.Obs.Spells {
					if spell.ID == cast.Spell {
						slot := spell.Slot
						last = &policyrecord.Button{Kind: "spell", Slot: &slot, ID: spell.ID}
					}
				}
				return action
			}
			inCombat := o.Obs.Self.InCombat != nil && *o.Obs.Self.InCombat
			if last == nil || !inCombat || o.Obs.Self.Target == nil {
				return action
			}
			action.Button = *last
			action.Target = policyrecord.Target{Kind: "unit", Slot: o.Obs.Self.Target}
			return action
		}
	}}
}

// Named returns a reference policy by name.
func Named(name string) (Policy, bool) {
	switch name {
	case "idle":
		return Idle(), true
	case "repeat-last":
		return RepeatLast(), true
	}
	return Policy{}, false
}
