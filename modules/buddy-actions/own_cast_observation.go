package buddyactions

import (
	"encoding/binary"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// The body's own cast and global cooldown, observed from what the server
// said — never from the fact that a press was sent. A press with no server
// reply yet shows no cast. These are read-only facts for Lua: nothing in
// this file consults, changes, delays, coalesces or refuses any press, cast
// or movement decision, under any name. Whether to press stays Lua's.

// The longest cast time in the build-12340 spell catalog is five minutes
// (the same bound buddy-world applies to creature casts). A server-reported
// duration beyond it is clamped, never extended into invented time.
const maxOwnCastMs = 300000

// SPELL_FAILED_SPELL_IN_PROGRESS: the server answering that a cast is
// already running. It corroborates a running cast but names no spell,
// target or end, so it neither sets nor clears the observation.
const spellFailedCastInProgress = 105

// observedOwnCast is one server-evidenced cast with a cast time, from
// SMSG_SPELL_START until its SMSG_SPELL_GO, failure or interruption.
type observedOwnCast struct {
	spell  uint32
	count  byte
	target uint64
	until  time.Time
}

// observedOwnLaunch marks an instant start (SMSG_SPELL_START with duration
// zero): no cast bar, but the launch still starts the global cooldown. Its
// GO consumes the marker instead of restarting that window.
type observedOwnLaunch struct {
	spell uint32
	count byte
}

// Spell GO precedes its target mask with hit and miss lists. A cast header
// alone cannot establish a start or launch. Validate the mandatory prefix,
// including a packed object target if present, before changing the observation.
func ownCastTarget(body []byte, launched bool) (uint64, bool) {
	if launched {
		if len(body) < 2 {
			return 0, false
		}
		end := 1 + int(body[0])*8
		if end >= len(body) {
			return 0, false
		}
		misses := body[end]
		body = body[end+1:]
		for range misses {
			if len(body) < 9 {
				return 0, false
			}
			n := 9
			if body[8] == 11 {
				n++
			} // SPELL_MISS_REFLECT has an extra result byte.
			if n > len(body) {
				return 0, false
			}
			body = body[n:]
		}
	}
	if len(body) < 4 {
		return 0, false
	}
	const objectMask = 0x2 | 0x200 | 0x800 | 0x8000 | 0x10000
	if binary.LittleEndian.Uint32(body)&objectMask == 0 {
		return 0, true
	}
	target, _, err := readGUID(body[4:])
	return target, err == nil
}

// observeOwnCastPacketLocked records the body's own cast and global
// cooldown facts from server packets. It runs before the press, support,
// buff and recovery handlers consume a packet, and before any of them can
// shape what the observation reports. Malformed packets are not evidence:
// they are silently skipped without touching existing facts.
func (s *Service) observeOwnCastPacketLocked(op uint32, p []byte) {
	switch op {
	case opcode.SMSGSpellStart:
		// [source GUID][caster GUID][cast count][spell][cast flags][duration][target mask (+target)]
		guid, count, spell, offset, err := castEvent(p)
		if err != nil || guid != s.selfGUID || spell == 0 {
			return
		}
		target, ok := ownCastTarget(p[offset+8:], false)
		if !ok {
			return
		}
		duration := binary.LittleEndian.Uint32(p[offset+4:])
		if duration == 0 {
			// An instant start: it sets no casting but does start the
			// global cooldown. A stale tracked cast is left for its own GO.
			s.ownLaunch = observedOwnLaunch{spell: spell, count: count}
			s.startOwnGCDLocked(spell)
			return
		}
		// The server serialises casts: a new evidenced start supersedes any
		// earlier tracked cast of this body.
		s.ownCast = observedOwnCast{spell: spell, count: count, target: target,
			until: s.now().Add(time.Duration(min(duration, maxOwnCastMs)) * time.Millisecond)}
		s.ownLaunch = observedOwnLaunch{}
		s.startOwnGCDLocked(spell)
	case opcode.SMSGSpellGo:
		guid, count, spell, offset, err := castEvent(p)
		if err != nil || guid != s.selfGUID || spell == 0 {
			return
		}
		// Keep the existing readiness mirror independent of the extra
		// validation for the published deadline.
		_, validTargets := ownCastTarget(p[offset+8:], true)
		s.observeOwnSpellGoCooldownLocked(p, spell, validTargets)
		if !validTargets {
			return
		}
		if s.ownCast.spell == spell && s.ownCast.count == count {
			// The tracked cast launched. Its global cooldown already began
			// at the server-evidenced start; do not restart it here.
			s.ownCast = observedOwnCast{}
			return
		}
		if s.ownLaunch.spell == spell && s.ownLaunch.count == count {
			s.ownLaunch = observedOwnLaunch{}
			return
		}
		// A GO with no preceding start evidence is a launch on its own
		// (servers or sessions that do not serialise an instant start).
		s.startOwnGCDLocked(spell)
	case opcode.SMSGSpellDelayed:
		// Pushback names a caster and a delay, without a spell or cast count.
		// Extend only a live cast of this body, never the GCD or an expired cast.
		caster, n, err := readGUID(p)
		now := s.now()
		if err != nil || caster != s.selfGUID || len(p) != n+4 || !now.Before(s.ownCast.until) {
			return
		}
		delay := time.Duration(binary.LittleEndian.Uint32(p[n:])) * time.Millisecond
		if delay > 0 && s.ownCast.until.Sub(now)+delay <= maxOwnCastMs*time.Millisecond {
			s.ownCast.until = s.ownCast.until.Add(delay)
		}
	case opcode.SMSGSpellFailure, opcode.SMSGSpellFailedOther:
		// [caster GUID][cast count][spell][interruption result]
		caster, n, err := readGUID(p)
		if err != nil || caster != s.selfGUID || n+6 > len(p) {
			return
		}
		count, spell := p[n], binary.LittleEndian.Uint32(p[n+1:])
		if spell == 0 {
			return
		}
		if s.ownCast.spell == spell && s.ownCast.count == count {
			s.ownCast = observedOwnCast{}
		}
		if s.ownLaunch.spell == spell && s.ownLaunch.count == count {
			s.ownLaunch = observedOwnLaunch{}
		}
		// The global cooldown is not cleared: an interrupted or failed cast
		// still started its window, which is what the server's own NOT_READY
		// answers have been measured against.
	case opcode.SMSGCastFailed:
		// [cast count][spell][result (+ result-specific parameters)] —
		// implicitly this body's own press outcome; no caster GUID.
		if len(p) < 6 {
			return
		}
		count, spell, result := p[0], binary.LittleEndian.Uint32(p[1:]), p[5]
		if spell == 0 || result == spellFailedCastInProgress {
			return
		}
		if s.ownCast.spell == spell && s.ownCast.count == count {
			s.ownCast = observedOwnCast{}
		}
		if s.ownLaunch.spell == spell && s.ownLaunch.count == count {
			s.ownLaunch = observedOwnLaunch{}
		}
	}
}

// startOwnGCDLocked opens the global cooldown window from a server-evidenced
// start or launch. The duration is the spell catalog's GcdMs — the same
// reflected catalog the 3.3.5 client itself uses, because the server sends
// no GCD packet. A launch whose catalog GcdMs is zero or unknown leaves any
// existing deadline untouched: the most recent window that covers the moment
// is the honest one, and a missing value is never invented.
func (s *Service) startOwnGCDLocked(spell uint32) {
	r, ok := s.spellCatalogLocked().Lookup(spell)
	if !ok {
		// An unknown duration cannot supply evidence for zero.
		return
	}
	s.ownGCDObserved = true
	if r.GcdMs > 0 {
		s.ownGCDUntil = s.now().Add(time.Duration(r.GcdMs) * time.Millisecond)
	}
}

// Keep published evidence separate from mutable local readiness estimates.
// Only server login records and actual self launches populate this map.
func (s *Service) noteOwnSpellDeadlineLocked(id uint32, until time.Time) {
	if s.ownSpellDeadlines == nil {
		s.ownSpellDeadlines = make(map[uint32]time.Time)
	}
	if until.After(s.ownSpellDeadlines[id]) {
		s.ownSpellDeadlines[id] = until
	}
}

// ownCastResetLocked clears the body's own cast and global-cooldown facts.
// A changed visit or session carries no evidence across the boundary; the
// server's next cast packet starts the observation again.
func (s *Service) ownCastResetLocked() {
	s.ownCast = observedOwnCast{}
	s.ownLaunch = observedOwnLaunch{}
	s.ownGCDUntil = time.Time{}
	s.ownGCDObserved = false
	s.ownSpellDeadlines = nil
}

// ownCastObservationLocked reports the body's own running cast or channel.
// A tracked server-evidenced cast wins; otherwise a channel confirmed by
// the World's unit-field observation is reported without a remaining time
// (the server reports none there). Remaining time is never negative.
func (s *Service) ownCastObservationLocked(self *worldv1.PlayerState, now time.Time) *actionsv1.EncounterSelfCast {
	if s.ownCast.spell != 0 {
		if remaining := s.ownCast.until.Sub(now); remaining > 0 {
			ms := uint32(remaining.Milliseconds())
			return &actionsv1.EncounterSelfCast{SpellId: s.ownCast.spell, RemainingMs: &ms, TargetGuid: s.ownCast.target}
		}
	}
	if self != nil && self.ChannelSpellKnown && self.ChannelSpellId != 0 {
		view := &actionsv1.EncounterSelfCast{SpellId: self.ChannelSpellId}
		if self.ChannelObjectKnown {
			view.TargetGuid = self.ChannelObjectGuid
		}
		return view
	}
	return nil
}

// ownGCDRemainingLocked reports milliseconds until the body's global
// cooldown ends, and whether the field is known at all. It is absent until
// the first server-evidenced start or launch this session; zero once the
// deadline has passed, which is a real observed zero rather than a guess.
func (s *Service) ownGCDRemainingLocked(now time.Time) (uint32, bool) {
	if !s.ownGCDObserved {
		return 0, false
	}
	if remaining := s.ownGCDUntil.Sub(now); remaining > 0 {
		return uint32(remaining.Milliseconds()), true
	}
	return 0, true
}
