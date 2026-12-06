package buddyactions

import (
	"context"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/spellcatalog"
)

const selfCastCapability = "cast_self"

func isChanneledSpell(spell spellcatalog.Spell) bool {
	return spell.Attrs[1]&(0x4|0x40) != 0
}

func (s *Service) selfCastBusyLocked() bool {
	return s.state.CastPending || s.state.Moving || s.state.Traveling || s.state.MotionUnconfirmed ||
		s.state.AutoAttackUnconfirmed || s.state.InteractionOwner != "" || s.state.Practicing ||
		s.fargodeep.active || s.recovery.state.Active ||
		s.now().Before(s.nextHeal) || s.now().Before(s.nextAssist)
}

// Use target selectors and packet requirements from the learned spell's DBC
// row. The native client does not choose a spell or interpret its effects.
func supportsSelfCast(spell spellcatalog.Spell) bool {
	if spell.Attrs[0]&0x40 != 0 || !spell.TimingKnown || !spell.RangeKnown || len(spell.Effects) == 0 ||
		spell.ItemClass >= 0 || spell.Focus != 0 || spell.Facing != 0 || spell.Behind ||
		spell.TargetMask&^uint32(2) != 0 {
		return false
	}
	for _, effect := range spell.Effects {
		if (effect.A != 1 && effect.A != 21) || effect.B != 0 || effect.Chain > 1 || effect.Radius != 0 {
			return false
		}
	}
	return true
}

// CastSelf writes one ordinary learned spell explicitly targeted at this body.
func (s *Service) CastSelf(ctx context.Context, r *actionsv1.CastSelfRequest) (*actionsv1.State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.typedSpellPressLocked(ctx, r.GetSessionId(), r.GetSelfGuid(), r.GetSpellId(), r.GetSelfGuid(), selfCastCapability, nil)
}
