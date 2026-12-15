package buddyactions

import (
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
)

// A root (MOVEMENTFLAG_ROOT, 0x800) stops movement, not casting. Run 3 on
// 15 Dec 2026: an Ironbark Protector's root (28858) held the tank for 14 s and
// the observation reported every learned ability not ready, so the tank's Lua
// never pressed Taunt while the add killed the healer 14 yards away. The
// readiness observation must keep reporting a rooted caster's spells; falling
// stays excluded as before.
func TestEncounterSpellsStayReadyWhileRooted(t *testing.T) {
	for _, tc := range []struct {
		name  string
		flags uint32
		ready bool
	}{
		{"standing", 0, true},
		{"rooted", 0x800, true},
		{"falling", 0x1000, false},
	} {
		s, f, _ := genericCastRig(t)
		learnSpells(s, 355)
		self := f.world.Self
		self.ClassKnown, self.ClassId, self.PowerKnown, self.PowerType, self.Power, self.MaxPower = true, 1, true, 1, 1000, 1000
		self.ShapeshiftFormKnown, self.ShapeshiftForm = true, 18
		self.MovementFlagsKnown, self.MovementFlags = true, tc.flags
		out := &actionsv1.EncounterObservationResponse{Spells: map[string]*actionsv1.EncounterSpell{}}
		s.encounterSpells(f.world, nil, out)
		taunt := out.Spells["355"]
		if taunt == nil || !taunt.Available || taunt.Ready != tc.ready {
			t.Fatalf("%s (movement flags %#x): Taunt %+v, want ready=%v", tc.name, tc.flags, taunt, tc.ready)
		}
	}
}
