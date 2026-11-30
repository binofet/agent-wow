package buddyactions

import (
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/spellcatalog"
)

type enemyCastIdentity struct {
	guid     uint64
	revision uint64
}

func (s *Service) interruptAvailableLocked(r spellcatalog.Spell, self *worldv1.PlayerState, enemy *worldv1.CreatureState) bool {
	if !r.RangeKnown || r.MaxHostile <= 0 || !self.PowerKnown || int32(self.PowerType) != r.Power ||
		r.CastMs != 0 || s.now().Before(s.spellReady[r.ID]) ||
		r.GcdMs > 0 && (s.now().Before(s.nextAssist) || s.now().Before(s.nextHeal)) ||
		uint64(self.Power) < spellCost(r, self) || !s.casterRequirementsLocked(r) {
		return false
	}
	return interruptInRange(s.pos, enemy, r.MinHostile, interruptRange(r, self, enemy))
}

func interruptInRange(caster position, enemy *worldv1.CreatureState, minimum, maximum float64) bool {
	target, known, _ := creaturePosition(enemy)
	if !known {
		return false
	}
	d := distance(caster, target)
	return d >= minimum && d <= maximum
}
