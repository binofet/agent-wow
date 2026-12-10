package buddyinventory

import (
	"context"
	"encoding/binary"

	inventoryv1 "github.com/agent-wow/agent-wow/modules/buddy-inventory/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const lootEventCapacity = 256

// lootEventRing is a read-only observation of public group-loot packets. It
// records what the realm sent; it never selects, votes, loots or retries.
// Protected by Service.mu.
type lootEventRing struct {
	latest    uint64
	malformed uint64
	events    [lootEventCapacity]*inventoryv1.LootEvent
}

var rollChoiceNames = map[byte]string{1: "need", 2: "greed", 3: "disenchant"}

// Field orders follow AzerothCore's Group::SendLootStartRoll, SendLootRoll,
// SendLootRollWon, SendLootAllPassed, Player::SendNewItem and
// WorldSession::HandleLootMoneyOpcode for the 3.3.5a client.
func decodeLootEvent(code uint32, p []byte) (*inventoryv1.LootEvent, bool) {
	u32 := func(at int) uint32 { return binary.LittleEndian.Uint32(p[at:]) }
	u64 := func(at int) uint64 { return binary.LittleEndian.Uint64(p[at:]) }
	switch code {
	case opcode.SMSGLootStartRoll:
		if len(p) != 37 {
			return nil, false
		}
		return &inventoryv1.LootEvent{Kind: "roll_started", RollGuid: u64(0), MapId: u32(8), LootSlot: u32(12),
			ItemEntry: u32(16), ItemCount: u32(28), CountdownMs: u32(32), OfferedMask: uint32(p[36])}, true
	case opcode.SMSGLootRoll:
		if len(p) != 35 || p[34] > 1 {
			return nil, false
		}
		e := &inventoryv1.LootEvent{RollGuid: u64(0), LootSlot: u32(8), PlayerGuid: u64(12), ItemEntry: u32(20),
			AutoPass: p[34] == 1}
		number, kind := p[32], p[33]
		switch {
		case number >= 1 && number <= 100 && rollChoiceNames[kind] != "":
			e.Kind, e.RollNumber, e.Choice = "roll_rolled", uint32(number), rollChoiceNames[kind]
		case number == 0 && kind == 0:
			e.Kind, e.Choice = "roll_selected", "need"
		case number == 128 && kind == 0:
			e.Kind, e.Choice = "roll_selected", "pass"
		case number == 128 && rollChoiceNames[kind] != "":
			e.Kind, e.Choice = "roll_selected", rollChoiceNames[kind]
		default:
			e.Kind, e.RollNumber = "roll_selected", uint32(number)
		}
		return e, e.PlayerGuid != 0
	case opcode.SMSGLootRollWon:
		if len(p) != 34 || p[32] < 1 || p[32] > 100 || rollChoiceNames[p[33]] == "" {
			return nil, false
		}
		return &inventoryv1.LootEvent{Kind: "roll_won", RollGuid: u64(0), LootSlot: u32(8), ItemEntry: u32(12),
			PlayerGuid: u64(24), RollNumber: uint32(p[32]), Choice: rollChoiceNames[p[33]]}, u64(24) != 0
	case opcode.SMSGLootAllPassed:
		if len(p) != 24 {
			return nil, false
		}
		return &inventoryv1.LootEvent{Kind: "roll_all_passed", RollGuid: u64(0), LootSlot: u32(8), ItemEntry: u32(12)}, true
	case opcode.SMSGItemPushResult:
		if len(p) != 45 || u32(8) > 1 || u32(12) > 1 || u32(25) == 0 || u32(37) == 0 {
			return nil, false
		}
		return &inventoryv1.LootEvent{Kind: "item_received", PlayerGuid: u64(0), ItemFromNpc: u32(8) == 1,
			ItemCreated: u32(12) == 1, ItemEntry: u32(25), ItemCount: u32(37)}, u64(0) != 0
	case opcode.SMSGLootMoneyNotify:
		if len(p) != 5 || p[4] > 1 || u32(0) == 0 {
			return nil, false
		}
		return &inventoryv1.LootEvent{Kind: "money", MoneyCopper: u32(0), MoneyShared: p[4] == 0}, true
	}
	return nil, false
}

func lootEventOpcode(code uint32) bool {
	switch code {
	case opcode.SMSGLootStartRoll, opcode.SMSGLootRoll, opcode.SMSGLootRollWon, opcode.SMSGLootAllPassed,
		opcode.SMSGItemPushResult, opcode.SMSGLootMoneyNotify:
		return true
	}
	return false
}

func (s *Service) observeLootEventLocked(code uint32, p []byte) {
	if !lootEventOpcode(code) {
		return
	}
	event, ok := decodeLootEvent(code, p)
	if !ok {
		s.lootEvents.malformed++
		return
	}
	if event.Kind == "money" {
		event.PlayerGuid = s.selfGUID
	}
	s.lootEvents.latest++
	event.Sequence = s.lootEvents.latest
	s.lootEvents.events[(event.Sequence-1)%lootEventCapacity] = event
}

// Item names come from templates this session has already observed. Reading
// never sends an item query.
func (s *Service) annotateLootEventLocked(event *inventoryv1.LootEvent) {
	if event.ItemEntry == 0 {
		return
	}
	if m, ok := s.metadata[event.ItemEntry]; ok && m.known {
		event.ItemTemplateKnown, event.ItemName, event.ItemQuality = true, m.name, m.quality
	}
}

func (s *Service) LootEvents(ctx context.Context, request *inventoryv1.LootEventsRequest) (*inventoryv1.LootEventsResponse, error) {
	if request == nil {
		request = &inventoryv1.LootEventsRequest{}
	}
	if request.Limit > lootEventCapacity {
		return nil, status.Error(codes.InvalidArgument, "limit must be at most 256")
	}
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	limit := request.Limit
	if limit == 0 {
		limit = 50
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ring := &s.lootEvents
	if request.SessionId != "" && request.SessionId != s.state.SessionId {
		return nil, status.Error(codes.FailedPrecondition, "inventory module session changed; restart reading with after_sequence 0")
	}
	if request.AfterSequence > ring.latest {
		return nil, status.Error(codes.InvalidArgument, "cursor is newer than this module session; restart reading with after_sequence 0")
	}
	out := &inventoryv1.LootEventsResponse{SessionId: s.state.SessionId, SelfGuid: s.selfGUID, Events: []*inventoryv1.LootEvent{},
		NextSequence: request.AfterSequence, LatestSequence: ring.latest, MalformedPackets: ring.malformed}
	if ring.latest == 0 {
		return out, nil
	}
	oldest := uint64(1)
	if ring.latest > lootEventCapacity {
		oldest = ring.latest - lootEventCapacity + 1
	}
	out.OldestSequence = oldest
	start := request.AfterSequence + 1
	if start < oldest {
		out.CursorLost, start = true, oldest
	}
	for sequence := start; sequence <= ring.latest && len(out.Events) < int(limit); sequence++ {
		event := proto.Clone(ring.events[(sequence-1)%lootEventCapacity]).(*inventoryv1.LootEvent)
		s.annotateLootEventLocked(event)
		out.Events = append(out.Events, event)
		out.NextSequence = sequence
	}
	return out, nil
}
