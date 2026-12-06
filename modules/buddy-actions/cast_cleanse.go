package buddyactions

import (
	"context"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/spellcatalog"
)

func (s *Service) cleanseCasterAvailableLocked(w *worldv1.SnapshotResponse, r spellcatalog.Spell) bool {
	self := w.GetSelf()
	return !s.closed && safeSelfCombat(w, s.selfGUID) == "" && self.UnitFlags&0x2000 == 0 &&
		self.ChannelSpellId == 0 && !s.clientControlLost && !s.clientControlRestoring &&
		!s.state.CastPending && !s.state.MotionUnconfirmed && s.state.InteractionOwner == "" &&
		(r.CastMs == 0 || !s.state.Moving && self.MovementFlags&0xff == 0) &&
		(r.GcdMs == 0 || !s.now().Before(s.nextHeal) && !s.now().Before(s.nextAssist))
}

func (s *Service) cleanseRankAvailableLocked(self *worldv1.PlayerState, r spellcatalog.Spell) bool {
	return r.Capability().Kind == spellcatalog.Cleanse && s.knownSpells[r.ID] && self != nil &&
		self.PowerKnown && int32(self.PowerType) == r.Power && uint64(self.Power) >= spellCost(r, self) &&
		!s.spellOnCooldownLocked(r) && casterRequirementsObserved(r, self)
}

func (s *Service) cleanseTargetObservedLocked(w *worldv1.SnapshotResponse, target uint64, online map[uint64]bool) bool {
	p := observedHealingPlayer(w, target)
	if !healablePlayer(p, w.GetSelf().GetMapId()) {
		return false
	}
	if target == s.selfGUID || online[target] {
		return true
	}
	team := observedPlayerTeam(w.Self)
	return team != 0 && observedPlayerTeam(p) == team
}

// CastCleanse executes one caller-selected learned dispel on an exact observed
// harmful aura. It never chooses a patient, aura, spell rank or support priority.
// The server chooses which eligible aura a dispel actually removes; the effect
// receipt requires its log and an actual compatible aura's observed removal;
// the requested slot is an eligibility guard, not a server-side aura selector.
func (s *Service) CastCleanse(ctx context.Context, r *actionsv1.CastCleanseRequest) (*actionsv1.State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.typedSpellPressLocked(ctx, r.GetSessionId(), r.GetSelfGuid(), r.GetSpellId(), r.GetTargetGuid(), "cleanse", func(op *supportAttempt) {
		// Aura fields are receipt annotations. They do not select the realm's
		// dispelled aura or grant permission to press the chosen spell.
		if r.GetAuraSlot() >= 255 {
			return
		}
		set := s.buffAuras[r.GetTargetGuid()]
		if set == nil {
			return
		}
		aura := set.slots[r.GetAuraSlot()]
		if aura.revision != r.GetAuraRevision() || aura.spell != r.GetAuraSpellId() {
			return
		}
		spell, known := s.learnedContractsLocked()[r.GetSpellId()]
		if !known {
			return
		}
		baseline, eligible := map[uint8]observedBuffAura{}, map[uint32]bool{}
		for slot, observed := range set.slots {
			if s.observedDispelMask(observed)&spell.FriendlyDispelMask() != 0 {
				baseline[uint8(slot)], eligible[observed.spell] = observed, true
			}
		}
		op.cleanseAura, op.cleanseBaseline, op.cleanseEligible, op.cleanseLogs = aura.spell, baseline, eligible, map[uint32]bool{}
	})
}
