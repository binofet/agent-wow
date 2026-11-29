package buddyworld

import (
	"sort"
	"time"

	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/partystats"
)

func (s *observations) appendPlayerCorpses(r *worldv1.SnapshotResponse, now time.Time) {
	self := s.players[0]
	if !self.present || !self.mapKnown {
		return
	}
	for _, p := range s.corpses {
		owner := uint64(p.fields[corpseOwner]) | uint64(p.fields[corpseOwner+1])<<32
		if owner == 0 || owner>>48 != 0 || !ownReclaimableCorpse(p, owner) || !p.mapKnown || p.mapID != self.mapID {
			continue
		}
		race := uint32(uint8(p.fields[corpseBytes1] >> 8))
		r.PlayerCorpses = append(r.PlayerCorpses, &worldv1.CorpseState{
			Guid: p.guid, OwnerGuid: owner, Present: true, MapKnown: true, MapId: p.mapID, PositionKnown: p.positionKnown,
			X: p.x, Y: p.y, Z: p.z, Orientation: p.orientation, PositionRevision: p.positionRevision,
			FlagsKnown: true, Flags: p.fields[corpseFlags], ObservationAgeMs: age(now, p.observedAt),
			OwnerObservedAliveAfterCreation: p.corpseLivingOwner == owner,
			RaceKnown:                       p.known[corpseBytes1] && race >= 1 && race <= 11 && race != 9, RaceId: race,
		})
	}
	sort.Slice(r.PlayerCorpses, func(i, j int) bool { return r.PlayerCorpses[i].Guid < r.PlayerCorpses[j].Guid })
}

// Build12340 UpdateFields.h + Corpse.h: OWNER6/7, FLAGS6+0x1b,
// DYNAMIC_FLAGS6+0x1c, CORPSE_FLAG_BONES1. Corpse::Create sets actual owner
// GUID and stationary position; only a TYPEID_CORPSE7 CREATE admits a record.
// https://github.com/azerothcore/azerothcore-wotlk/blob/master/src/server/game/Entities/Corpse/Corpse.cpp
const (
	corpseOwner   = 6
	corpseBytes1  = 0x1e // Player::CreateCorpse stores race in byte 1.
	corpseFlags   = 0x21
	corpseDynamic = 0x22
	maxCorpses    = 32
)

func corpseGUID(guid uint64) bool { return guid>>48 == 0xf101 && uint32(guid) != 0 }

func ownReclaimableCorpse(p *observed, self uint64) bool {
	return self != 0 && p != nil && p.present && corpseGUID(p.guid) && p.known[corpseOwner] && p.known[corpseOwner+1] &&
		uint64(p.fields[corpseOwner])|uint64(p.fields[corpseOwner+1])<<32 == self &&
		p.known[corpseFlags] && p.fields[corpseFlags]&1 == 0
}

// Retirement belongs to this observed corpse lifetime. A new death can have
// its own body even while the earlier object is still visible in the instance.
func (s *observations) retireCorpsesOfLivingPlayer(owner uint64) bool {
	if owner == 0 || owner == s.players[0].guid {
		return false
	}
	changed := false
	for id, corpse := range s.corpses {
		if corpse.corpseLivingOwner != owner && ownReclaimableCorpse(corpse, owner) {
			updated := *corpse
			updated.corpseLivingOwner = owner
			s.corpses[id] = &updated
			changed = true
		}
	}
	return changed
}

func (s *observations) observePartyCorpseLife(p *modv1.WorldPacket) bool {
	if len(s.corpses) == 0 || (p.Opcode != opcode.SMSGPartyMemberStats && p.Opcode != opcode.SMSGPartyMemberStatsFull) ||
		!scopeMatchesSelf(p.TransportScope, s.players[0], s.visitRevision) {
		return false
	}
	m, complete := partystats.Decode(p.Opcode, p.Payload)
	return complete && m.LivingStatus() && s.retireCorpsesOfLivingPlayer(m.GUID)
}

func (s *observations) putCorpse(p *observed) {
	if s.corpses == nil {
		s.corpses = make(map[uint64]*observed)
	}
	if s.corpses[p.guid] == nil && len(s.corpses) >= maxCorpses {
		var oldest *observed
		for _, v := range s.corpses {
			if ownReclaimableCorpse(v, s.players[0].guid) {
				continue
			}
			if oldest == nil || v.observedAt.Before(oldest.observedAt) || v.observedAt.Equal(oldest.observedAt) && v.guid < oldest.guid {
				oldest = v
			}
		}
		if oldest == nil {
			return
		}
		delete(s.corpses, oldest.guid)
	}
	s.corpses[p.guid] = p
	s.edited[p.guid] = true
}

func (s *observations) ownCorpseSnapshot(now time.Time) *worldv1.CorpseState {
	self := s.players[0]
	if !self.isSelf || !self.present || !self.mapKnown {
		return nil
	}
	var found *observed
	for _, p := range s.corpses {
		if !ownReclaimableCorpse(p, self.guid) || !p.mapKnown || p.mapID != self.mapID {
			continue
		}
		// Old bones are excluded using actual flags; two remaining own bodies
		// are ambiguous, and cannot authorize an arbitrary reclaim GUID.
		if found != nil {
			return nil
		}
		found = p
	}
	if found == nil {
		return nil
	}
	p := found
	return &worldv1.CorpseState{Guid: p.guid, OwnerGuid: self.guid, Present: p.present, MapKnown: p.mapKnown, MapId: p.mapID,
		PositionKnown: p.positionKnown, X: p.x, Y: p.y, Z: p.z, Orientation: p.orientation, PositionRevision: p.positionRevision,
		PositionAgeMs: age(now, p.positionAt), ObservationAgeMs: age(now, p.observedAt), FlagsKnown: p.known[corpseFlags], Flags: p.fields[corpseFlags], DynamicFlagsKnown: p.known[corpseDynamic], DynamicFlags: p.fields[corpseDynamic]}
}
