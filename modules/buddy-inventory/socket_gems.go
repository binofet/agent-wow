package buddyinventory

import (
	"context"
	"encoding/binary"

	inventoryv1 "github.com/agent-wow/agent-wow/modules/buddy-inventory/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/gamecatalog"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func socketIDs(d *worldv1.ItemEnhancementState) ([12]uint32, bool) {
	var ids [12]uint32
	if d == nil || d.IdKnownMask != 4095 {
		return ids, false
	}
	seen := map[uint32]bool{}
	for _, e := range d.Enchantments {
		if e == nil || e.Slot >= 12 || seen[e.Slot] {
			return ids, false
		}
		seen[e.Slot] = true
		ids[e.Slot] = e.Id
	}
	return ids, true
}

func (s *Service) SocketGems(ctx context.Context, q *inventoryv1.SocketGemsRequest) (*inventoryv1.State, error) {
	if q.GetSelfGuid() != s.selfGUID || q.GetVisitRevision() == 0 || q.ExpectedInventoryRevision == 0 || q.ExpectedEquipmentRevision == 0 ||
		q.EquipmentSlot >= 19 || !itemGUID(q.EquippedItemGuid) || q.EquippedEntry == 0 || len(q.ExpectedSocketEnchantmentIds) != 3 || len(q.Gems) < 1 || len(q.Gems) > 3 {
		return nil, status.Error(codes.InvalidArgument, "exact body, visit, equipped target, revisions and three previous socket IDs required")
	}
	e := &inventoryv1.GemSocketApplication{VisitRevision: q.VisitRevision, EquippedItemGuid: q.EquippedItemGuid, EquippedEntry: q.EquippedEntry,
		PreviousSocketEnchantmentIds: append([]uint32(nil), q.ExpectedSocketEnchantmentIds...)}
	slots, guids := map[uint32]bool{}, map[uint64]bool{}
	for _, g := range q.Gems {
		if g == nil || g.SocketIndex > 2 || slots[g.SocketIndex] || g.Source == nil || !itemGUID(g.Source.ItemGuid) ||
			g.Source.ItemGuid == q.EquippedItemGuid || guids[g.Source.ItemGuid] || g.Source.Entry == 0 || g.Source.StackCount != 1 {
			return nil, status.Error(codes.InvalidArgument, "distinct socket indices and exact carried singleton gems required")
		}
		slots[g.SocketIndex], guids[g.Source.ItemGuid] = true, true
		e.Gems = append(e.Gems, &inventoryv1.GemSocketEffect{SocketIndex: g.SocketIndex, Source: proto.Clone(g.Source).(*inventoryv1.ItemRef)})
	}
	return s.submit(ctx, "socket_gems", q.RequestId, q.SessionId, q.ExpectedRevision, q.ExpectedInventoryRevision, q,
		&inventoryv1.Operation{Source: proto.Clone(e.Gems[0].Source).(*inventoryv1.ItemRef), EquipmentSlot: q.EquipmentSlot,
			BaselineEquipmentRevision: q.ExpectedEquipmentRevision, Socketing: e})
}

// World and the physical socket maintain independent visit counters. Match
// World's outer authority to World, and bind the inner tuple to itself.
func socketWorldScope(w *worldv1.SnapshotResponse, self uint64) (*modv1.TransportScope, bool) {
	a := w.GetSelfMotionAuthority()
	scope := a.GetTransportScope()
	if w.GetVisitRevision() == 0 || a.GetSelfGuid() != self || a.GetVisitRevision() != w.VisitRevision ||
		scope.GetConnectionId() == "" || scope.GetSelfGuid() != self || !scope.GetVisitBound() || scope.GetVisitRevision() == 0 || scope.GetMapId() != w.GetSelf().GetMapId() {
		return nil, false
	}
	return scope, true
}
func sameSocketScope(a, b *modv1.TransportScope) bool {
	return a != nil && b != nil && a.ConnectionId == b.ConnectionId && a.SelfGuid == b.SelfGuid && a.VisitBound && b.VisitBound &&
		a.VisitRevision != 0 && a.VisitRevision == b.VisitRevision && a.MapId == b.MapId
}
func sameSocketWorldScope(op *operation, w *worldv1.SnapshotResponse, self uint64) bool {
	scope, known := socketWorldScope(w, self)
	return known && sameSocketScope(op.socketScope, scope)
}

func (s *Service) socketGateLocked(op *operation) string {
	r, w := op.receipt, s.view.w
	e := r.Socketing
	if op.socketVisitRetired || w.VisitRevision != e.VisitRevision || w.SelfEquipmentRevision != r.BaselineEquipmentRevision ||
		s.actions.GetSessionId() != s.state.SessionId || s.actions.GetSelfGuid() != s.selfGUID {
		return "socket_body_visit_or_equipment_changed"
	}
	if reason := s.unsettledSpellLocked(); reason != "" {
		return reason
	}
	if last := s.lastConsumable; last != nil && last.view.TransportAttempted && !last.view.ServerRejected && !last.view.InventoryConfirmed {
		return "prior_consumable_outcome_unconfirmed"
	}
	scope, scopeKnown := socketWorldScope(w, s.selfGUID)
	if !scopeKnown {
		return "socket_current_transport_scope_required"
	}
	if op.socketScope != nil && !sameSocketScope(op.socketScope, scope) {
		return "socket_physical_scope_changed"
	}
	if op.socketScope == nil {
		op.socketScope = proto.Clone(scope).(*modv1.TransportScope)
	}
	equipment, known := equipmentView(s.view)
	if !known {
		return "complete_own_equipment_baseline_required"
	}
	target := equipment[r.EquipmentSlot]
	if !target.GetMetadataKnown() || target.ItemGuid != e.EquippedItemGuid || target.Entry != e.EquippedEntry || target.StackCount != 1 {
		return "exact_socket_target_changed"
	}
	ids, known := socketIDs(target.EnhancementDetails)
	if !known {
		return "complete_equipped_enchantment_baseline_required"
	}
	for i := 0; i < 3; i++ {
		if ids[i+2] != e.PreviousSocketEnchantmentIds[i] {
			return "previous_socket_enchantment_changed"
		}
	}
	gear := s.metadata[target.Entry]
	if !gear.known || (gear.class != 2 && gear.class != 4) {
		return "socket_target_template_pending"
	}
	for _, g := range e.Gems {
		source, ok := s.view.source(g.Source)
		if !ok || source.StackCount != 1 || !s.ordinaryBagLocked(source.Bag) {
			return "exact_singleton_gem_changed"
		}
		m := s.metadata[source.Entry]
		reference, known := gamecatalog.LookupSocketGem(source.Entry, m.gemProperties)
		if !m.known || m.class != 3 || m.stackable != 1 || m.maxCount != 0 || m.itemLimitCategory != 0 || m.flags&0x80000 != 0 || !known {
			return "ordinary_observed_gem_template_required"
		}
		color := gear.socketColors[g.SocketIndex]
		if color == 0 || color&^uint32(14) != 0 {
			return "ordinary_template_socket_required"
		}
		if reference.RequiredLevel > w.Self.Level || reference.RequiredSkill != 0 {
			return "gem_enchantment_requirement_unverified"
		}
		if reason := gearUsability(w, m, 0); reason != "" {
			return reason
		}
		if ids[g.SocketIndex+2] == reference.EnchantmentID {
			return "gem_enchantment_already_present"
		}
		if g.EnchantmentId != 0 && g.EnchantmentId != reference.EnchantmentID {
			return "gem_reference_changed"
		}
		g.EnchantmentId = reference.EnchantmentID
	}
	return ""
}

// ItemPackets.cpp b8c2e189: full target GUID followed by three full gem GUIDs.
// Zero means keep that socket. No selection, cast, item-use or packed GUID.
func socketPacket(e *inventoryv1.GemSocketApplication) []byte {
	p := make([]byte, 32)
	binary.LittleEndian.PutUint64(p, e.EquippedItemGuid)
	for _, g := range e.Gems {
		binary.LittleEndian.PutUint64(p[8+8*g.SocketIndex:], g.Source.ItemGuid)
	}
	return p
}

func expectedSocketAfter(before view, r *inventoryv1.Operation) (view, error) {
	w := proto.Clone(before.w).(*worldv1.SnapshotResponse)
	v, err := validateWorld(w, w.GetSelf().GetGuid())
	if err != nil {
		return v, err
	}
	for _, g := range r.Socketing.Gems {
		source, ok := v.source(g.Source)
		if !ok || source.StackCount != 1 {
			return v, fail("socket_baseline_source_changed")
		}
		*source = worldv1.BackpackSlot{Bag: source.Bag, Slot: source.Slot}
	}
	return v, nil
}

func (s *Service) socketEvidenceLocked(op *operation, v view) {
	r, e := op.receipt, op.receipt.Socketing
	if !op.socketSendReturned || op.socketNotDispatched || op.socketVisitRetired || v.w.VisitRevision != e.VisitRevision ||
		!sameSocketWorldScope(op, v.w, s.selfGUID) || v.w.SelfEquipmentRevision <= r.BaselineEquipmentRevision || v.w.InventoryRevision <= r.BaselineInventoryRevision || !exactEquipmentVector(op.baseline, v) {
		return
	}
	equipment, _ := equipmentView(v)
	before, _ := equipmentView(op.baseline)
	ids, known := socketIDs(equipment[r.EquipmentSlot].EnhancementDetails)
	old, wasKnown := socketIDs(before[r.EquipmentSlot].EnhancementDetails)
	if !known || !wasKnown {
		return
	}
	expected := old
	for _, g := range e.Gems {
		expected[g.SocketIndex+2] = g.EnchantmentId
	}
	// Native socket bonus may toggle; it is not proof that the selected gems fit
	// their colors. Every other permanent/temporary/random/prismatic ID stays exact.
	for i, id := range ids {
		if i != 5 && id != expected[i] {
			return
		}
	}
	bonus := s.metadata[e.EquippedEntry].socketBonus
	if ids[5] != old[5] && ids[5] != 0 && ids[5] != bonus {
		return
	}
	r.InventoryConfirmed = exactVector(op.expected, v)
	if !r.InventoryConfirmed {
		return
	}
	e.EffectConfirmed, r.EquipmentConfirmed = true, true
	r.Status, r.Reason = "CONFIRMED", "newer_exact_socket_enchantments_and_gem_removals_observed"
}

func (s *Service) observeSocketBoundaryLocked(code uint32) {
	switch code {
	case opcode.SMSGTransferPending, opcode.SMSGNewWorld, opcode.SMSGLoginVerifyWorld:
		if op := s.last; op != nil && op.receipt.Socketing != nil && (op.receipt.Status == "REQUESTED" || op.receipt.Status == "OUTCOME_UNCONFIRMED") {
			op.socketVisitRetired = true
			op.cancel()
		}
	}
}

func (s *Service) observeSocketErrorLocked(op *operation, p *modv1.WorldPacket) {
	if p.Opcode != opcode.SMSGInventoryChangeFailure || op.socketVisitRetired || op.socketNotDispatched ||
		s.view.w.VisitRevision != op.receipt.Socketing.VisitRevision || !sameSocketWorldScope(op, s.view.w, s.selfGUID) || !sameSocketScope(op.socketScope, p.TransportScope) {
		return
	}
	f, err := parseInventoryChangeFailure(p.Payload)
	if err != nil {
		s.state.MalformedPackets++
		return
	}
	if f.code == 0 {
		return
	}
	matched := f.itemGUID1 == op.receipt.Socketing.EquippedItemGuid || f.itemGUID2 == op.receipt.Socketing.EquippedItemGuid
	for _, g := range op.receipt.Socketing.Gems {
		matched = matched || f.itemGUID1 == g.Source.ItemGuid || f.itemGUID2 == g.Source.ItemGuid
	}
	if matched {
		// This packet has no request/cast count. Keep its negative evidence without
		// pretending it proves this write did not enter, or making it replayable.
		op.receipt.ServerErrorObserved, op.receipt.ServerError = true, uint32(f.code)
		op.receipt.Reason = "matching_socket_inventory_error_without_complete_effect_evidence"
		s.state.Revision++
	}
}
