package world

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"time"

	"github.com/agent-wow/agent-wow/pkg/modules/runtime"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	visualEventCapacity = 64
	maxVisualEventSize  = 512
)

type visualEvent struct {
	Sequence uint64 `json:"sequence"`
	Opcode   uint16 `json:"opcode"`
	Payload  []byte `json:"payload"`
}

// visualEventRing is protected by Session.mu. Payloads are immutable after
// insertion, so a reader can encode its snapshot after releasing the lock.
type visualEventRing struct {
	sequence uint64
	events   [visualEventCapacity]visualEvent
}

type visualEventBatch struct {
	CharacterGUID uint64        `json:"characterGuid,string"`
	NextSequence  uint64        `json:"nextSequence"`
	Truncated     bool          `json:"truncated"`
	Events        []visualEvent `json:"events"`
	PartyChat     bool          `json:"partyChat,omitempty"`
	Party         *visualParty  `json:"party,omitempty"`
}

func (s *Session) observeVisualEvent(p packet, self uint64) {
	op, body := p.opcode, p.body
	if op == opcode.SMSGMessagechat || op == opcode.SMSGGMMessagechat {
		s.observeVisualPartyChat(p)
		return
	}
	if !validVisualEvent(op, body, self) {
		return
	}
	payload := bytes.Clone(body)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.visualEvents.append(op, payload)
	if ring := s.visualParty.events; ring != nil {
		ring.append(op, payload)
	}
}

func (ring *visualEventRing) append(op uint16, payload []byte) {
	ring.sequence++
	ring.events[(ring.sequence-1)%visualEventCapacity] = visualEvent{Sequence: ring.sequence, Opcode: op, Payload: payload}
}

func (s *Session) invokeVisualEvents(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	fault := func(code int, grpcCode codes.Code, message string) (json.RawMessage, error) {
		return nil, &modrt.CallError{Code: code, Module: "session", Method: "visual_events", Err: status.Error(grpcCode, message)}
	}
	if err := ctx.Err(); err != nil {
		st := status.FromContextError(err)
		return fault(-32000, st.Code(), st.Message())
	}
	var input struct {
		AfterSequence    *uint64 `json:"afterSequence"`
		IncludePartyChat bool    `json:"includePartyChat"`
	}
	params = bytes.TrimSpace(params)
	if len(params) != 0 && !bytes.Equal(params, []byte("null")) {
		decoder := json.NewDecoder(bytes.NewReader(params))
		decoder.DisallowUnknownFields()
		if params[0] != '{' || decoder.Decode(&input) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
			return fault(-32602, codes.InvalidArgument, "params must be an object with an optional unsigned afterSequence and boolean includePartyChat")
		}
	}
	batch, err := s.visualEventSnapshot(input.AfterSequence, input.IncludePartyChat)
	if err != nil {
		st := status.Convert(err)
		code := -32000
		if st.Code() == codes.InvalidArgument {
			code = -32602
		}
		return fault(code, st.Code(), st.Message())
	}
	return json.Marshal(batch)
}

func (s *Session) visualEventSnapshot(after *uint64, includePartyChat bool) (visualEventBatch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Status != InWorld {
		return visualEventBatch{}, status.Error(codes.FailedPrecondition, "visual events require an in-world session")
	}
	ring := &s.visualEvents
	batch := visualEventBatch{CharacterGUID: s.state.Character.GUID, Events: []visualEvent{}, PartyChat: includePartyChat}
	if includePartyChat && s.visualParty.events != nil {
		ring = s.visualParty.events
	}
	if after != nil && *after > ring.sequence {
		return visualEventBatch{}, status.Error(codes.InvalidArgument, "afterSequence exceeds the current session cursor")
	}
	batch.NextSequence = ring.sequence
	if includePartyChat {
		s.renewVisualPartyChat(time.Now())
		if party := s.visualParty.scope; party.GroupGUID != 0 {
			batch.Party = &party
		}
	}
	if after == nil || *after == ring.sequence {
		return batch, nil
	}
	start := *after
	if ring.sequence-start > visualEventCapacity {
		batch.Truncated = true
		start = ring.sequence - visualEventCapacity
	}
	batch.Events = make([]visualEvent, 0, ring.sequence-start)
	for offset := start; offset < ring.sequence; offset++ {
		event := ring.events[offset%visualEventCapacity]
		if event.Opcode != 0 && !(batch.Truncated && event.Opcode == opcode.SMSGMessagechat) {
			batch.Events = append(batch.Events, event)
		}
	}
	return batch, nil
}

func validVisualEvent(op uint16, body []byte, self uint64) bool {
	if self == 0 || len(body) > maxVisualEventSize {
		return false
	}
	c := teleportCursor{body: body}
	switch op {
	case opcode.SMSGEmote:
		return len(body) == 12 && binary.LittleEndian.Uint64(body[4:]) == self
	case opcode.MSGChannelStart:
		// Channel packets carry the caster GUID, spell ID and duration.
		if c.guid() != self || c.u32() == 0 {
			return false
		}
		c.u32()
		return c.complete()
	case opcode.MSGChannelUpdate:
		if c.guid() != self {
			return false
		}
		c.u32()
		return c.complete()
	case opcode.SMSGSpellStart, opcode.SMSGSpellGo:
		return validVisualSpell(&c, self, op == opcode.SMSGSpellGo)
	default:
		return false
	}
}

// The cast layouts come from AzerothCore's Spell::SendSpellStart,
// Spell::SendSpellGo and SpellCastTargets::Write. Only numeric blocks with a
// known shape are forwarded. Item casters and target strings are excluded.
func validVisualSpell(c *teleportCursor, self uint64, goEvent bool) bool {
	const (
		castFlagProjectile    = 0x20
		castFlagPowerLeftSelf = 0x800
		knownCastFlags        = 0x1 | 0x2 | castFlagProjectile | 0x100 | castFlagPowerLeftSelf | 0x40000
		targetUnit            = 0x2
		targetSource          = 0x20
		targetDestination     = 0x40
		missReflect           = 11
	)
	if c.guid() != self || c.guid() != self {
		return false
	}
	c.take(1) // Cast count.
	spell, flags := c.u32(), c.u32()
	if spell == 0 || flags&^uint32(knownCastFlags) != 0 {
		return false
	}
	c.u32() // Cast time for START, server timestamp for GO.
	if goEvent {
		if hits := c.take(1); hits != nil {
			c.take(int(hits[0]) * 8) // Full target GUIDs.
		}
		misses := c.take(1)
		if misses == nil {
			return false
		}
		for range int(misses[0]) {
			miss := c.take(9) // Full target GUID followed by the miss reason.
			if miss == nil || miss[8] == 0 || miss[8] > missReflect {
				return false
			}
			if miss[8] == missReflect {
				reflected := c.take(1)
				if reflected == nil || reflected[0] > missReflect {
					return false
				}
			}
		}
	}
	targets := c.u32()
	if targets&^uint32(targetUnit|targetSource|targetDestination) != 0 {
		return false
	}
	if targets&targetUnit != 0 {
		c.guid()
	}
	for _, location := range []uint32{targetSource, targetDestination} {
		if targets&location != 0 {
			c.guid() // Optional transport GUID.
			for range 3 {
				c.coordinate()
			}
		}
	}
	if flags&castFlagPowerLeftSelf != 0 {
		c.u32()
	}
	if flags&castFlagProjectile != 0 {
		c.take(8) // Ammo display and inventory type.
	}
	if goEvent && targets&targetDestination != 0 {
		tail := c.take(1)
		if tail == nil || tail[0] != 0 {
			return false
		}
	}
	return c.complete()
}
