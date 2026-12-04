package buddyactions

import (
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
)

const (
	fireball       uint32 = 133
	shadowBolt     uint32 = 686
	sinisterStrike uint32 = 1752
	autoAttack     uint32 = 6603
)

// Protocol class identity labels only; these carry no role, spell or action preference.
func observedClassName(id uint32) string {
	names := map[uint32]string{1: "warrior", 2: "paladin", 3: "hunter", 4: "rogue", 5: "priest", 6: "deathknight", 7: "shaman", 8: "mage", 9: "warlock", 11: "druid"}
	if name := names[id]; name != "" {
		return name
	}
	return "known_class"
}

func (s *Service) updateClassLocked() {
	s.state.ClassKnown = false
	s.state.ClassId = 0
	s.state.ClassName = ""
	s.state.CombatStyle = ""
	s.state.CombatSpellId = 0
	s.state.SinisterStrikeEnergyCost = 45
	s.state.MainhandWeaponVerified = false
	if s.improvedSinister2 {
		s.state.SinisterStrikeEnergyCost = 40
	} else if s.improvedSinister1 {
		s.state.SinisterStrikeEnergyCost = 42
	}
	if s.lastWorld == nil || s.lastWorld.Self == nil || s.lastWorld.Self.Guid != s.selfGUID || !s.lastWorld.Self.ClassKnown {
		return
	}
	p := s.lastWorld.Self
	s.state.ClassKnown = true
	s.state.ClassId = p.ClassId
	// These compatibility fields describe ownership, not a second native
	// rotation. Only an actual Lua decision may select a combat spell.
	s.state.ClassName = observedClassName(p.ClassId)
	s.state.CombatStyle = "lua"
	s.state.MainhandWeaponVerified = s.weaponReady(p)
}

func manaBudget(p *worldv1.PlayerState, percent uint64) uint64 {
	base := uint64(p.MaxPower)
	if p.BaseManaKnown && p.BaseMana > 0 {
		base = uint64(p.BaseMana)
	}
	return (base*percent + 99) / 100
}

func (s *Service) setKnownSpell(spell uint32, known bool) {
	if spell == 0 || known && !s.knownSpells[spell] && len(s.knownSpells) >= 4096 {
		return
	}
	if s.knownSpells == nil {
		s.knownSpells = make(map[uint32]bool)
	}
	if s.knownSpells[spell] != known {
		s.spellbookRevision++
	}
	if known {
		s.knownSpells[spell] = true
	} else {
		delete(s.knownSpells, spell)
	}
	if r := spellRankFor(spell); r.id != 0 {
		found := highestKnownSpell(s.knownSpells, r.family).id != 0
		switch r.family {
		case lesserHeal:
			s.state.KnownLesserHeal = found
		case smite:
			s.state.KnownSmite = found
		case fireball:
			s.state.KnownFireball = found
		case shadowBolt:
			s.state.KnownShadowBolt = found
		case sinisterStrike:
			s.state.KnownSinisterStrike = found
		default:
			goto special
		}
		return
	}
special:
	switch spell {
	case autoAttack:
		s.state.KnownAutoAttack = known
	case 13732:
		s.improvedSinister1 = known
	case 13863:
		s.improvedSinister2 = known
	}
}
func (s *Service) selectedSpellLocked(family uint32) spellRank {
	return highestKnownSpell(s.knownSpells, family)
}

func (s *Service) offensiveDamageLocked(spell, damage uint32) {
	if damage == 0 {
		return
	}
	switch spellRankFor(spell).family {
	case smite:
		s.state.SmiteDamageEvents++
		s.state.SmiteDamageTotal += uint64(damage)
	case fireball:
		s.state.FireballDamageEvents++
		s.state.FireballDamageTotal += uint64(damage)
	case shadowBolt:
		s.state.ShadowBoltDamageEvents++
		s.state.ShadowBoltDamageTotal += uint64(damage)
	case sinisterStrike:
		s.state.SinisterStrikeDamageEvents++
		s.state.SinisterStrikeDamageTotal += uint64(damage)
	default:
		kind := s.spellKindLocked(spell)
		if kind != "damage" && kind != "weapon_strike" {
			return
		}
	}
	s.state.AssistDamageEvents++
	s.state.AssistDamageTotal += uint64(damage)
}
