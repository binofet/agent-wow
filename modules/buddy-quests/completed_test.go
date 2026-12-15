package buddyquests

import (
	"context"
	"encoding/binary"
	"errors"
	"testing"

	questsv1 "github.com/agent-wow/agent-wow/modules/buddy-quests/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func completedFixture(count uint32, ids ...uint32) []byte {
	p := binary.LittleEndian.AppendUint32(nil, count)
	for _, id := range ids {
		p = binary.LittleEndian.AppendUint32(p, id)
	}
	return p
}

func completedRead(t *testing.T, s *Service, ids ...uint32) *questsv1.CompletedQuestsResponse {
	t.Helper()
	out, err := s.CompletedQuests(context.Background(), &questsv1.CompletedQuestsRequest{QuestIds: ids})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// HandleQueryQuestsCompleted writes [uint32 count][uint32 id x count].
func TestDecodeCompletedQuestsExactLayout(t *testing.T) {
	ids, truncated, err := decodeCompletedQuests(completedFixture(3, 783, 7, 33))
	if err != nil || truncated || len(ids) != 3 || ids[0] != 783 || ids[1] != 7 || ids[2] != 33 {
		t.Fatal(ids, truncated, err)
	}
	if ids, _, err := decodeCompletedQuests(completedFixture(0)); err != nil || len(ids) != 0 {
		t.Fatal("empty rewarded set", ids, err)
	}
	for name, payload := range map[string][]byte{
		"empty":      nil,
		"short":      {1, 0, 0},
		"count_high": completedFixture(3, 783, 7),
		"count_low":  completedFixture(1, 783, 7),
		"tail":       append(completedFixture(1, 783), 9),
		"zero_id":    completedFixture(2, 783, 0),
	} {
		if _, _, err := decodeCompletedQuests(payload); err == nil {
			t.Error(name, "accepted malformed frame")
		}
	}
	big := make([]uint32, maxCompletedQuests+2)
	for i := range big {
		big[i] = uint32(i + 1)
	}
	ids, truncated, err = decodeCompletedQuests(completedFixture(uint32(len(big)), big...))
	if err != nil || !truncated || len(ids) != maxCompletedQuests {
		t.Fatal("oversized list not bounded", len(ids), truncated, err)
	}
}

func TestQueryCompletedQuestsPressWritesEmptyCMSGAndRecordsServerSet(t *testing.T) {
	f := fixture()
	s := NewService(f, "body-one", 1)
	// Gameplay state is not Go's to veto.
	f.actions.Moving, f.actions.CastPending = true, true
	s.state.ActionInFlight = true
	if st := snapshot(t, s).CompletedQuests; st == nil || st.Known || st.Count != 0 {
		t.Fatal("fresh state claims a completed set", st)
	}
	f.onSend = func(context.Context, *modv1.SendPacketRequest) error {
		packet(t, s, opcode.SMSGQueryQuestsCompletedResponse, completedFixture(2, 783, 7))
		return nil
	}
	r := &questsv1.QueryCompletedQuestsRequest{SessionId: "body-one", RequestId: "completed-1"}
	out, err := s.QueryCompletedQuests(context.Background(), r)
	if err != nil || !out.TransportWritten || !out.ServerResponseReceived {
		t.Fatal(out, err)
	}
	if len(f.packets) != 1 || f.packets[0].Opcode != 0x500 || len(f.packets[0].Payload) != 0 {
		t.Fatal("query wire", f.packets)
	}
	if f.acquired != 0 {
		t.Fatal("query acquired an interaction lease")
	}
	if rc := out.Receipt; rc.RequestId != "completed-1" || rc.Sequence != 1 || !rc.TransportWritten || rc.WriteUnconfirmed || !rc.ResponseReceived {
		t.Fatal(rc)
	}
	st := snapshot(t, s).CompletedQuests
	if !st.Known || st.Count != 2 || st.Truncated || st.ReceivedUnixMs == 0 || st.Revision == 0 || st.LastQuery.GetRequestId() != "completed-1" {
		t.Fatal(st)
	}
	if got := completedRead(t, s, 7, 9, 783, 7); got.SessionId != "body-one" || len(got.QuestIds) != 2 || got.QuestIds[0] != 7 || got.QuestIds[1] != 783 || !got.Summary.Known {
		t.Fatal("filtered membership", got)
	}
	if got := completedRead(t, s); len(got.QuestIds) != 2 {
		t.Fatal("unfiltered read", got)
	}
	// The same request_id is the same press.
	f.onSend = nil
	if again, err := s.QueryCompletedQuests(context.Background(), r); err != nil || again.Receipt.Sequence != 1 || len(f.packets) != 1 {
		t.Fatal("replayed request wrote again", again, err)
	}
	// A new press is a new operation, even when the set is already known.
	if next, err := s.QueryCompletedQuests(context.Background(), &questsv1.QueryCompletedQuestsRequest{SessionId: "body-one", RequestId: "completed-2"}); err != nil || next.Receipt.Sequence != 2 || next.ServerResponseReceived || len(f.packets) != 2 {
		t.Fatal(next, err)
	}
	// A later full list replaces the set (e.g. a server-side quest removal).
	packet(t, s, opcode.SMSGQueryQuestsCompletedResponse, completedFixture(1, 7))
	if got := completedRead(t, s, 783, 7); len(got.QuestIds) != 1 || got.QuestIds[0] != 7 || !got.Summary.LastQuery.ResponseReceived {
		t.Fatal(got)
	}
	before := snapshot(t, s).CompletedQuests
	packet(t, s, opcode.SMSGQueryQuestsCompletedResponse, completedFixture(2, 7))
	if st := snapshot(t, s); st.MalformedPackets != 1 || st.CompletedQuests.Revision != before.Revision || st.CompletedQuests.Count != 1 {
		t.Fatal("malformed response changed the set", st)
	}
}

func TestOwnRewardReceiptAddsToObservedCompletedSet(t *testing.T) {
	s := NewService(fixture(), "body-one", 1)
	packet(t, s, opcode.SMSGQuestgiverQuestComplete, rewardReceiptFixture(783))
	got := completedRead(t, s, 783)
	if got.Summary.Known || got.Summary.Count != 1 || got.Summary.ObservedRewardCount != 1 || len(got.QuestIds) != 1 || got.QuestIds[0] != 783 {
		t.Fatal("own reward not observed before a full list", got)
	}
	packet(t, s, opcode.SMSGQueryQuestsCompletedResponse, completedFixture(2, 783, 7))
	packet(t, s, opcode.SMSGQuestgiverQuestComplete, rewardReceiptFixture(784))
	packet(t, s, opcode.SMSGQuestgiverQuestComplete, rewardReceiptFixture(784))
	got = completedRead(t, s, 7, 783, 784)
	if !got.Summary.Known || got.Summary.Count != 3 || got.Summary.ObservedRewardCount != 1 || len(got.QuestIds) != 3 {
		t.Fatal(got)
	}
}

func TestQueryCompletedQuestsRefusesOnlyIdentityAndBounds(t *testing.T) {
	f := fixture()
	s := NewService(f, "body-one", 1)
	for _, r := range []*questsv1.QueryCompletedQuestsRequest{nil, {SessionId: "body-one"}, {SessionId: "body-one", RequestId: "bad id"}} {
		if _, err := s.QueryCompletedQuests(context.Background(), r); status.Code(err) != codes.InvalidArgument {
			t.Fatal(r, err)
		}
	}
	if _, err := s.QueryCompletedQuests(context.Background(), &questsv1.QueryCompletedQuestsRequest{SessionId: "replaced", RequestId: "q"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatal(err)
	}
	if len(f.packets) != 0 {
		t.Fatal("refused press wrote", f.packets)
	}
	many := make([]uint32, maxCompletedQuestFilter+1)
	for i := range many {
		many[i] = uint32(i + 1)
	}
	if _, err := s.CompletedQuests(context.Background(), &questsv1.CompletedQuestsRequest{QuestIds: many}); status.Code(err) != codes.InvalidArgument {
		t.Fatal(err)
	}
	if _, err := s.CompletedQuests(context.Background(), &questsv1.CompletedQuestsRequest{QuestIds: []uint32{0}}); status.Code(err) != codes.InvalidArgument {
		t.Fatal(err)
	}
	f.onSend = func(context.Context, *modv1.SendPacketRequest) error { return errors.New("socket gone") }
	if _, err := s.QueryCompletedQuests(context.Background(), &questsv1.QueryCompletedQuestsRequest{SessionId: "body-one", RequestId: "q-1"}); err == nil {
		t.Fatal("write error hidden")
	}
	if q := snapshot(t, s).CompletedQuests.LastQuery; q.TransportWritten || !q.WriteUnconfirmed || q.Failure != "query_write_outcome_unconfirmed" {
		t.Fatal(q)
	}
}
