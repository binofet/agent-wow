package buddyworld

import (
	"cmp"
	"slices"
	"time"

	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/partystats"
)

const maxPartyMembers = 40

// partyMemberLocation keeps the latest status parts received about one other
// member. A delta packet carries only the parts that changed.
type partyMemberLocation struct {
	zone                         uint16
	x, y                         int16
	living                       bool
	zoneAt, positionAt, statusAt time.Time
}

// observePartyMembers records another member's status parts. Leaving the
// group forgets every member.
func (s *Service) observePartyMembers(p *modv1.WorldPacket, now time.Time) {
	if !scopeMatchesSelf(p.TransportScope, s.state.players[0], s.state.visitRevision) {
		return
	}
	if p.Opcode == opcode.SMSGGroupDestroyed || p.Opcode == opcode.SMSGGroupUninvite {
		s.partyMembers = nil
		return
	}
	m, complete := partystats.Decode(p.Opcode, p.Payload)
	if !complete || m.GUID == s.state.players[0].guid {
		return
	}
	if s.partyMembers == nil {
		s.partyMembers = make(map[uint64]partyMemberLocation)
	}
	row, seen := s.partyMembers[m.GUID]
	if !seen && len(s.partyMembers) >= maxPartyMembers {
		return
	}
	if m.HasZone() {
		row.zone, row.zoneAt = m.Zone, now
	}
	if m.HasPosition() {
		row.x, row.y, row.positionAt = m.X, m.Y, now
	}
	if m.Flags&1 != 0 {
		row.living, row.statusAt = m.LivingStatus(), now
	}
	s.partyMembers[m.GUID] = row
}

func (s *Service) partyMembersSnapshot(now time.Time) []*worldv1.PartyMemberLocation {
	age := func(at time.Time) uint64 {
		if d := now.Sub(at); d > 0 {
			return uint64(d.Milliseconds())
		}
		return 0
	}
	var out []*worldv1.PartyMemberLocation
	for guid, row := range s.partyMembers {
		v := &worldv1.PartyMemberLocation{Guid: guid}
		if !row.zoneAt.IsZero() {
			v.ZoneKnown, v.ZoneId, v.ZoneAgeMs = true, uint32(row.zone), age(row.zoneAt)
		}
		if !row.positionAt.IsZero() {
			v.PositionKnown, v.X, v.Y, v.PositionAgeMs = true, int32(row.x), int32(row.y), age(row.positionAt)
		}
		if !row.statusAt.IsZero() {
			v.StatusKnown, v.Living, v.StatusAgeMs = true, row.living, age(row.statusAt)
		}
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b *worldv1.PartyMemberLocation) int { return cmp.Compare(a.Guid, b.Guid) })
	return out
}
