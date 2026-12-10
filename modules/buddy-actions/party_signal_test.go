package buddyactions

import (
	"bytes"
	"context"
	"encoding/binary"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// serverPartyAddon builds the realm's SMSG_MESSAGECHAT PARTY/ADDON frame.
func serverPartyAddon(sender uint64, text string) []byte {
	p := []byte{chatMsgParty}
	p = binary.LittleEndian.AppendUint32(p, langAddon)
	p = binary.LittleEndian.AppendUint64(p, sender)
	p = binary.LittleEndian.AppendUint32(p, 0)
	p = binary.LittleEndian.AppendUint64(p, 0)
	p = binary.LittleEndian.AppendUint32(p, uint32(len(text)+1))
	p = append(p, text...)
	return append(p, 0, 0)
}

func TestPartySignalsWriteExactPacketsInTheCurrentVisitAndGroup(t *testing.T) {
	s, f, _ := summoningFixture(t)
	creature := &worldv1.CreatureState{Guid: 0xf130002c37000001, Present: true, MapKnown: true, PositionKnown: true}
	f.world.NearbyCreatures = []*worldv1.CreatureState{creature}

	mark, err := s.SetRaidMark(context.Background(), &actionsv1.SetRaidMarkRequest{SessionId: s.sessionID, SelfGuid: 1, VisitId: 1, ExpectedGroupGuid: 77, Icon: 8, TargetGuid: creature.Guid})
	if err != nil || !mark.TransportWritten || len(f.packets) != 1 {
		t.Fatal("mark", mark, err)
	}
	want := binary.LittleEndian.AppendUint64([]byte{7}, creature.Guid)
	if got := f.packets[0]; got.Opcode != opcode.MSGRaidTargetUpdate || !bytes.Equal(got.Payload, want) || got.TransportScope.GetVisitRevision() != 9 {
		t.Fatalf("raid mark packet %+v", got)
	}

	say, err := s.SendPartyMessage(context.Background(), &actionsv1.SendPartyMessageRequest{SessionId: s.sessionID, SelfGuid: 1, VisitId: 1, ExpectedGroupGuid: 77, Body: "pull|p1|hold"})
	if err != nil || !say.TransportWritten || len(f.packets) != 2 {
		t.Fatal("message", say, err)
	}
	got := f.packets[1].Payload
	if f.packets[1].Opcode != opcode.CMSGMessagechat || binary.LittleEndian.Uint32(got) != chatMsgParty ||
		binary.LittleEndian.Uint32(got[4:]) != langAddon || string(got[8:]) != "WBPARTY1\tpull|p1|hold\x00" {
		t.Fatalf("addon packet %q", got)
	}

	for name, r := range map[string]*actionsv1.SetRaidMarkRequest{
		"icon_zero":     {SessionId: s.sessionID, SelfGuid: 1, VisitId: 1, ExpectedGroupGuid: 77, Icon: 0, TargetGuid: creature.Guid},
		"icon_nine":     {SessionId: s.sessionID, SelfGuid: 1, VisitId: 1, ExpectedGroupGuid: 77, Icon: 9, TargetGuid: creature.Guid},
		"unseen_target": {SessionId: s.sessionID, SelfGuid: 1, VisitId: 1, ExpectedGroupGuid: 77, Icon: 8, TargetGuid: creature.Guid + 1},
		"wrong_group":   {SessionId: s.sessionID, SelfGuid: 1, VisitId: 1, ExpectedGroupGuid: 78, Icon: 8, TargetGuid: creature.Guid},
		"old_visit":     {SessionId: s.sessionID, SelfGuid: 1, VisitId: 2, ExpectedGroupGuid: 77, Icon: 8, TargetGuid: creature.Guid},
		"other_body":    {SessionId: s.sessionID, SelfGuid: 2, VisitId: 1, ExpectedGroupGuid: 77, Icon: 8, TargetGuid: creature.Guid},
	} {
		if _, err := s.SetRaidMark(context.Background(), r); err == nil {
			t.Fatal("accepted", name)
		}
	}
	for _, body := range []string{"", "tab\there", string(make([]byte, 201))} {
		if _, err := s.SendPartyMessage(context.Background(), &actionsv1.SendPartyMessageRequest{SessionId: s.sessionID, SelfGuid: 1, VisitId: 1, ExpectedGroupGuid: 77, Body: body}); err == nil {
			t.Fatalf("accepted body %q", body)
		}
	}
	if len(f.packets) != 2 {
		t.Fatal("refused signal still wrote", len(f.packets))
	}
	// A clear writes the slot with a zero GUID.
	if _, err := s.SetRaidMark(context.Background(), &actionsv1.SetRaidMarkRequest{SessionId: s.sessionID, SelfGuid: 1, VisitId: 1, ExpectedGroupGuid: 77, Icon: 1}); err != nil ||
		!bytes.Equal(f.packets[2].Payload, make([]byte, 9)) {
		t.Fatal("clear", err)
	}
}

func TestPartyMessagesReachObservationOnlyFromCurrentMembersAndExpire(t *testing.T) {
	s, f, advance := summoningFixture(t)
	f.party.Group.Members = append(f.party.Group.Members, &partyv1.Member{Guid: 4, Online: true})
	for _, p := range [][]byte{
		serverPartyAddon(3, "WBPARTY1\tpull|p1|hold"),
		serverPartyAddon(99, "WBPARTY1\tfrom a stranger"),
		serverPartyAddon(4, "WBTEAM1\tnot ours"),
		serverPartyAddon(4, "WBPARTY1\tbad\x01byte"),
	} {
		if _, err := s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGMessagechat, Payload: p}); err != nil {
			t.Fatal(err)
		}
	}
	if s.state.MalformedPackets == 0 {
		t.Fatal("malformed WBPARTY1 body was not counted")
	}
	s.mu.Lock()
	members := s.onlineHealingGroup(f.party.Group)
	got := s.partyMessagesLocked(members, s.now())
	s.mu.Unlock()
	if len(got) != 1 || got[0].SenderGuid != 3 || got[0].Body != "pull|p1|hold" || got[0].Sequence != 1 || len(got[0].Fields) != 3 || got[0].Fields[2] != "hold" {
		t.Fatalf("observed messages %+v", got)
	}
	advance(partyMessageMaxAge + time.Second)
	s.mu.Lock()
	got = s.partyMessagesLocked(members, s.now())
	s.mu.Unlock()
	if len(got) != 0 {
		t.Fatal("expired message still observed", got)
	}
	for i := 0; i < partyMessageKeep+5; i++ {
		s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGMessagechat, Payload: serverPartyAddon(3, "WBPARTY1\tx")})
	}
	if n := len(s.partySignals.messages); n != partyMessageKeep {
		t.Fatal("ring not bounded", n)
	}
}
