package buddyworld

import (
	"context"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Build12340: UNIT_END0x94 + PLAYER_FIELD_KEYRING_SLOT_1 offset0x15c.
// Only the receiving player's private keyring is retained, never another body.
const playerKeyringFirst = 0x1f0

type keyringView struct {
	baseline, known bool
	slots           [32]inventoryItemView
}

func (s *observations) keyringView() keyringView {
	p := s.players[0]
	r := keyringView{}
	if !p.isSelf || !p.present || !p.keyringKnown {
		return r
	}
	r.baseline, r.known = true, true
	seen := map[uint64]bool{}
	for n, g := range p.keyring {
		r.slots[n] = s.carriedItem(g)
		if g != 0 && (!itemGUID(g) || seen[g] || !r.slots[n].metadata) {
			r.known = false
		}
		if g != 0 {
			seen[g] = true
		}
	}
	// A GUID cannot authenticate two simultaneously observed carried locations.
	for _, g := range p.backpack {
		if g != 0 && seen[g] {
			r.known = false
		}
	}
	for _, b := range s.inventoryView().bags {
		for _, v := range b.slots {
			if v.guid != 0 && seen[v.guid] {
				r.known = false
			}
		}
	}
	return r
}
func (s *Service) Read(ctx context.Context, q *worldv1.OwnKeyringRequest) (*worldv1.OwnKeyringResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.state.players[0]
	if q.GetSelfGuid() == 0 || q.SelfGuid != p.guid || q.VisitRevision == 0 || q.VisitRevision != s.state.visitRevision || !p.present || !p.isSelf || !p.mapKnown {
		return nil, status.Error(codes.FailedPrecondition, "current observed own body and visit required")
	}
	v := s.state.keyringView()
	r := &worldv1.OwnKeyringResponse{SelfGuid: p.guid, VisitRevision: s.state.visitRevision, InventoryRevision: s.state.inventoryRevision, Known: v.known, WorldPacketCount: s.observed + s.ignored + s.malformed}
	if v.baseline {
		for n, i := range v.slots {
			r.Slots = append(r.Slots, &worldv1.BackpackSlot{Bag: 255, Slot: uint32(n), ItemGuid: i.guid, Entry: i.entry, StackCount: i.count, MetadataKnown: i.metadata})
		}
	}
	return r, nil
}
