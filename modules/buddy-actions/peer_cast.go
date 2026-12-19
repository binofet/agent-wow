package buddyactions

import (
	"encoding/binary"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// Server evidence only. A missing bar is unknown. Never infer a cast from
// someone's selected target, an outgoing command, or its transport result.
func (s *Service) observePeerCastLocked(op uint32, p []byte) {
	if !s.encounterVisit.bound || s.selfGUID == 0 {
		return
	}
	var guid uint64
	var count byte
	var spell uint32
	switch op {
	case opcode.SMSGSpellStart, opcode.SMSGSpellGo:
		var off int
		var err error
		guid, count, spell, off, err = castEvent(p)
		if err != nil || guid == 0 || guid>>48 != 0 || guid == s.selfGUID || spell == 0 {
			return
		}
		target, ok := ownCastTarget(p[off+8:], binary.LittleEndian.Uint32(p[off:]), op == opcode.SMSGSpellGo)
		if !ok {
			return
		}
		if op == opcode.SMSGSpellStart {
			ms := binary.LittleEndian.Uint32(p[off+4:])
			if ms == 0 || ms > maxOwnCastMs {
				return
			}
			if s.peerCasts == nil {
				s.peerCasts = make(map[uint64]observedOwnCast)
			}
			if _, exists := s.peerCasts[guid]; !exists && len(s.peerCasts) >= 256 {
				return
			}
			s.peerCasts[guid] = observedOwnCast{spell: spell, count: count, target: target, until: s.now().Add(time.Duration(ms) * time.Millisecond)}
			return
		}
	case opcode.SMSGSpellFailure, opcode.SMSGSpellFailedOther:
		caster, n, err := readGUID(p)
		if err != nil || len(p) != n+6 || p[n+5] == spellFailedCastInProgress {
			return
		}
		guid, count, spell = caster, p[n], binary.LittleEndian.Uint32(p[n+1:])
	case opcode.SMSGSpellDelayed:
		// The packet has no count or spell. Stop projecting an uncertain deadline.
		if caster, n, err := readGUID(p); err == nil && len(p) == n+4 {
			delete(s.peerCasts, caster)
		}
		return
	default:
		return
	}
	if c, ok := s.peerCasts[guid]; ok && c.count == count && c.spell == spell {
		delete(s.peerCasts, guid)
	}
}

func (s *Service) projectPeerCastsLocked(w *worldv1.SnapshotResponse, out *actionsv1.EncounterObservationResponse) {
	if !s.matchesCurrentEncounterVisitLocked(w) {
		s.peerCasts = nil
		return
	}
	if len(s.peerCasts) == 0 {
		return
	}
	now := s.now()
	for guid, c := range s.peerCasts {
		key := encounterGUID(guid)
		p := out.Players[key]
		if p == nil {
			p = out.HostilePlayers[key]
		}
		if guid == s.selfGUID || !p.GetPresent() || !p.GetMapKnown() || p.MapId == nil || p.GetMapId() != s.encounterVisit.mapID || !p.GetAliveKnown() || !p.GetAlive() || !now.Before(c.until) {
			delete(s.peerCasts, guid)
			continue
		}
		ms := uint32(c.until.Sub(now).Milliseconds())
		p.Casting = &actionsv1.EncounterSelfCast{SpellId: c.spell, RemainingMs: &ms, TargetGuid: c.target}
	}
}
