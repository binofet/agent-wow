package buddyquestitems

import (
	"context"
	"errors"
	"strconv"
	"strings"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	qv1 "github.com/agent-wow/agent-wow/modules/buddy-quest-items/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/spellcatalog"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const glyphTargetMask = 0x20000 // TARGET_FLAG_GLYPH_SLOT; index is in the item-use header.

func (s *Service) ApplyGlyph(ctx context.Context, q *qv1.ApplyGlyphRequest) (*qv1.ItemOnObjectReceipt, error) {
	socket := q.GetSocket()
	if socket == nil || socket.SpecIndex == nil || socket.GetSpecIndex() >= 2 || socket.SlotIndex == nil ||
		socket.GetSlotIndex() >= 6 || socket.ExpectedPreviousGlyph == nil || socket.GetExpectedPreviousGlyph() > 65535 ||
		socket.GlyphId == 0 || socket.GlyphId > 65535 || socket.GlyphId == socket.GetExpectedPreviousGlyph() ||
		socket.ExpectedTalentRevision == "" || len(socket.ExpectedTalentRevision) > 128 {
		return nil, status.Error(codes.InvalidArgument, "observed active spec, exact glyph socket, previous glyph, new glyph and talent revision required")
	}
	item := &qv1.UseItemOnObjectRequest{SessionId: q.SessionId, RequestId: q.RequestId, SelfGuid: q.SelfGuid,
		VisitRevision: q.VisitRevision, Source: q.Source, ExpectedInventoryRevision: q.ExpectedInventoryRevision, SpellId: q.SpellId}
	if !validCarriedItem(item) {
		return nil, status.Error(codes.InvalidArgument, "exact body, visit, carried item, inventory revision and request ID required")
	}
	// Spell::EffectApplyGlyph uses the apply effect's MiscValue as the
	// GlyphProperties ID. The separate item template proves this item casts it.
	spell, ok := spellcatalog.Default().Lookup(q.SpellId)
	if !ok || spell.TargetMask != glyphTargetMask || len(spell.Effects) != 1 ||
		spell.Effects[0].Kind != 74 || spell.Effects[0].Misc != int32(socket.GlyphId) {
		return nil, status.Error(codes.InvalidArgument, "selected spell does not apply the requested glyph")
	}
	return s.useCarriedItem(ctx, item, proto.Clone(socket).(*qv1.GlyphSocket))
}

func (s *Service) readGlyphSlot(ctx context.Context, item *qv1.UseItemOnObjectRequest, socket *qv1.GlyphSocket) (string, uint32, error) {
	t := &actionsv1.TalentStateResponse{}
	err := s.invoke(ctx, "buddy-actions", "talent_state", &actionsv1.TalentStateRequest{SessionId: item.SessionId, SelfGuid: item.SelfGuid}, t)
	if err != nil {
		return "", 0, err
	}
	specIndex, slot := socket.GetSpecIndex(), socket.GetSlotIndex()
	if t.SessionId != item.SessionId || t.SelfGuid != item.SelfGuid || !t.Known || t.Revision == "" ||
		t.ObservationError != "" || t.ActiveSpecIndex != specIndex || int(specIndex) >= len(t.Specs) {
		return "", 0, errors.New("current active specialization is unavailable or changed")
	}
	spec := t.Specs[specIndex]
	if spec == nil || spec.Index != specIndex || int(slot) >= len(spec.Glyphs) {
		return "", 0, errors.New("selected glyph socket was not observed")
	}
	if op := t.Operation; op != nil && op.Phase != "not_dispatched" && !op.RequestedRankObserved {
		return "", 0, errors.New("an earlier talent operation remains unconfirmed")
	}
	return t.Revision, spec.Glyphs[slot], nil
}

// TalentState revisions carry their observer epoch and increasing packet number.
func laterTalentRevision(before, after string) bool {
	oldEpoch, oldSequence, oldOK := strings.Cut(before, ":")
	newEpoch, newSequence, newOK := strings.Cut(after, ":")
	if !oldOK || !newOK || oldEpoch == "" || oldEpoch != newEpoch {
		return false
	}
	oldNumber, oldErr := strconv.ParseUint(oldSequence, 10, 64)
	newNumber, newErr := strconv.ParseUint(newSequence, 10, 64)
	return oldErr == nil && newErr == nil && newNumber > oldNumber
}

func sameGlyphVisit(w *worldv1.SnapshotResponse, original *modv1.TransportScope) bool {
	authority := w.GetSelfMotionAuthority()
	current := authority.GetTransportScope()
	return original != nil && authority.GetSelfGuid() == original.SelfGuid && authority.GetVisitRevision() == w.VisitRevision &&
		current.GetVisitBound() && current.GetSelfGuid() == original.SelfGuid && current.GetConnectionId() == original.ConnectionId &&
		current.GetVisitRevision() == original.VisitRevision && current.GetMapId() == original.MapId
}
