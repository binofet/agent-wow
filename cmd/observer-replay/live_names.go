package main

import (
	"context"
	"encoding/binary"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

type livePartyNames struct {
	SessionID string
	Group     struct {
		Known, InGroup bool
		GUID           uint64 `json:"groupGuid,string"`
		LeaderGUID     uint64 `json:"leaderGuid,string"`
		ServerCounter  uint32
		Members        []struct {
			GUID         uint64 `json:"guid,string"`
			Name         string
			Subgroup     uint32
			Self, Online bool
		}
	}
}

func (b *liveBuddy) readPartyNames(ctx context.Context) livePartyNames {
	var party livePartyNames
	// This is an observation only. Unknown/unavailable party state cannot supply
	// names; it must never trigger a query packet or a gameplay action.
	if b.read(ctx, "buddy-party.state", &party) != nil {
		return livePartyNames{}
	}
	return party
}

// Called after the source-session check and before player CREATE or party chat.
// The current scoped chat roster may supply a name without model information.
func (b *liveBuddy) publishNames(world *worldWire, frame liveFrame, party livePartyNames, chatSenders map[uint64]struct{}) {
	names := make(map[uint64]ViewCharacter)
	if validViewerCharacter(frame.actor) && validCharacterName(frame.actor.Name) {
		names[frame.actor.GUID] = frame.actor
	}
	if party.SessionID == b.session && party.Group.Known && party.Group.InGroup && len(party.Group.Members) <= 40 {
		for _, member := range party.Group.Members {
			if member.GUID == frame.actor.GUID || !validCharacterName(member.Name) {
				continue
			}
			unit, ok := frame.scene[member.GUID]
			if !ok || !unit.player || !validViewerCharacter(unit.character) {
				if _, chatMember := chatSenders[member.GUID]; chatMember {
					names[member.GUID] = ViewCharacter{GUID: member.GUID, Name: member.Name}
				}
				continue
			}
			c := unit.character
			c.Name = member.Name
			names[member.GUID] = c
		}
	}
	world.namesMu.Lock()
	world.liveNames = names
	world.namesMu.Unlock()
}

func (world *worldWire) liveNameQuery(body []byte) error {
	if len(body) != 8 {
		return nil
	}
	guid := binary.LittleEndian.Uint64(body)
	world.namesMu.RLock()
	defer world.namesMu.RUnlock()
	c, ok := world.liveNames[guid]

	if !ok {
		return nil
	}
	return world.write(opcode.SMSGNameQueryResponse, viewerNameResponse(c))
}

func viewerNameResponse(c ViewCharacter) []byte {
	packet := append(packedGUID(c.GUID), 0) // found; local realm name follows player name
	packet = append(packet, c.Name...)
	return append(packet, 0, 0, c.Race, c.Gender, c.Class, 0) // no realm suffix or declined names
}

// The selection label can be a local camera alias. Never use it as evidence.
func (f liveFrame) observedNames(self string, players []liveObservedUnit) map[uint64]ViewCharacter {
	names := make(map[uint64]ViewCharacter)
	add := func(c ViewCharacter, name string) {
		if validViewerCharacter(c) && validCharacterName(name) {
			c.Name = name
			names[c.GUID] = c
		}
	}
	add(f.actor, self)
	seen := map[uint64]bool{}
	for _, p := range players {
		if !p.visibleOn(f.pose.MapID, f.actor.GUID, true) {
			continue
		}
		if seen[p.GUID] {
			delete(names, p.GUID)
			continue
		}
		seen[p.GUID] = true
		if u := f.scene[p.GUID]; u.player {
			add(u.character, p.CharacterName)
		}
	}
	return names
}

// A viewer may already have queried a visible player before its first name
// arrived. Refresh changed answers once, serialized with ordinary queries.
func (world *worldWire) replacePublicNames(previous, current liveFrame) error {
	world.namesMu.Lock()
	defer world.namesMu.Unlock()
	world.liveNames = current.publicNames
	world.creatures = current.creatures
	for guid, c := range current.publicNames {
		old, named := previous.publicNames[guid]
		// A group member first named from afar gains a race and class in view.
		changed := old.Name != c.Name || old.Race != c.Race || old.Class != c.Class || old.Gender != c.Gender
		if changed && (named || guid == previous.actor.GUID || previous.scene[guid].player) {
			if err := world.write(opcode.SMSGNameQueryResponse, viewerNameResponse(c)); err != nil {
				return err
			}
		}
	}
	return nil
}
