package world

import (
	"context"
	"encoding/binary"

	"github.com/agent-wow/agent-wow/pkg/creaturequery"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
)

const maxPendingCreatureQueries = 256

// Reservation and reply handling run on the same socket owner. An unanswered
// or ambiguous write remains reserved even when the Lua source is replaced.
func (t *transportScopeState) reserveCreatureQuery(ctx context.Context, body []byte, requested *modv1.TransportScope) error {
	if len(body) != 12 || t.exhausted || !sameTransferVisit(t.scope, requested) {
		return modcb.PacketNotDispatchedError("creature template query body or visit changed")
	}
	entry, guid := binary.LittleEndian.Uint32(body), binary.LittleEndian.Uint64(body[4:])
	if entry == 0 || entry != creaturequery.EntryForGUID(guid) || !modsession.CreatureTemplateSourceCurrent(ctx, guid) {
		return modcb.PacketNotDispatchedError("creature template observation changed")
	}
	if _, pending := t.creatureQueries[entry]; pending {
		return modcb.PacketNotDispatchedError("this creature template already has an outstanding query")
	}
	if len(t.creatureQueries) >= maxPendingCreatureQueries {
		return modcb.PacketNotDispatchedError("outstanding creature template queries reached capacity")
	}
	return nil
}

// Also observe ordinary Sap, gathering and opted-in spectator queries so a
// newly selected Lua read can await their reply without sending a duplicate.
func (t *transportScopeState) enteringCreatureQuery(body []byte) {
	if !t.scope.GetVisitBound() || len(body) != 12 || len(t.creatureQueries) >= maxPendingCreatureQueries {
		return
	}
	entry := binary.LittleEndian.Uint32(body)
	if entry == 0 || entry != creaturequery.EntryForGUID(binary.LittleEndian.Uint64(body[4:])) {
		return
	}
	if t.creatureQueries == nil {
		t.creatureQueries = make(map[uint32]struct{})
	}
	t.creatureQueries[entry] = struct{}{}
}

func (t *transportScopeState) observeCreatureQueryReply(body []byte) {
	if len(body) < 4 {
		return
	}
	raw := binary.LittleEndian.Uint32(body)
	entry := raw & 0x7fffffff
	if _, pending := t.creatureQueries[entry]; !pending {
		return
	}
	if raw != entry {
		if len(body) != 4 {
			return
		}
	} else if _, err := creaturequery.Decode(body); err != nil {
		return
	}
	// The realm supplies an entry, not a GUID or a request ID. The existing
	// Actions cache independently publishes a type only for a complete reply.
	delete(t.creatureQueries, entry)
}
