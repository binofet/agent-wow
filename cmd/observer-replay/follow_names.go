package main

import (
	"encoding/binary"
	"math/bits"

	buddyparty "github.com/agent-wow/agent-wow/modules/buddy-party"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

const (
	maxPendingFollowNames = 128
	maxFollowPlayerFields = 512
)

// The roster comes from the authenticated source session's raw group updates.
// All mutable fields here are protected by worldWire.namesMu.
type followRosterNames struct {
	wsg     *wsgNames
	self    ViewCharacter
	seen    bool
	group   uint64
	members map[uint64]ViewCharacter
	pending map[uint64]struct{}
	players map[uint64]uint32
}

func (world *worldWire) followNameQuery(body []byte) error {
	if len(body) != 8 {
		return nil
	}
	// Resolve in wire order. Never queue a reply behind a withdrawal
	// using visibility observed before that withdrawal.
	write := world.write
	if world.followNames.wsg != nil {
		world.writeMu.Lock()
		defer world.writeMu.Unlock()
		write = world.writeLocked
	}
	guid := binary.LittleEndian.Uint64(body)
	world.namesMu.Lock()
	names := world.followNames
	_, recorded, _ := world.recorded.lookup(opcode.CMSGNameQuery, body)
	if positiveNameReply(guid, recorded) {
		delete(names.pending, guid)
		world.namesMu.Unlock()
		return write(opcode.SMSGNameQueryResponse, recorded)
	}

	character, known := names.members[guid]
	if guid == names.self.GUID {
		character, known = names.self, true
	} else if !names.seen {
		// Some captures carry scoped party chat before any roster update.
		character, known = world.liveNames[guid]
	}
	if !known {
		character, known = names.wsg.player(guid)
	}
	if known && guid != names.self.GUID {
		fields, observed := names.players[guid]
		character.Race, character.Class, character.Gender = byte(fields), byte(fields>>8), byte(fields>>16)
		known = observed
	}
	if known {
		delete(names.pending, guid)
	} else if guid>>48 == 0 && uint32(guid) != 0 && len(names.pending) < maxPendingFollowNames {
		if names.pending == nil {
			names.pending = make(map[uint64]struct{})
		}
		names.pending[guid] = struct{}{}
	}
	world.namesMu.Unlock()

	if known {
		return write(opcode.SMSGNameQueryResponse, viewerNameResponse(character))
	}
	if recorded != nil {
		return write(opcode.SMSGNameQueryResponse, recorded)
	}
	return nil
}

// Both callers already validate the packed GUID and the response body.
func positiveNameReply(guid uint64, body []byte) bool {
	return len(body) > len(packedGUID(guid))+1
}

func (world *worldWire) rememberFollowName(body []byte) {
	world.namesMu.Lock()
	defer world.namesMu.Unlock()
	world.recorded.remember(opcode.SMSGNameQueryResponse, body)
	if guid := recordedNameGUID(body); guid != 0 && positiveNameReply(guid, body) {
		delete(world.followNames.pending, guid)
	}
}

func (world *worldWire) observeFollowRoster(op uint16, body []byte) []uint64 {
	names := world.followNames
	var groupGUID uint64
	var ordered []ViewCharacter
	if op == opcode.SMSGGroupList {
		group, err := buddyparty.DecodeGroupList(body, names.self.GUID, names.self.Name)
		if err == nil && group.InGroup {
			groupGUID = group.GroupGuid
			for _, member := range group.Members {
				if !member.Self && validCharacterName(member.Name) {
					ordered = append(ordered, ViewCharacter{GUID: member.Guid, Name: member.Name})
				}
			}
		}
	}

	world.namesMu.Lock()
	defer world.namesMu.Unlock()
	if groupGUID == 0 || names.group != 0 && names.group != groupGUID {
		clear(names.pending)
	}
	names.seen, names.group = true, groupGUID
	names.members = make(map[uint64]ViewCharacter, len(ordered))
	var ready []uint64
	for _, member := range ordered {
		names.members[member.GUID] = member
		_, observed := names.players[member.GUID]
		if _, waiting := names.pending[member.GUID]; waiting && observed {
			ready = append(ready, member.GUID)
		}
	}
	return ready
}

// Decode once. Withdraw before sending an update, but publish CREATE
// evidence only after writing its complete packet to the local client.
func (world *worldWire) beforeFollowPlayers(op uint16, body []byte) []movementinfo.ObjectBlock {
	blocks, err := movementinfo.ObjectUpdateBlocks(body, op == opcode.SMSGCompressedUpdateObject)
	if world.followNames.wsg != nil {
		world.namesMu.Lock()
		defer world.namesMu.Unlock()
		if err != nil {
			clear(world.followNames.wsg.visible)
		}
		for _, block := range blocks {
			world.followNames.withdrawWSG(block)
		}
	}
	return blocks
}
func (world *worldWire) afterFollowPlayers(blocks []movementinfo.ObjectBlock) []uint64 {
	world.namesMu.Lock()
	defer world.namesMu.Unlock()
	names := world.followNames
	var ready []uint64
	for _, block := range blocks {
		// Reapply withdrawals in order in case a CREATE in the same packet
		// was superseded by a later block.
		if names.wsg != nil {
			names.withdrawWSG(block)
		}
		if block.ObjectType != 4 || block.GUID == names.self.GUID || len(block.Masks) < 4 {
			continue
		}
		const unitBytes0 = uint32(1) << 0x17
		mask := binary.LittleEndian.Uint32(block.Masks)
		if mask&unitBytes0 == 0 {
			continue
		}
		offset := 4 * bits.OnesCount32(mask&(unitBytes0-1))
		fields := binary.LittleEndian.Uint32(block.Values[offset:])
		race, class, gender := byte(fields), byte(fields>>8), byte(fields>>16)
		if gender > 1 || int(race) >= len(nativeViewerDisplays) || nativeViewerDisplays[race][gender] == 0 ||
			class == 0 || class > 11 || class == 10 {
			delete(names.players, block.GUID)
			continue
		}
		if names.players == nil {
			names.players = make(map[uint64]uint32)
		}
		if _, known := names.players[block.GUID]; !known && len(names.players) >= maxFollowPlayerFields {
			for guid := range names.players {
				if _, member := names.members[guid]; !member {
					delete(names.players, guid)
					break
				}
			}
		}
		names.players[block.GUID] = fields
		if names.wsg != nil {
			names.wsg.observe(block, fields)
		}
		if _, waiting := names.pending[block.GUID]; waiting {
			_, member := names.members[block.GUID]
			_, chatSender := world.liveNames[block.GUID]
			_, wsg := names.wsg.player(block.GUID)
			if member || wsg || !names.seen && chatSender {
				ready = append(ready, block.GUID)
			}
		}
	}
	return ready
}
