package buddyquestitems

import (
	"context"
	"encoding/binary"
	"errors"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	qv1 "github.com/agent-wow/agent-wow/modules/buddy-quest-items/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

type objectItemAttempt struct {
	consumesItem  bool
	receipt       *qv1.ItemOnObjectReceipt
	epoch         uint64
	templateReady chan struct{}
	scope         *modv1.TransportScope
}

func (op *objectItemAttempt) result() *qv1.ItemOnObjectReceipt {
	return proto.Clone(op.receipt).(*qv1.ItemOnObjectReceipt)
}

func (s *Service) objectBusyLocked() bool {
	op := s.objectLast
	if op == nil || op.epoch != s.objectEpoch {
		return false
	}
	r := op.receipt
	return r.Phase != "not_dispatched" && r.ServerFailureCode == nil &&
		(!r.OwnCastGoObserved || r.GlyphSocket != nil && !r.RequestedGlyphObserved)
}

func validCarriedItem(q *qv1.UseItemOnObjectRequest) bool {
	if q.GetSource().GetEntry() == 0 || q.Source.Count == 0 || q.SelfGuid == 0 || q.SelfGuid>>48 != 0 ||
		q.SpellId == 0 || q.VisitRevision == 0 || q.ExpectedInventoryRevision == 0 || !requestPattern.MatchString(q.RequestId) {
		return false
	}
	_, err := useItemHeader(q.Source.Bag, q.Source.Slot, q.Source.ItemGuid, 0, q.SpellId, 0)
	return err == nil
}

// World provides both sides of the binding in one observation. The GUID, slot
// and stack are supplied by the caller; a different copy is never substituted.
func (s *Service) observeCarriedItem(ctx context.Context, q *qv1.UseItemOnObjectRequest, glyph *qv1.GlyphSocket) (*worldv1.SnapshotResponse, error) {
	a := &actionsv1.State{}
	if err := s.invoke(ctx, "buddy-actions", "status", &emptypb.Empty{}, a); err != nil {
		return nil, err
	}
	if a.SessionId != q.SessionId || a.SelfGuid != q.SelfGuid || a.MotionUnconfirmed || a.CastPending || a.InteractionOwner != "" && !(q.GetSource().GetBag() == 255 && a.InteractionOwner == "exploration") {
		return nil, errors.New("current body has an unresolved or competing interaction")
	}
	w := &worldv1.SnapshotResponse{}
	if err := s.invoke(ctx, "buddy-world", "snapshot", &worldv1.SnapshotRequest{GameObjectEntry: q.ObjectEntry}, w); err != nil {
		return nil, err
	}
	me := w.GetSelf()
	if me.GetGuid() != q.SelfGuid || !me.GetPresent() || !me.GetMapKnown() || !me.GetAliveKnown() || !me.GetAlive() ||
		w.VisitRevision != q.VisitRevision || w.InventoryRevision != q.ExpectedInventoryRevision || me.GetChannelSpellId() != 0 || me.GetChannelObjectGuid() != 0 {
		return nil, errors.New("own body, visit or inventory changed")
	}
	authority := w.GetSelfMotionAuthority()
	scope := authority.GetTransportScope()
	if authority.GetSelfGuid() != q.SelfGuid || authority.GetVisitRevision() != q.VisitRevision ||
		scope.GetSelfGuid() != q.SelfGuid || scope.GetConnectionId() == "" || !scope.GetVisitBound() || scope.GetVisitRevision() == 0 || scope.GetMapId() != me.MapId {
		return nil, errors.New("observed body lacks its current physical visit")
	}
	var bag view
	if err := bag.readCarriedItems(w); err != nil {
		return nil, err
	}
	if q.Source.Bag == 255 {
		keys := &worldv1.OwnKeyringResponse{}
		if err := s.invoke(ctx, "buddy-world", "own_keyring", &worldv1.OwnKeyringRequest{SelfGuid: q.SelfGuid, VisitRevision: q.VisitRevision}, keys); err != nil {
			return nil, err
		}
		if !keys.Known || keys.SelfGuid != q.SelfGuid || keys.VisitRevision != q.VisitRevision || keys.InventoryRevision != w.InventoryRevision || keys.WorldPacketCount != w.ObservedPackets+w.IgnoredPackets+w.MalformedPackets || len(keys.Slots) != 32 {
			return nil, errors.New("complete current own keyring required")
		}
		for n, i := range keys.Slots {
			if i == nil || i.Bag != 255 || i.Slot != uint32(n) {
				return nil, errors.New("invalid keyring slot observation")
			}
			if i.ItemGuid == q.Source.ItemGuid && i.MetadataKnown {
				bag.items[i.ItemGuid] = &qv1.ItemBinding{Bag: 255, Slot: i.Slot, ItemGuid: i.ItemGuid, Entry: i.Entry, Count: i.StackCount}
			}
		}
	}
	if !proto.Equal(bag.items[q.Source.ItemGuid], q.Source) {
		return nil, errors.New("selected carried item, slot or stack changed")
	}
	if glyph != nil {
		rev, value, err := s.readGlyphSlot(ctx, q, glyph)
		if err != nil {
			return nil, err
		}
		if rev != glyph.ExpectedTalentRevision || value != glyph.GetExpectedPreviousGlyph() {
			return nil, errors.New("active talent revision or selected glyph socket changed")
		}
		return w, nil
	}
	var found bool
	for _, g := range w.RequestedGameObjects {
		if g.GetGuid() != q.ObjectGuid {
			continue
		}
		if found || g.Entry != q.ObjectEntry || !g.Present || !g.MapKnown || g.MapId != me.MapId ||
			!g.PositionKnown || g.PositionRevision != q.ExpectedObjectPositionRevision || !finite(g.X) || !finite(g.Y) || !finite(g.Z) {
			return nil, errors.New("selected object observation changed")
		}
		found = true
	}
	if !found {
		return nil, errors.New("selected object is no longer visible")
	}
	if q.Source.Bag == 255 {
		for _, g := range w.RequestedGameObjects {
			if g.Guid == q.ObjectGuid && (!g.TypeKnown || g.GameObjectType != 0 || !g.StateKnown || g.State != 1 || !g.FlagsKnown || g.Flags&(1|0x10) != 0) {
				return nil, errors.New("selected keyring use requires an observed ready door")
			}
		}
	}
	return w, nil
}

func (s *Service) itemNotDispatched(op *objectItemAttempt, reason string) (*qv1.ItemOnObjectReceipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	op.receipt.Phase, op.receipt.Reason = "not_dispatched", reason
	return op.result(), nil
}

// A cold normal item-template query is read-only. Recheck the actual item,
// object and current visit after its reply and before admitting the use.
func (s *Service) UseItemOnObject(ctx context.Context, q *qv1.UseItemOnObjectRequest) (*qv1.ItemOnObjectReceipt, error) {
	if !validCarriedItem(q) || q.ExpectedObjectPositionRevision == 0 || q.ObjectEntry == 0 ||
		uint32(q.ObjectGuid>>24&0xffffff) != q.ObjectEntry || q.ObjectGuid>>48 != 0xf110 || q.ObjectGuid&0xffffff == 0 {
		return nil, status.Error(codes.InvalidArgument, "exact body, visit, item, object, spell, revisions and request ID required")
	}
	if q.Source.Bag == 255 && (q.InteractionToken == "" || len(q.InteractionToken) > 128) {
		return nil, status.Error(codes.InvalidArgument, "keyring use requires its owned idle interaction token")
	}
	return s.useCarriedItem(ctx, q, nil)
}

func (s *Service) useCarriedItem(ctx context.Context, q *qv1.UseItemOnObjectRequest, glyph *qv1.GlyphSocket) (*qv1.ItemOnObjectReceipt, error) {
	q = proto.Clone(q).(*qv1.UseItemOnObjectRequest)
	s.mu.Lock()
	if q.SessionId != s.state.SessionId || q.SelfGuid != s.self {
		s.mu.Unlock()
		return nil, status.Error(codes.FailedPrecondition, "current session and body required")
	}
	if prior := s.objectUses[q.RequestId]; prior != nil {
		if !proto.Equal(prior.receipt.Request, q) || !proto.Equal(prior.receipt.GlyphSocket, glyph) {
			s.mu.Unlock()
			return nil, status.Error(codes.AlreadyExists, "request ID already bound to a different item use")
		}
		r := prior.result()
		s.mu.Unlock()
		return r, nil
	}
	if s.closed || s.objectTransfer || s.active != nil || s.objectBusyLocked() {
		s.mu.Unlock()
		return nil, status.Error(codes.FailedPrecondition, "another item operation or world transfer is outstanding")
	}
	for _, prior := range s.objectUses {
		r := prior.receipt
		if glyph != nil && r.GlyphSocket != nil && glyph.GetSpecIndex() == r.GlyphSocket.GetSpecIndex() &&
			glyph.GetSlotIndex() == r.GlyphSocket.GetSlotIndex() && r.TransportAttempted && !r.RequestedGlyphObserved &&
			r.ServerFailureCode == nil && r.Phase != "not_dispatched" {
			s.mu.Unlock()
			return nil, status.Error(codes.FailedPrecondition, "previous use of the selected glyph socket remains unconfirmed")
		}
		if r.Request.Source.ItemGuid == q.Source.ItemGuid && r.TransportAttempted && (!r.OwnCastGoObserved || prior.consumesItem && !r.InventoryConsumedObserved) && r.ServerFailureCode == nil && r.Phase != "not_dispatched" {
			s.mu.Unlock()
			return nil, status.Error(codes.FailedPrecondition, "previous use of the selected item remains unconfirmed")
		}
	}
	if len(s.objectUses) >= 256 {
		s.mu.Unlock()
		return nil, status.Error(codes.ResourceExhausted, "item-use request history full")
	}
	if s.objectUses == nil {
		s.objectUses = make(map[string]*objectItemAttempt)
	}
	op := &objectItemAttempt{receipt: &qv1.ItemOnObjectReceipt{Request: q, GlyphSocket: glyph, Phase: "reserved"}, epoch: s.objectEpoch}
	s.objectUses[q.RequestId], s.objectLast = op, op
	uses, known := s.itemTemplateCache[q.Source.Entry]
	s.mu.Unlock()

	call, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	if !known {
		if _, err := s.observeCarriedItem(call, q, glyph); err != nil {
			return s.itemNotDispatched(op, err.Error())
		}
		s.mu.Lock()
		uses, known = s.itemTemplateCache[q.Source.Entry]
		var ready chan struct{}
		if !known {
			ready = make(chan struct{})
			op.templateReady = ready
		}
		s.mu.Unlock()
		if ready != nil {
			if err := s.send(call, opcode.CMSGItemQuerySingle, u32(q.Source.Entry)); err != nil {
				return s.itemNotDispatched(op, "item template query unavailable")
			}
			select {
			case <-ready:
			case <-call.Done():
				return s.itemNotDispatched(op, "item template response unavailable")
			}
			s.mu.Lock()
			uses = s.itemTemplateCache[q.Source.Entry]
			s.mu.Unlock()
		}
	}
	allowed, consumesItem := false, false
	for _, use := range uses {
		if use.id == q.SpellId {
			allowed, consumesItem = true, use.charges == -1
			break
		}
	}
	if !allowed {
		return s.itemNotDispatched(op, "selected spell is not an on-use spell on the observed item template")
	}
	w, err := s.observeCarriedItem(call, q, glyph)
	if err != nil {
		return s.itemNotDispatched(op, err.Error())
	}

	s.mu.Lock()
	if s.closed || s.objectEpoch != op.epoch || s.objectTransfer || call.Err() != nil {
		s.mu.Unlock()
		return s.itemNotDispatched(op, "visit or session changed before use")
	}
	s.castCount++
	current := w.GetSelfMotionAuthority().GetTransportScope()
	op.scope = &modv1.TransportScope{ConnectionId: current.ConnectionId, SelfGuid: current.SelfGuid, VisitBound: true, VisitRevision: current.VisitRevision, MapId: current.MapId}
	op.consumesItem = consumesItem
	op.receipt.CastCount = uint32(s.castCount)
	var body []byte
	if glyph != nil {
		body, _ = useItemHeader(q.Source.Bag, q.Source.Slot, q.Source.ItemGuid, s.castCount, q.SpellId, glyphTargetMask)
		binary.LittleEndian.PutUint32(body[15:], glyph.GetSlotIndex())
	} else {
		body, _ = useItemOnObject(q.Source.Bag, q.Source.Slot, q.Source.ItemGuid, s.castCount, q.SpellId, q.ObjectGuid)
	}
	op.receipt.TransportAttempted = true
	op.receipt.Phase = "outcome_unconfirmed"
	s.mu.Unlock()

	var guarded *actionsv1.GameObjectItemGuardResponse
	if q.Source.Bag == 255 {
		guarded = &actionsv1.GameObjectItemGuardResponse{}
		err = s.invoke(call, "buddy-actions", modcb.OwnedKeyGuardMethod, &actionsv1.GameObjectItemGuardRequest{Ground: &actionsv1.GameObjectGroundRequest{SessionId: q.SessionId, SelfGuid: q.SelfGuid, VisitId: q.VisitRevision, Token: q.InteractionToken, ObjectGuid: q.ObjectGuid, ObjectEntry: q.ObjectEntry, ExpectedPositionRevision: q.ExpectedObjectPositionRevision}, ExpectedWorldPacketCount: w.ObservedPackets + w.IgnoredPackets + w.MalformedPackets, Payload: body}, guarded)
		if err == nil {
			outcomes := 0
			for _, v := range []bool{guarded.NotDispatched, guarded.TransportWritten, guarded.WriteUnconfirmed} {
				if v {
					outcomes++
				}
			}
			scope := guarded.SourceScope
			sameVisit := scope != nil && scope.ConnectionId == op.scope.ConnectionId && scope.SelfGuid == op.scope.SelfGuid && scope.VisitBound && scope.VisitRevision == op.scope.VisitRevision && scope.MapId == op.scope.MapId
			if outcomes != 1 || guarded.TransportWritten && !sameVisit {
				err = errors.New("guarded item reply lost its exact write or body binding")
			}
		}
		if err == nil {
			switch {
			case guarded.NotDispatched:
				err = modcb.PacketNotDispatchedError(guarded.Reason)
			case guarded.TransportWritten:
			case guarded.WriteUnconfirmed:
				err = errors.New("guarded item transport outcome unknown")
			default:
				err = errors.New("guarded item write returned no outcome")
			}
		}
	} else {
		_, err = s.session.SendPacket(call, &modv1.SendPacketRequest{Opcode: opcode.CMSGUseItem, Payload: body, TransportScope: op.scope})
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	r := op.receipt
	if guarded != nil && guarded.SourceScope != nil && guarded.SourceScope.ConnectionId == op.scope.ConnectionId && guarded.SourceScope.SelfGuid == op.scope.SelfGuid && guarded.SourceScope.VisitBound && guarded.SourceScope.VisitRevision == op.scope.VisitRevision && guarded.SourceScope.MapId == op.scope.MapId {
		op.scope = proto.Clone(guarded.SourceScope).(*modv1.TransportScope)
	}
	switch {
	case err == nil:
		r.TransportWritten = true
		s.state.TransportWrites++
		if r.Phase == "outcome_unconfirmed" && s.objectEpoch == op.epoch {
			r.Phase = "written_awaiting_realm"
		}
	case modcb.PacketWasNotDispatched(err):
		r.Phase, r.Reason = "not_dispatched", err.Error()
	default:
		r.WriteUnconfirmed = true
		r.Reason = "item use transport outcome unknown; do not replay"
	}
	return op.result(), nil
}

func (s *Service) canObserveItemOutcomeLocked(op *objectItemAttempt) bool {
	r := op.receipt
	return op.epoch == s.objectEpoch && (r.TransportWritten || r.WriteUnconfirmed) &&
		r.Phase != "not_dispatched" && r.ServerFailureCode == nil
}

func (s *Service) ItemOnObjectReceipt(ctx context.Context, q *qv1.ItemOnObjectReceiptRequest) (*qv1.ItemOnObjectReceipt, error) {
	return s.readItemReceipt(ctx, q, false)
}

func (s *Service) GlyphReceipt(ctx context.Context, q *qv1.ItemOnObjectReceiptRequest) (*qv1.ItemOnObjectReceipt, error) {
	return s.readItemReceipt(ctx, q, true)
}

func (s *Service) readItemReceipt(ctx context.Context, q *qv1.ItemOnObjectReceiptRequest, glyph bool) (*qv1.ItemOnObjectReceipt, error) {
	s.mu.Lock()
	if q.GetSessionId() != s.state.SessionId || q.GetSelfGuid() != s.self || !requestPattern.MatchString(q.GetRequestId()) {
		s.mu.Unlock()
		return nil, status.Error(codes.InvalidArgument, "original body, session and request required")
	}
	op := s.objectUses[q.RequestId]
	if op == nil || (op.receipt.GlyphSocket != nil) != glyph {
		s.mu.Unlock()
		return nil, status.Error(codes.NotFound, "unknown item-use request")
	}
	r := op.receipt
	wantGlyph := glyph && !r.RequestedGlyphObserved
	if !s.canObserveItemOutcomeLocked(op) || r.InventoryConsumedObserved && !wantGlyph {
		out := op.result()
		s.mu.Unlock()
		return out, nil
	}
	req, socket := r.Request, r.GlyphSocket
	s.mu.Unlock()
	var talentRevision string
	if wantGlyph {
		rev, value, err := s.readGlyphSlot(ctx, req, socket)
		if err == nil && value == socket.GlyphId && laterTalentRevision(socket.ExpectedTalentRevision, rev) {
			talentRevision = rev
		}
	}
	w := &worldv1.SnapshotResponse{}
	worldErr := s.invoke(ctx, "buddy-world", "snapshot", &worldv1.SnapshotRequest{}, w)
	var bag view
	var bagErr error
	if worldErr == nil {
		bagErr = bag.readCarriedItems(w)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if worldErr != nil || !s.canObserveItemOutcomeLocked(op) || !w.GetSelf().GetPresent() || w.Self.Guid != s.self || w.VisitRevision != req.VisitRevision {
		return op.result(), nil
	}
	if talentRevision != "" && !r.RequestedGlyphObserved && sameGlyphVisit(w, op.scope) {
		r.RequestedGlyphObserved, r.ObservedTalentRevision = true, talentRevision
	}
	if bagErr == nil && !r.InventoryConsumedObserved && w.InventoryRevision > req.ExpectedInventoryRevision &&
		w.InventoryRevision >= r.ObservedInventoryRevision {
		r.ObservedInventoryRevision = w.InventoryRevision
		cur := bag.items[req.Source.ItemGuid]
		if req.Source.Count == 1 && cur == nil || cur != nil && cur.Entry == req.Source.Entry && req.Source.Count > 1 && cur.Count == req.Source.Count-1 {
			r.InventoryConsumedObserved = true
			if r.OwnCastGoObserved {
				r.Phase = "own_cast_and_consumption_observed"
			}
		}
	}
	return op.result(), nil
}

func (s *Service) observeObjectUsePacketLocked(p *modv1.WorldPacket) {
	op := s.objectLast
	switch p.Opcode {
	case opcode.SMSGTransferPending, opcode.SMSGNewWorld, opcode.SMSGLoginVerifyWorld:
		s.objectEpoch++
		s.objectTransfer = p.Opcode == opcode.SMSGTransferPending || len(p.Payload) != 20
		if op != nil && op.receipt.TransportAttempted && !op.receipt.OwnCastGoObserved && op.receipt.ServerFailureCode == nil && op.receipt.Phase != "not_dispatched" {
			op.receipt.Phase = "outcome_unconfirmed"
			op.receipt.Reason = "original visit ended"
		}
		return
	case opcode.SMSGItemQuerySingleResponse:
		if op == nil || op.templateReady == nil || len(p.Payload) < 4 || binary.LittleEndian.Uint32(p.Payload)&0x7fffffff != op.receipt.Request.Source.Entry {
			return
		}
		entry := op.receipt.Request.Source.Entry
		uses, err := itemTemplateSpells(p.Payload, entry)
		if err != nil {
			s.state.MalformedPackets++
			return
		}
		if s.itemTemplateCache == nil {
			s.itemTemplateCache = make(map[uint32][]itemUseSpell)
		}
		s.itemTemplateCache[entry] = uses
		close(op.templateReady)
		op.templateReady = nil
		return
	}
	if op == nil || !op.receipt.TransportAttempted || op.epoch != s.objectEpoch {
		return
	}
	r := op.receipt
	if r.ServerFailureCode != nil || r.Phase == "not_dispatched" {
		return
	}
	req := r.Request
	if scope := op.scope; scope != nil && (p.GetTransportScope().GetConnectionId() != scope.ConnectionId || p.GetTransportScope().GetSelfGuid() != scope.SelfGuid ||
		!p.GetTransportScope().GetVisitBound() || p.GetTransportScope().GetVisitRevision() != scope.VisitRevision || p.GetTransportScope().GetMapId() != scope.MapId) {
		return
	}
	switch p.Opcode {
	case opcode.SMSGSpellStart, opcode.SMSGSpellGo, opcode.SMSGCastFailed, opcode.SMSGSpellFailure:
		e, err := decodeItemCast(p.Opcode, p.Payload, r.GlyphSocket != nil)
		if err != nil || e.spell != req.SpellId || uint32(e.count) != r.CastCount || e.caster != 0 && e.caster != s.self {
			return
		}
		if e.kind == "failed" {
			r.ServerFailureCode = proto.Uint32(uint32(e.failure))
			r.Phase = "server_rejected"
			r.Reason = "matching cast failure"
			return
		}
		if e.caster != s.self || e.item != req.Source.ItemGuid {
			return
		}
		if r.GlyphSocket != nil {
			if e.mask != glyphTargetMask {
				return
			}
		} else if e.mask != objectTargetMask || e.object != req.ObjectGuid {
			return
		}
		if e.kind == "start" {
			r.OwnCastStartObserved = true
			return
		}
		r.OwnCastGoObserved = true
		r.Phase = "own_cast_observed"
		if r.InventoryConsumedObserved {
			r.Phase = "own_cast_and_consumption_observed"
		}
	case opcode.SMSGInventoryChangeFailure:
		code, a, b, err := inventoryFailure(p.Payload)
		if err == nil && code != 0 && (a == req.Source.ItemGuid || b == req.Source.ItemGuid) {
			r.ServerFailureCode = proto.Uint32(uint32(code))
			r.Phase = "server_rejected"
			r.Reason = "matching inventory failure"
		}
	}
}
