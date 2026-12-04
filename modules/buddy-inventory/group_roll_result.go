package buddyinventory

import (
	"context"
	"encoding/binary"
	"sort"

	inventoryv1 "github.com/agent-wow/agent-wow/modules/buddy-inventory/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

// Group::SendLootRollWon and SendLootAllPassed have different suffix/property order.
func (s *Service) observeRollResultLocked(code uint32, body []byte) {
	allPassed := code == opcode.SMSGLootAllPassed
	if allPassed && len(body) != 24 || !allPassed && len(body) != 34 {
		s.state.MalformedPackets++
		return
	}
	result := &inventoryv1.ObservedRollResult{
		RollGuid: binary.LittleEndian.Uint64(body), LootSlot: binary.LittleEndian.Uint32(body[8:]),
		ItemEntry: binary.LittleEndian.Uint32(body[12:]), AllPassed: allPassed,
	}
	suffix, property := binary.LittleEndian.Uint32(body[16:]), binary.LittleEndian.Uint32(body[20:])
	if allPassed {
		property, suffix = suffix, property
	} else {
		result.WinnerGuid = binary.LittleEndian.Uint64(body[24:])
		result.RollNumber = uint32(body[32])
		switch body[33] {
		case 1:
			result.WinningChoice = "need"
		case 2:
			result.WinningChoice = "greed"
		case 3:
			result.WinningChoice = "disenchant"
		}
		if result.WinnerGuid == 0 || result.WinnerGuid>>48 != 0 || result.RollNumber < 1 || result.RollNumber > 100 || result.WinningChoice == "" {
			s.state.MalformedPackets++
			return
		}
	}
	if !itemGUID(result.RollGuid) || result.LootSlot > 255 || result.ItemEntry == 0 || result.ItemEntry >= 1<<31 {
		s.state.MalformedPackets++
		return
	}
	roll := s.groupRolls[result.RollGuid]
	if roll == nil || !s.rollVisitBound || s.rollSaturated {
		return
	}
	offer := roll.offer
	if offer.VisitId != s.rollVisitID || offer.MapId != s.rollVisitMap || offer.ItemEntry != result.ItemEntry ||
		offer.LootSlot != result.LootSlot || offer.RandomSuffix != suffix || offer.RandomProperty != property {
		return
	}
	result.OfferRevision, result.VisitId, result.MapId = offer.Revision, offer.VisitId, offer.MapId
	if old := roll.result; old != nil {
		if !old.Conflicting && !proto.Equal(old, result) {
			old.Conflicting = true
		}
		return
	}
	roll.result = result
	// A realm settlement can preempt an unentered vote. It cannot establish
	// whether this body voted. Admitted votes retain their independent echo path.
	if offer.Phase == "pending" || offer.Phase == "reserved" {
		offer.Available, offer.Phase = false, "roll_completed"
		s.rollRevision++
	}
}

// Completed results share the existing bounded offer history. The hot policy
// feed continues to carry only current offers and this character's vote receipts.
func (s *Service) RollResults(_ context.Context, _ *emptypb.Empty) (*inventoryv1.GroupRollResults, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := &inventoryv1.GroupRollResults{SessionId: s.state.SessionId, SelfGuid: s.selfGUID}
	for _, roll := range s.groupRolls {
		if roll.result != nil {
			out.Results = append(out.Results, proto.Clone(roll.result).(*inventoryv1.ObservedRollResult))
		}
	}
	sort.Slice(out.Results, func(i, j int) bool { return out.Results[i].OfferRevision < out.Results[j].OfferRevision })
	return out, nil
}
