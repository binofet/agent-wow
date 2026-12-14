package buddyquests

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"testing"
	"time"

	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
	questsv1 "github.com/agent-wow/agent-wow/modules/buddy-quests/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func pushResult(member uint64, code byte) []byte {
	return append(binary.LittleEndian.AppendUint64(nil, member), code)
}

func partyOf(members ...*partyv1.Member) *partyv1.StateResponse {
	return &partyv1.StateResponse{SessionId: "body-one", Group: &partyv1.Group{Known: true, InGroup: true, Members: members}}
}

// shareRig is a body (guid1) holding quest7 in its own log at revision2.
func shareRig(t *testing.T) (*Service, *sharedSession) {
	t.Helper()
	f := &sharedSession{fakeSession: fixture(), party: partyOf(&partyv1.Member{Guid: 1, Self: true, Online: true}, &partyv1.Member{Guid: 5, Online: true}, &partyv1.Member{Guid: 6, Online: true})}
	f.confirm(7)
	s := NewIndependentService(f, "body-one", 1) // An AI party leader may run independently.
	return s, f
}

func TestShareQuestWritesOnePushToPartyAndRecordsMemberResults(t *testing.T) {
	s, f := shareRig(t)
	// Gameplay state is not Go's to veto: moving, casting, another quest
	// operation and an undecided incoming share all leave the press intact.
	f.actions.Moving, f.actions.CastPending = true, true
	s.state.ActionInFlight = true
	f.onSend = func(_ context.Context, p *modv1.SendPacketRequest) error {
		packet(t, s, opcode.MSGQuestPushResult, pushResult(5, 0))
		packet(t, s, opcode.MSGQuestPushResult, pushResult(6, 6))
		return nil
	}
	r := &questsv1.ShareQuestRequest{SessionId: "body-one", RequestId: "share-1", QuestId: 7, QuestLogRevision: 2}
	start := time.Now()
	out, err := s.ShareQuest(context.Background(), r)
	if err != nil || !out.TransportWritten || !out.ServerResponseReceived {
		t.Fatal(out, err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("waited past the expected per-member answers")
	}
	if len(f.packets) != 1 || f.packets[0].Opcode != 0x19d || hex.EncodeToString(f.packets[0].Payload) != "07000000" {
		t.Fatal("share wire", f.packets)
	}
	if f.acquired != 0 || !f.actions.Moving || !f.actions.CastPending {
		t.Fatal("share acquired an interaction lease or interrupted the actor")
	}
	rc := out.Receipt
	if rc.RequestId != "share-1" || rc.QuestId != 7 || rc.QuestLogRevision != 2 || rc.ShareSequence != 1 || !rc.TransportWritten || rc.WriteUnconfirmed || rc.Superseded || len(rc.Results) != 2 ||
		rc.Results[0].MemberGuid != 5 || rc.Results[0].ResultCode != 0 || rc.Results[0].ResultName != "QUEST_PARTY_MSG_SHARING_QUEST" ||
		rc.Results[1].MemberGuid != 6 || rc.Results[1].ResultCode != 6 || rc.Results[1].ResultName != "QUEST_PARTY_MSG_HAVE_QUEST" {
		t.Fatal(rc)
	}
	// A member's later answer lands on the latest receipt, readable from State.
	packet(t, s, opcode.MSGQuestPushResult, pushResult(5, 2))
	packet(t, s, opcode.MSGQuestPushResult, pushResult(5, 42))
	got := snapshot(t, s).QuestShares
	if len(got) != 1 || len(got[0].Results) != 4 || got[0].Results[2].ResultName != "QUEST_PARTY_MSG_ACCEPT_QUEST" || got[0].Results[3].ResultName != "QUEST_PARTY_MSG_UNKNOWN_42" {
		t.Fatal(got)
	}
	// The same request_id is the same press: no second write.
	f.onSend = nil
	if again, err := s.ShareQuest(context.Background(), r); err != nil || !again.TransportWritten || again.Receipt.ShareSequence != 1 || len(f.packets) != 1 {
		t.Fatal("replayed request wrote again", again, err)
	}
	other := &questsv1.ShareQuestRequest{SessionId: "body-one", RequestId: "share-1", QuestId: 8, QuestLogRevision: 2}
	if _, err := s.ShareQuest(context.Background(), other); status.Code(err) != codes.AlreadyExists || len(f.packets) != 1 {
		t.Fatal("reused request_id for a different press", err)
	}
}

func TestShareQuestRepeatedPressesKeepSeparateReceipts(t *testing.T) {
	s, f := shareRig(t)
	f.party = partyOf(&partyv1.Member{Guid: 1, Self: true, Online: true}, &partyv1.Member{Guid: 5, Online: true})
	f.onSend = func(context.Context, *modv1.SendPacketRequest) error {
		packet(t, s, opcode.MSGQuestPushResult, pushResult(5, 4))
		return nil
	}
	for _, id := range []string{"mash-1", "mash-2"} {
		if _, err := s.ShareQuest(context.Background(), &questsv1.ShareQuestRequest{SessionId: "body-one", RequestId: id, QuestId: 7, QuestLogRevision: 2}); err != nil {
			t.Fatal(id, err)
		}
	}
	got := snapshot(t, s).QuestShares
	if len(f.packets) != 2 || len(got) != 2 || !got[0].Superseded || got[1].Superseded || got[0].ShareSequence != 1 || got[1].ShareSequence != 2 || len(got[0].Results) != 1 || len(got[1].Results) != 1 || got[1].Results[0].ResultName != "QUEST_PARTY_MSG_BUSY" {
		t.Fatal(got, f.packets)
	}
	for i := 3; i <= 12; i++ {
		s.ShareQuest(context.Background(), &questsv1.ShareQuestRequest{SessionId: "body-one", RequestId: "mash-" + string(rune('a'+i)), QuestId: 7, QuestLogRevision: 2})
	}
	if got := snapshot(t, s).QuestShares; len(got) != maxQuestShareReceipts || got[len(got)-1].ShareSequence != 12 {
		t.Fatal("receipts not bounded newest-last", len(got))
	}
}

func TestShareQuestRefusesOnlyIdentityAndOwnLogMismatches(t *testing.T) {
	for _, mode := range []string{"not_in_log", "session", "stale_revision", "unknown_log", "request_id", "zero_quest"} {
		t.Run(mode, func(t *testing.T) {
			s, f := shareRig(t)
			r := &questsv1.ShareQuestRequest{SessionId: "body-one", RequestId: "share-1", QuestId: 7, QuestLogRevision: 2}
			want := codes.FailedPrecondition
			switch mode {
			case "not_in_log":
				r.QuestId = 8
			case "session":
				r.SessionId = "replaced-body"
			case "stale_revision":
				r.QuestLogRevision = 1
			case "unknown_log":
				f.world.SelfQuestLogKnown = false
			case "request_id":
				r.RequestId, want = "", codes.InvalidArgument
			case "zero_quest":
				r.QuestId, want = 0, codes.InvalidArgument
			}
			out, err := s.ShareQuest(context.Background(), r)
			if status.Code(err) != want || out != nil || len(f.packets) != 0 || len(s.state.QuestShares) != 0 {
				t.Fatal(mode, out, err, f.packets)
			}
		})
	}
}

func TestShareQuestWriteErrorKeepsUnconfirmedReceipt(t *testing.T) {
	s, f := shareRig(t)
	f.onSend = func(context.Context, *modv1.SendPacketRequest) error {
		return status.Error(codes.Unavailable, "ambiguous")
	}
	r := &questsv1.ShareQuestRequest{SessionId: "body-one", RequestId: "share-1", QuestId: 7, QuestLogRevision: 2}
	if _, err := s.ShareQuest(context.Background(), r); status.Code(err) != codes.Unavailable {
		t.Fatal(err)
	}
	got := snapshot(t, s).QuestShares
	if len(got) != 1 || got[0].TransportWritten || !got[0].WriteUnconfirmed || got[0].Failure == "" {
		t.Fatal(got)
	}
	f.onSend = nil
	if out, err := s.ShareQuest(context.Background(), r); err != nil || out.TransportWritten || len(f.packets) != 1 {
		t.Fatal("uncertain write replayed automatically", out, err)
	}
}

func TestQuestPushResultFramesAreStrict(t *testing.T) {
	s, _ := shareRig(t)
	packet(t, s, opcode.MSGQuestPushResult, pushResult(5, 0))
	if st := snapshot(t, s); st.UnattributedPushResults != 1 || st.MalformedPackets != 0 {
		t.Fatal("result before any press", st)
	}
	for _, p := range [][]byte{pushResult(5, 0)[:8], append(pushResult(5, 0), 0), pushResult(0, 0), pushResult(npcGUID, 0)} {
		packet(t, s, opcode.MSGQuestPushResult, p)
	}
	if st := snapshot(t, s); st.MalformedPackets != 4 || st.UnattributedPushResults != 1 {
		t.Fatal(st)
	}
}

func TestShareQuestRoutedByGeneratedGRPC(t *testing.T) {
	s, f := shareRig(t)
	connection := connect(t, func(server *grpc.Server) { questsv1.RegisterBuddyQuestsServer(server, s) })
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := questsv1.NewBuddyQuestsClient(connection).ShareQuest(ctx, &questsv1.ShareQuestRequest{SessionId: "body-one", RequestId: "grpc-1", QuestId: 7, QuestLogRevision: 2})
	if err != nil || !out.TransportWritten || len(f.packets) != 1 {
		t.Fatal(out, err)
	}
}

// --- Receiving shares from any current party member or the configured owner.

func sharedDetailsFrom(t *testing.T, sharer uint64) []byte {
	p := sharedDetails(t)
	binary.LittleEndian.PutUint64(p[8:], sharer)
	return p
}

func receiveRig(t *testing.T, owner uint64, kind string, sharer uint64) (*Service, *sharedSession, *questsv1.SharedQuestRequest) {
	t.Helper()
	f := &sharedSession{fakeSession: fixture(), party: partyOf(&partyv1.Member{Guid: 1, Name: "Arlen", Self: true, Online: true}, &partyv1.Member{Guid: 5, Name: "Leader", Online: true}, &partyv1.Member{Guid: 91, Name: "Owner", Online: true})}
	f.world.QuestGivers = nil
	s, err := NewServiceWithOwner(f, "body-one", 1, owner)
	if err != nil {
		t.Fatal(err)
	}
	switch kind {
	case "details":
		packet(t, s, opcode.SMSGQuestgiverQuestDetails, sharedDetailsFrom(t, sharer))
	case "confirm":
		packet(t, s, opcode.SMSGQuestConfirmAccept, sharedConfirm(7, sharer))
	case "autocomplete":
		p, op, _, _ := sharedAlternate(false, 8)
		binary.LittleEndian.PutUint64(p, sharer)
		packet(t, s, op, p)
	}
	p := snapshot(t, s).PendingShare
	if p == nil || p.SharerGuid != sharer {
		t.Fatal("share was not observed", p)
	}
	return s, f, &questsv1.SharedQuestRequest{SessionId: "body-one", ShareSequence: p.Sequence, SharerGuid: sharer, QuestId: 7}
}

func TestSharedQuestFromNonOwnerPartyMemberIsAccepted(t *testing.T) {
	for _, kind := range []string{"details", "confirm", "autocomplete"} {
		t.Run(kind, func(t *testing.T) {
			s, f, r := receiveRig(t, 91, kind, 5)
			f.onSend = func(context.Context, *modv1.SendPacketRequest) error { f.confirm(7); return nil }
			out, err := s.AcceptShared(context.Background(), r)
			a := out.GetState().GetLastSharedAcceptance()
			if err != nil || a.Status != questsv1.AcceptanceStatus_CONFIRMED_IN_LOG || a.SharerGuid != 5 || a.SharerIsOwner || !a.SharerPartyMember {
				t.Fatal(out, err)
			}
			// The accept names the sharing player, as AzerothCore resolves it.
			want, op := "05000000000000000700000000000000", uint32(opcode.CMSGQuestgiverAcceptQuest)
			if kind == "confirm" {
				want, op = "07000000", opcode.CMSGQuestConfirmAccept
			}
			if len(f.packets) != 1 || f.packets[0].Opcode != op || hex.EncodeToString(f.packets[0].Payload) != want {
				t.Fatal(f.packets)
			}
		})
	}
}

func TestSharedQuestCleanupAnswersTheActualSharer(t *testing.T) {
	s, f, r := receiveRig(t, 91, "details", 5)
	f.confirm(7)
	out, err := s.AcceptShared(context.Background(), r)
	if err != nil || out.State.LastSharedAcceptance.Status != questsv1.AcceptanceStatus_ALREADY_IN_LOG {
		t.Fatal(out, err)
	}
	if len(f.packets) != 1 || f.packets[0].Opcode != opcode.MSGQuestPushResult || hex.EncodeToString(f.packets[0].Payload) != "05000000000000000700000006" {
		t.Fatal(f.packets)
	}
}

func TestSharedQuestFromConfiguredOwnerIsAccepted(t *testing.T) {
	for _, mode := range []string{"in_party", "offline", "default_owner"} {
		t.Run(mode, func(t *testing.T) {
			owner := uint64(91)
			if mode == "default_owner" {
				owner = 3
			}
			s, f, r := receiveRig(t, owner, "details", owner)
			if mode == "offline" {
				f.party.Group.Members[2].Online = false
			}
			f.onSend = func(context.Context, *modv1.SendPacketRequest) error { f.confirm(7); return nil }
			out, err := s.AcceptShared(context.Background(), r)
			a := out.GetState().GetLastSharedAcceptance()
			if err != nil || a.Status != questsv1.AcceptanceStatus_CONFIRMED_IN_LOG || a.SharerGuid != owner || !a.SharerIsOwner || a.SharerPartyMember != (mode == "in_party") {
				t.Fatal(out, err)
			}
		})
	}
}

func TestSharedQuestFromUnknownPlayerIsObservedButRefused(t *testing.T) {
	for _, mode := range []string{"stranger", "offline_member", "member_left"} {
		t.Run(mode, func(t *testing.T) {
			sharer := uint64(9)
			if mode != "stranger" {
				sharer = 5
			}
			s, f, r := receiveRig(t, 91, "details", sharer)
			switch mode {
			case "offline_member":
				f.party.Group.Members[1].Online = false
			case "member_left":
				f.onParty = func(n int) {
					if n == 2 {
						f.party.Group.Members = f.party.Group.Members[:1:1]
						f.party.Group.Members = append(f.party.Group.Members, &partyv1.Member{Guid: 91, Online: true})
					}
				}
			}
			_, err := s.AcceptShared(context.Background(), r)
			if status.Code(err) != codes.FailedPrecondition || len(f.packets) != 0 || snapshot(t, s).LastSharedAcceptance != nil {
				t.Fatal("unknown sharer accepted", err, f.packets)
			}
		})
	}
	if _, err := NewServiceWithOwner(nil, "body-one", 1, 1); err == nil {
		t.Fatal("owner equal to self accepted")
	}
}
