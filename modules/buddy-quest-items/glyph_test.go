package buddyquestitems

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	qv1 "github.com/agent-wow/agent-wow/modules/buddy-quest-items/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

func glyphRig(t *testing.T) (*Service, *objectItemTestSession, *qv1.ApplyGlyphRequest) {
	t.Helper()
	s, f, source := objectItemRig(t)
	f.templateEntry, f.templateSpell = 42738, 56547 // Glyph of Evocation, GlyphProperties 315.
	source.Source.Entry = f.templateEntry
	f.w.InventoryBags[0].Slots[5].Entry = f.templateEntry
	f.w.Self.UnitFlags, f.a.AutoAttacking = 8, false
	f.talents = &actionsv1.TalentStateResponse{SessionId: source.SessionId, SelfGuid: source.SelfGuid, Known: true, Revision: "epoch:41",
		Specs: []*actionsv1.TalentSpec{{Glyphs: make([]uint32, 6)}, {Index: 1, Glyphs: make([]uint32, 6)}}}
	q := &qv1.ApplyGlyphRequest{SessionId: source.SessionId, SelfGuid: source.SelfGuid, VisitRevision: source.VisitRevision,
		RequestId: "apply_glyph_one", Source: source.Source, ExpectedInventoryRevision: source.ExpectedInventoryRevision, SpellId: f.templateSpell,
		Socket: &qv1.GlyphSocket{ExpectedTalentRevision: f.talents.Revision, SpecIndex: proto.Uint32(0), SlotIndex: proto.Uint32(3),
			ExpectedPreviousGlyph: proto.Uint32(0), GlyphId: 315}}
	return s, f, q
}

func TestOwnedGlyphOnExactActiveSpecSocket(t *testing.T) {
	ctx := context.Background()
	t.Run("actual item wire and independent socket receipt", func(t *testing.T) {
		s, f, q := glyphRig(t)
		r, err := s.ApplyGlyph(ctx, q)
		if err != nil || !r.GetTransportWritten() || r.RequestedGlyphObserved || len(f.writes) != 1 {
			t.Fatal(r, err, len(f.writes))
		}
		wire := []byte{255, 28, byte(r.CastCount)}
		wire = binary.LittleEndian.AppendUint32(wire, 56547)
		wire = binary.LittleEndian.AppendUint64(wire, itemGUID)
		wire = append(wire, 3, 0, 0, 0, 0, 0, 0, 2, 0) // glyph index 3, cast flags 0, glyph-slot target flag
		if p := f.writes[0]; !bytes.Equal(p.Payload, wire) || p.TransportScope.ConnectionId != "socket" || p.TransportScope.VisitRevision != 9 {
			t.Fatalf("glyph wire or physical visit differs: %x %v", p.Payload, p.TransportScope)
		}
		event := castFixture(true, itemGUID, q.SelfGuid, byte(r.CastCount), q.SpellId, nil)
		binary.LittleEndian.PutUint32(event[len(event)-4:], glyphTargetMask)
		s.OnPacket(ctx, &modv1.WorldPacket{Opcode: opcode.SMSGSpellGo, Payload: event, TransportScope: f.writes[0].TransportScope})
		get := func() *qv1.ItemOnObjectReceipt {
			t.Helper()
			result, err := s.GlyphReceipt(ctx, &qv1.ItemOnObjectReceiptRequest{SessionId: q.SessionId, SelfGuid: q.SelfGuid, RequestId: q.RequestId})
			if err != nil {
				t.Fatal(err)
			}
			return result
		}
		f.talents.Specs[1].Glyphs[3] = 315
		f.talents.Specs[0].Glyphs[4] = 315
		f.talents.Revision = "epoch:42"
		if r = get(); !r.OwnCastGoObserved || r.RequestedGlyphObserved {
			t.Fatal("other spec/slot credited", r)
		}
		f.talents.Specs[0].Glyphs[3] = 315
		f.talents.Revision = "another:43"
		if get().RequestedGlyphObserved {
			t.Fatal("replaced talent observer credited")
		}
		f.talents.Revision = "epoch:43"
		if r = get(); !r.RequestedGlyphObserved || r.ObservedTalentRevision != "epoch:43" || r.InventoryConsumedObserved {
			t.Fatal("expected real socket independent of inventory", r)
		}
		f.w.InventoryRevision++
		f.w.InventoryBags[0].Slots[5].Reset()
		f.w.InventoryBags[0].Slots[5].Slot = 5
		if r = get(); !r.InventoryConsumedObserved {
			t.Fatal("item decrement missing", r)
		}
		r, err = s.ApplyGlyph(ctx, q)
		if err != nil || !r.RequestedGlyphObserved || len(f.writes) != 1 {
			t.Fatal(r, err)
		}
	})
	t.Run("cold template cannot authorize a changed spec or source", func(t *testing.T) {
		for _, change := range []func(*objectItemTestSession){
			func(f *objectItemTestSession) { f.talents.ActiveSpecIndex = 1 },
			func(f *objectItemTestSession) { f.talents.Revision = "epoch:42" },
			func(f *objectItemTestSession) { f.talents.Specs[0].Glyphs[3] = 99 },
			func(f *objectItemTestSession) { f.w.InventoryBags[0].Slots[5].ItemGuid++ },
		} {
			s, f, q := glyphRig(t)
			f.afterQuery = func() { change(f) }
			r, err := s.ApplyGlyph(ctx, q)
			if err != nil || r.GetPhase() != "not_dispatched" || r.TransportAttempted || len(f.writes) != 0 {
				t.Fatal(r, err)
			}
		}
	})
	t.Run("unknown is retained until matching realm evidence", func(t *testing.T) {
		s, f, q := glyphRig(t)
		q.Socket.SlotIndex = nil
		if _, err := s.ApplyGlyph(ctx, q); err == nil {
			t.Fatal("missing slot silently chose slot zero")
		}
		q.Socket.SlotIndex = proto.Uint32(0)
		q.Socket.GlyphId++
		if _, err := s.ApplyGlyph(ctx, q); err == nil {
			t.Fatal("wrong item spell effect accepted")
		}
		q.Socket.GlyphId--
		f.writeErr = errors.New("connection outcome unknown")
		r, err := s.ApplyGlyph(ctx, q)
		if err != nil || !r.GetWriteUnconfirmed() || r.TransportWritten {
			t.Fatal(r, err)
		}
		again, err := s.ApplyGlyph(ctx, q)
		if err != nil || !again.GetWriteUnconfirmed() {
			t.Fatal(again, err)
		}
		next := proto.Clone(q).(*qv1.ApplyGlyphRequest)
		next.RequestId = "another_glyph_id"
		if _, err := s.ApplyGlyph(ctx, next); err == nil || len(f.writes) != 1 {
			t.Fatal("replayed unknown application")
		}
		f.talents.Revision, f.talents.Specs[0].Glyphs[0] = "epoch:42", 315
		f.beforeSnapshot = func() {
			p := append([]byte{byte(r.CastCount)}, u32(q.SpellId)...)
			s.OnPacket(ctx, &modv1.WorldPacket{Opcode: opcode.SMSGCastFailed, Payload: append(p, 177), TransportScope: f.writes[0].TransportScope})
		}
		result, err := s.GlyphReceipt(ctx, &qv1.ItemOnObjectReceiptRequest{SessionId: q.SessionId, SelfGuid: q.SelfGuid, RequestId: q.RequestId})
		if err != nil || result.GetServerFailureCode() != 177 || !result.WriteUnconfirmed || result.RequestedGlyphObserved || len(f.writes) != 1 {
			t.Fatal("lost original unknown or credited a refused application", result, err)
		}
	})
}
