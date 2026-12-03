package main

import (
	"encoding/binary"

	buddyparty "github.com/agent-wow/agent-wow/modules/buddy-party"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

const maxPendingFollowNames = 128

// The roster comes from the authenticated source session's raw group updates.
// All mutable fields here are protected by worldWire.namesMu.
type followRosterNames struct {
	self    ViewCharacter
	seen    bool
	group   uint64
	members map[uint64]ViewCharacter
	pending map[uint64]struct{}
}

func (world *worldWire) followNameQuery(body []byte) error {
	if len(body) != 8 {
		return nil
	}
	guid := binary.LittleEndian.Uint64(body)
	world.namesMu.Lock()
	names := world.followNames
	_, recorded, _ := world.recorded.lookup(opcode.CMSGNameQuery, body)
	if positiveNameReply(guid, recorded) {
		delete(names.pending, guid)
		world.namesMu.Unlock()
		return world.write(opcode.SMSGNameQueryResponse, recorded)
	}

	character, known := names.members[guid]
	if guid == names.self.GUID {
		character, known = names.self, true
	} else if !names.seen {
		// Some captures carry scoped party chat before any roster update.
		character, known = world.liveNames[guid]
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
		return world.write(opcode.SMSGNameQueryResponse, viewerNameResponse(character))
	}
	if recorded != nil {
		return world.write(opcode.SMSGNameQueryResponse, recorded)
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
		if _, waiting := names.pending[member.GUID]; waiting {
			ready = append(ready, member.GUID)
			delete(names.pending, member.GUID)
		}
	}
	return ready
}
