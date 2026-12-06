package buddyactions

import (
	"context"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/channelstate"
	"github.com/agent-wow/agent-wow/pkg/spellcatalog"
)

func (s *Service) buffCasterAvailableLocked(w *worldv1.SnapshotResponse, spell spellcatalog.Spell) bool {
	self := w.GetSelf()
	return !s.closed && self.GetGuid() == s.selfGUID && waterBreathPlayer(self, self.GetMapId()) &&
		self.UnitFlags&(0x2000|0x00040000|0x00400000|0x00800000) == 0 && channelstate.Idle(self) &&
		!s.clientControlLost && !s.clientControlRestoring && !s.state.CastPending &&
		!s.state.MotionUnconfirmed && s.state.InteractionOwner == "" &&
		(spell.CastMs == 0 || !s.state.Moving && self.MovementFlags&0xff == 0) &&
		(spell.GcdMs == 0 || !s.now().Before(s.nextHeal) && !s.now().Before(s.nextAssist)) &&
		(s.buffOp == nil || s.buffOp.view.Phase != "waiting_server")
}
func (s *Service) buffRankAvailableLocked(self *worldv1.PlayerState, spell spellcatalog.Spell) bool {
	return spell.Capability().Kind == spellcatalog.Buff && s.knownSpells[spell.ID] &&
		s.encounterRankResourcesAvailable(spell, self)
}

// Friendly stat and breathing buffs target the player's GUID. Only the
// caster has to be able to act. A mount or ship does not invalidate the ally.
func observedBuffRecipient(p *worldv1.PlayerState, mapID uint32) bool {
	return p.GetGuid() != 0 && p.Guid>>48 == 0 && p.Present && p.MapKnown && p.MapId == mapID &&
		p.AliveKnown && p.Alive && p.PlayerFlags&0x10 == 0 && p.DynamicFlags&0x20 == 0 &&
		p.PositionKnown && !p.PositionInferred && finite(playerPosition(p))
}

// CastBuff executes exactly the selected learned friendly aura spell. Lua owns
// recipient, rank, usefulness, stronger-aura, mana-reserve and refresh decisions.
func (s *Service) CastBuff(ctx context.Context, r *actionsv1.CastBuffRequest) (*actionsv1.State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.typedSpellPressLocked(ctx, r.GetSessionId(), r.GetSelfGuid(), r.GetSpellId(), r.GetTargetGuid(), "buff", nil)
}
