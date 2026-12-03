package world

import (
	"bytes"
	"maps"
	"time"

	buddychat "github.com/agent-wow/agent-wow/modules/buddy-chat"
	chatv1 "github.com/agent-wow/agent-wow/modules/buddy-chat/api"
	buddyparty "github.com/agent-wow/agent-wow/modules/buddy-party"
	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// The viewer polls every 250 ms. The lease also covers its retry window when
// pose reads fail, and expires if viewers disconnect without a final request.
const visualPartyPollLifetime = 8 * time.Second

const battlegroundGroupFlag = 0x01

type visualParty struct {
	GroupGUID     uint64 `json:"groupGuid,string"`
	Epoch         uint64 `json:"epoch"`
	ServerCounter uint32 `json:"serverCounter"`
	Subgroup      uint32 `json:"subgroup"`
}

// Owned by this physical Session under Session.mu. Group packets and chat
// arrive on the same reader and are applied by the owner loop in wire order.
type visualPartyEvents struct {
	scope      visualParty
	leader     uint64
	flags      uint32
	members    map[uint64]uint32
	events     *visualEventRing
	deadline   time.Time
	expiration *time.Timer
}

func (s *Session) observeVisualPartyRoster(op uint16, body []byte) {
	switch op {
	case opcode.SMSGGroupList, opcode.SMSGGroupDestroyed, opcode.SMSGGroupUninvite, opcode.SMSGGroupSetLeader:
	default:
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	self := s.state.Character
	var group *partyv1.Group
	if op == opcode.SMSGGroupList {
		group, _ = buddyparty.DecodeGroupList(body, self.GUID, self.Name)
	}
	// The leader-change packet contains only a name. Require the next full
	// roster before attributing any lines to that group again.
	s.visualParty.observeGroup(group, self.GUID)
}

func (p *visualPartyEvents) observeGroup(group *partyv1.Group, self uint64) {
	// A battleground roster does not describe the original party used by /p.
	if !group.GetInGroup() || group.GetTypeFlags()&battlegroundGroupFlag != 0 || self == 0 {
		p.invalidateGroup()
		return
	}
	members := make(map[uint64]uint32, len(group.Members))
	for _, member := range group.Members {
		members[member.Guid] = member.Subgroup
	}
	subgroup := members[self]
	if p.scope.GroupGUID != group.GroupGuid || p.scope.Subgroup != subgroup || p.flags != group.TypeFlags || p.leader != group.LeaderGuid || !maps.Equal(p.members, members) {
		p.scope.Epoch++
		p.clearChat()
	}
	p.members, p.leader, p.flags = members, group.LeaderGuid, group.TypeFlags
	p.scope.GroupGUID, p.scope.ServerCounter, p.scope.Subgroup = group.GroupGuid, group.ServerCounter, subgroup
}

func (p *visualPartyEvents) invalidateGroup() {
	p.scope = visualParty{Epoch: p.scope.Epoch}
	p.members, p.leader, p.flags = nil, 0, 0
	p.clearChat()
}

func (s *Session) observeVisualPartyChat(op uint16, body []byte) {
	if len(body) > maxVisualEventSize {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p := &s.visualParty
	if !time.Now().Before(p.deadline) || p.scope.GroupGUID == 0 {
		return
	}
	message, normalized := buddychat.DecodePartyChat(op, body)
	if message == nil {
		return
	}
	subgroup, member := p.members[message.SenderGuid]
	if !member || subgroup != p.scope.Subgroup || (message.Channel == chatv1.Channel_PARTY_LEADER && p.leader != message.SenderGuid) {
		return
	}
	p.events.append(opcode.SMSGMessagechat, bytes.Clone(normalized))
}

// Called by visualEventSnapshot under Session.mu. The active reader gets its
// own cursor domain so chat cannot consume slots or sequences in legacy reads.
func (s *Session) renewVisualPartyChat(now time.Time) {
	p := &s.visualParty
	if p.events == nil {
		events := s.visualEvents
		p.events = &events
	}
	if !now.Before(p.deadline) {
		p.stopCapture()
	}
	p.deadline = now.Add(visualPartyPollLifetime)
	if p.expiration == nil {
		var timer *time.Timer
		timer = time.AfterFunc(visualPartyPollLifetime, func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.visualParty.expireCapture(timer)
		})
		p.expiration = timer
	}
}

func (p *visualPartyEvents) expireCapture(timer *time.Timer) {
	if p.expiration != timer {
		return
	}
	if remaining := time.Until(p.deadline); remaining > 0 {
		timer.Reset(remaining)
		return
	}
	p.stopCapture()
}

func (p *visualPartyEvents) stopCapture() {
	if p.expiration != nil {
		p.expiration.Stop()
		p.expiration = nil
	}
	p.deadline = time.Time{}
	p.clearChat()
}

func (p *visualPartyEvents) clearChat() {
	if p.events == nil {
		return
	}
	for i, event := range p.events.events {
		if event.Opcode == opcode.SMSGMessagechat {
			p.events.events[i] = visualEvent{}
		}
	}
}

func (p *visualPartyEvents) reset() {
	p.stopCapture()
	*p = visualPartyEvents{}
}
