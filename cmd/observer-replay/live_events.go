package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"log"
	"strconv"
	"time"

	"github.com/agent-wow/agent-wow/modules/buddy-chat"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

type liveVisualCursor struct {
	enabled      bool
	after        uint64
	partyChat    bool
	party        *livePartyScope
	partyRetryAt time.Time
}

type liveVisualRequest struct {
	AfterSequence    *uint64 `json:"afterSequence,omitempty"`
	IncludePartyChat bool    `json:"includePartyChat,omitempty"`
}

type livePartyScope struct {
	GroupGUID     uint64 `json:"groupGuid,string"`
	Epoch         uint64
	ServerCounter uint32
	Subgroup      uint32
}

type liveVisualBatch struct {
	CharacterGUID string
	NextSequence  uint64
	Truncated     bool
	PartyChat     bool
	Party         *livePartyScope
	Events        []liveVisualEvent
}

type liveVisualEvent struct {
	Sequence uint64
	Opcode   uint16
	Payload  []byte
}

func (b *liveBuddy) openVisualEvents(ctx context.Context) liveVisualCursor {
	guid := strconv.FormatUint(b.character.GUID, 10)
	var cursor liveVisualCursor
	if b.partyChat {
		cursor.negotiatePartyChat(ctx, b)
		if cursor.partyChat {
			return cursor
		}
	}
	var batch liveVisualBatch
	if b.read(ctx, "session.visual_events", &batch) == nil && batch.CharacterGUID == guid {
		cursor.enabled, cursor.after = true, batch.NextSequence
	}
	return cursor
}

func (c *liveVisualCursor) negotiatePartyChat(ctx context.Context, b *liveBuddy) {
	var batch liveVisualBatch
	err := b.readWithParams(ctx, "session.visual_events", liveVisualRequest{IncludePartyChat: true}, &batch)
	if err == nil && batch.CharacterGUID == strconv.FormatUint(b.character.GUID, 10) && batch.PartyChat {
		*c = liveVisualCursor{enabled: true, after: batch.NextSequence, partyChat: true, party: batch.Party}
		return
	}
	var rpcError *liveRPCError
	if err == nil && !batch.PartyChat || errors.As(err, &rpcError) && (rpcError.code == -32601 || rpcError.code == -32602) {
		c.partyRetryAt = time.Time{}
		log.Print("Party chat is unavailable on the watched session")
		return
	}
	c.partyRetryAt = time.Now().Add(2 * time.Second)
}

func (c *liveVisualCursor) poll(ctx context.Context, b *liveBuddy) liveVisualBatch {
	if !c.enabled {
		return liveVisualBatch{}
	}
	var batch liveVisualBatch
	params := liveVisualRequest{AfterSequence: &c.after, IncludePartyChat: c.partyChat}
	if b.readWithParams(ctx, "session.visual_events", params, &batch) != nil ||
		batch.CharacterGUID != strconv.FormatUint(b.character.GUID, 10) ||
		batch.NextSequence < c.after || batch.PartyChat != c.partyChat {
		return liveVisualBatch{}
	}
	start := c.after
	for _, event := range batch.Events {
		if event.Sequence <= start || event.Sequence > batch.NextSequence || len(event.Payload) > 512 {
			return liveVisualBatch{}
		}
		start = event.Sequence
	}
	return batch
}

// Commit only after the live frame's source-session guard succeeds. A change
// of membership starts at the new tail, even when the group GUID is reused.
func (c *liveVisualCursor) commit(batch liveVisualBatch) bool {
	if batch.CharacterGUID == "" {
		return false
	}
	previous := c.party
	c.party, c.after = batch.Party, batch.NextSequence
	return c.partyChat && batch.PartyChat && !batch.Truncated && c.party != nil && previous != nil &&
		previous.Epoch == c.party.Epoch && previous.GroupGUID == c.party.GroupGUID && previous.Subgroup == c.party.Subgroup
}

func (p *livePartyScope) senders(party livePartyNames, session string, self uint64) map[uint64]struct{} {
	if p == nil || p.Epoch == 0 || p.GroupGUID>>48 != 0x1f50 || uint32(p.GroupGUID) == 0 || p.Subgroup > 7 ||
		party.SessionID != session || !party.Group.Known || !party.Group.InGroup ||
		party.Group.GUID != p.GroupGUID || party.Group.ServerCounter != p.ServerCounter || len(party.Group.Members) > 40 {
		return nil
	}
	members := make(map[uint64]struct{}, len(party.Group.Members))
	for _, member := range party.Group.Members {
		if member.Subgroup == p.Subgroup && member.GUID>>48 == 0 && uint32(member.GUID) != 0 && validCharacterName(member.Name) {
			members[member.GUID] = struct{}{}
		}
	}
	if _, ok := members[self]; !ok {
		return nil
	}
	return members
}

func (b *liveBuddy) authorizePartyChat(ctx context.Context, events liveVisualBatch, party livePartyNames) (map[uint64]struct{}, error) {
	// The Party module receives Core's group packets asynchronously. Check
	// the authoritative current epoch as well, without requesting any text.
	var current liveVisualBatch
	if b.readWithParams(ctx, "session.visual_events", liveVisualRequest{IncludePartyChat: true}, &current) != nil ||
		!current.PartyChat || current.CharacterGUID != strconv.FormatUint(b.character.GUID, 10) ||
		current.Party == nil || events.Party == nil || *current.Party != *events.Party ||
		current.NextSequence < events.NextSequence || current.NextSequence-events.NextSequence > 64 {
		return nil, nil
	}
	session, err := b.describe(ctx)
	if errors.Is(err, errBuddySessionChanged) || err == nil && session.SessionID != b.session {
		return nil, errBuddySessionChanged
	}
	if err != nil {
		return nil, nil
	}
	return current.Party.senders(party, b.session, b.character.GUID), nil
}

func (b liveVisualBatch) hasPartyChat() bool {
	for _, event := range b.Events {
		if b.PartyChat && event.Opcode == opcode.SMSGMessagechat {
			return true
		}
	}
	return false
}

func (b liveVisualBatch) send(world *worldWire, chatSenders map[uint64]struct{}, crossedMap bool) error {
	if b.Truncated {
		return nil // the current snapshot has already superseded this backlog
	}
	for _, event := range b.Events {
		payload := event.Payload
		switch event.Opcode {
		case opcode.SMSGSpellStart, opcode.SMSGSpellGo, opcode.SMSGEmote, opcode.MSGChannelStart, opcode.MSGChannelUpdate:
			if crossedMap {
				continue
			}
		case opcode.SMSGMessagechat:
			if !b.PartyChat || len(chatSenders) == 0 {
				continue
			}
			message, normalized := buddychat.DecodePartyChat(event.Opcode, event.Payload)
			if message == nil {
				continue
			}
			if _, ok := chatSenders[message.SenderGuid]; !ok {
				continue
			}
			// The source already received this text. The synthetic client
			// has no learned languages, so avoid scrambling it a second time.
			payload = bytes.Clone(normalized)
			binary.LittleEndian.PutUint32(payload[1:5], 0)
		default:
			continue
		}
		if err := world.write(event.Opcode, payload); err != nil {
			return err
		}
	}
	return nil
}

// A packet-fed viewer already receives spell and emote packets from Core.
// Its scoped RPC sideband carries only newly authorized party messages.
func (b *liveBuddy) sendFollowParty(ctx context.Context, world *worldWire) error {
	var cursor liveVisualCursor
	cursor.negotiatePartyChat(ctx, b)
	defer world.setFollowPartyNames(b.character, livePartyNames{}, nil)
	for ctx.Err() == nil && (cursor.partyChat || !cursor.partyRetryAt.IsZero()) {
		if err := waitUntil(ctx, time.Now().Add(250*time.Millisecond)); err != nil {
			return err
		}
		if !cursor.partyChat {
			if time.Now().After(cursor.partyRetryAt) {
				cursor.negotiatePartyChat(ctx, b)
			}
			continue
		}
		batch := cursor.poll(ctx, b)
		if !cursor.commit(batch) {
			world.setFollowPartyNames(b.character, livePartyNames{}, nil)
			continue
		}
		if !batch.hasPartyChat() {
			continue
		}
		party := b.readPartyNames(ctx)
		senders, err := b.authorizePartyChat(ctx, batch, party)
		if err != nil {
			return err
		}
		world.setFollowPartyNames(b.character, party, senders)
		if len(senders) == 0 {
			continue
		}
		if err := batch.send(world, senders, true); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (world *worldWire) setFollowPartyNames(self ViewCharacter, party livePartyNames, senders map[uint64]struct{}) {
	names := map[uint64]ViewCharacter{self.GUID: self}
	for _, member := range party.Group.Members {
		if _, scoped := senders[member.GUID]; scoped && member.GUID != self.GUID {
			names[member.GUID] = ViewCharacter{GUID: member.GUID, Name: member.Name}
		}
	}
	world.namesMu.Lock()
	world.liveNames = names
	world.namesMu.Unlock()
}
