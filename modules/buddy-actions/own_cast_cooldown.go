package buddyactions

import "time"

// spellAttrDisabledWhileActive (SPELL_ATTR0_DISABLED_WHILE_ACTIVE) starts the
// cooldown on SMSG_COOLDOWN_EVENT instead of at cast GO.
const spellAttrDisabledWhileActive = 0x01000000

// A 3.3.5 client starts its own spell and category cooldowns when the server
// reports its cast GO; the server does not send SMSG_SPELL_COOLDOWN for them.
// Mirror that observation so reflected availability stops reporting a spent
// cooldown as ready. This is an observation for Lua only: a press is still
// encoded and sent, and the server remains the authority on NOT_READY.
func (s *Service) observeOwnSpellGoCooldownLocked(p []byte, id uint32, validTargets bool) {
	item, _, err := readGUID(p)
	if err != nil || item != s.selfGUID || !s.knownSpells[id] {
		return
	}
	r, ok := s.learnedContractsLocked()[id]
	if !ok || r.CooldownMs == 0 && r.CategoryCooldownMs == 0 || r.Attrs[0]&spellAttrDisabledWhileActive != 0 {
		return
	}
	now := s.now()
	if s.spellReady == nil {
		s.spellReady = map[uint32]time.Time{}
	}
	until := now.Add(time.Duration(max(r.CooldownMs, r.CategoryCooldownMs)) * time.Millisecond)
	if validTargets {
		s.noteOwnSpellDeadlineLocked(id, until)
	}
	if until.After(s.spellReady[id]) {
		s.spellReady[id] = until
	}
	if r.Category == 0 || r.CategoryCooldownMs == 0 {
		return
	}
	if s.categoryReady == nil {
		s.categoryReady = map[uint32]time.Time{}
	}
	if until := now.Add(time.Duration(r.CategoryCooldownMs) * time.Millisecond); until.After(s.categoryReady[r.Category]) {
		s.categoryReady[r.Category] = until
	}
}
