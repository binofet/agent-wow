package buddyquests

import (
	"bytes"
	"context"
	"encoding/binary"
	"testing"

	questsv1 "github.com/agent-wow/agent-wow/modules/buddy-quests/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

const (
	marshalMcBride = uint64(0xF130000000C5004B) // creature entry 197
	deputyWillem   = uint64(0xF130000003690057) // creature entry 823
	wantedPoster   = uint64(0xF1100000001E1234) // quest-giver game object
)

// Mirrors Player::SendQuestGiverStatusMultiple: uint32 count, then raw uint64
// guid and uint8 status per giver.
func giverStatusFixture(entries ...giverStatusEntry) []byte {
	p := binary.LittleEndian.AppendUint32(nil, uint32(len(entries)))
	for _, e := range entries {
		p = append(binary.LittleEndian.AppendUint64(p, e.guid), byte(e.status))
	}
	return p
}

func TestDecodeGiverStatusMultipleGoldenFrame(t *testing.T) {
	golden := []byte{
		3, 0, 0, 0,
		0x4b, 0x00, 0xc5, 0x00, 0x00, 0x00, 0x30, 0xf1, 8, // McBride: available
		0x57, 0x00, 0x69, 0x03, 0x00, 0x00, 0x30, 0xf1, 10, // Willem: reward
		0x34, 0x12, 0x1e, 0x00, 0x00, 0x00, 0x10, 0xf1, 5, // poster: incomplete
	}
	if !bytes.Equal(golden, giverStatusFixture(giverStatusEntry{marshalMcBride, 8}, giverStatusEntry{deputyWillem, 10}, giverStatusEntry{wantedPoster, 5})) {
		t.Fatal("fixture does not match the golden frame")
	}
	got, err := decodeGiverStatusMultiple(golden)
	if err != nil || len(got) != 3 || got[0] != (giverStatusEntry{marshalMcBride, 8}) || got[1] != (giverStatusEntry{deputyWillem, 10}) || got[2] != (giverStatusEntry{wantedPoster, 5}) {
		t.Fatal(got, err)
	}
	if got, err := decodeGiverStatusMultiple([]byte{0, 0, 0, 0}); err != nil || len(got) != 0 {
		t.Fatal("empty list", got, err)
	}
	for name, bad := range map[string][]byte{
		"short":     {1, 0, 0},
		"truncated": golden[:len(golden)-1],
		"extra":     append(append([]byte(nil), golden...), 0),
		"zero guid": giverStatusFixture(giverStatusEntry{0, 8}),
		"repeated":  giverStatusFixture(giverStatusEntry{marshalMcBride, 8}, giverStatusEntry{marshalMcBride, 2}),
		"huge":      {0xff, 0xff, 0xff, 0xff, 1},
	} {
		if _, err := decodeGiverStatusMultiple(bad); err == nil {
			t.Fatal("accepted", name)
		}
	}
	if giverStatusName(8) != "available" || giverStatusName(10) != "reward" || giverStatusName(0) != "none" || giverStatusName(11) != "unknown_11" {
		t.Fatal("status names")
	}
	if giverObjectKind(marshalMcBride) != "creature" || giverObjectKind(wantedPoster) != "gameobject" {
		t.Fatal("object kind")
	}
}

func TestQueryGiverStatusesWritesEmptyQueryAndReportsMarks(t *testing.T) {
	f := fixture()
	s := NewService(f, "body-one", 1)
	// Gameplay state is not Go's to veto.
	f.actions.Moving, f.actions.CastPending = true, true
	s.state.ActionInFlight = true
	f.onSend = func(context.Context, *modv1.SendPacketRequest) error {
		packet(t, s, opcode.SMSGQuestgiverStatusMultiple, giverStatusFixture(giverStatusEntry{marshalMcBride, 8}, giverStatusEntry{wantedPoster, 5}))
		return nil
	}
	r := &questsv1.QueryGiverStatusesRequest{SessionId: "body-one", RequestId: "marks-1"}
	out, err := s.QueryGiverStatuses(context.Background(), r)
	if err != nil || !out.TransportWritten || !out.ServerResponseReceived {
		t.Fatal(out, err)
	}
	if len(f.packets) != 1 || f.packets[0].Opcode != 0x417 || len(f.packets[0].Payload) != 0 {
		t.Fatal("query wire", f.packets)
	}
	if f.acquired != 0 {
		t.Fatal("query acquired an interaction lease")
	}
	if rc := out.Receipt; rc.RequestId != "marks-1" || rc.Sequence != 1 || !rc.ResponseReceived || rc.Failure != "" {
		t.Fatal(rc)
	}
	m := out.GiverStatuses[marshalMcBride]
	if len(out.GiverStatuses) != 2 || m.GetStatus() != 8 || m.StatusName != "available" || m.Source != "status_multiple" || m.ObjectKind != "creature" || m.ReceivedUnixMs == 0 {
		t.Fatal(out.GiverStatuses)
	}
	st := snapshot(t, s)
	if len(st.GiverStatuses) != 2 || st.GiverStatusesSummary.MultipleResponses != 1 || st.GiverStatusesSummary.LastMultipleCount != 2 || st.GiverStatusesSummary.Known != 2 {
		t.Fatal(st.GiverStatuses, st.GiverStatusesSummary)
	}
	// A result is a copy.
	out.GiverStatuses[marshalMcBride].Status = 0
	if snapshot(t, s).GiverStatuses[marshalMcBride].Status != 8 {
		t.Fatal("result aliased the observation")
	}
	// The same request_id replays its receipt without writing.
	f.onSend = nil
	if again, err := s.QueryGiverStatuses(context.Background(), r); err != nil || again.Receipt.Sequence != 1 || len(f.packets) != 1 {
		t.Fatal("replayed request wrote again", again, err)
	}
	// Unanswered: the server sends nothing when no object is visible. The
	// press is reported factually and the next press is still written.
	quiet, err := s.QueryGiverStatuses(context.Background(), &questsv1.QueryGiverStatusesRequest{SessionId: "body-one", RequestId: "marks-2"})
	if err != nil || !quiet.TransportWritten || quiet.ServerResponseReceived || quiet.Receipt.Failure != "no_response_nothing_visible_or_lost" || len(f.packets) != 2 {
		t.Fatal(quiet, err)
	}
	// A pushed single status (quest reward choice) is kept without a query.
	packet(t, s, opcode.SMSGQuestgiverStatus, append(binary.LittleEndian.AppendUint64(nil, deputyWillem), 10))
	st = snapshot(t, s)
	if w := st.GiverStatuses[deputyWillem]; w.GetStatus() != 10 || w.Source != "status" || st.GiverStatusesSummary.SingleResponses != 1 || len(st.GiverStatuses) != 3 {
		t.Fatal(st.GiverStatuses)
	}
	// An unasked full list (level up, quest reward) replaces every earlier mark:
	// givers absent from it are out of view.
	packet(t, s, opcode.SMSGQuestgiverStatusMultiple, giverStatusFixture(giverStatusEntry{deputyWillem, 6}))
	st = snapshot(t, s)
	if len(st.GiverStatuses) != 1 || st.GiverStatuses[deputyWillem].GetStatus() != 6 || st.GiverStatuses[deputyWillem].StatusName != "reward_rep" || st.GiverStatusesSummary.MultipleResponses != 2 {
		t.Fatal(st.GiverStatuses)
	}
	// It attached to no press: marks-2 had already finished unanswered.
	if q := st.GiverStatusesSummary.LastQuery; q.RequestId != "marks-2" {
		t.Fatal(q)
	}
	// A malformed frame changes nothing.
	before := st.MalformedPackets
	packet(t, s, opcode.SMSGQuestgiverStatusMultiple, []byte{2, 0, 0, 0})
	if st = snapshot(t, s); st.MalformedPackets != before+1 || len(st.GiverStatuses) != 1 {
		t.Fatal("malformed frame applied")
	}
	// Another body session is refused.
	if _, err := s.QueryGiverStatuses(context.Background(), &questsv1.QueryGiverStatusesRequest{SessionId: "body-two", RequestId: "marks-3"}); err == nil {
		t.Fatal("stale session accepted")
	}
}

func TestGiverStatusesAreBounded(t *testing.T) {
	f := fixture()
	s := NewService(f, "body-one", 1)
	entries := make([]giverStatusEntry, maxGiverStatuses+44)
	for i := range entries {
		entries[i] = giverStatusEntry{0xF130000000000000 | uint64(i+1), 8}
	}
	packet(t, s, opcode.SMSGQuestgiverStatusMultiple, giverStatusFixture(entries...))
	st := snapshot(t, s)
	if len(st.GiverStatuses) != maxGiverStatuses || st.GiverStatusesSummary.Known != maxGiverStatuses || st.GiverStatusesSummary.Evicted != 44 || st.GiverStatusesSummary.LastMultipleCount != uint32(len(entries)) {
		t.Fatal(len(st.GiverStatuses), st.GiverStatusesSummary)
	}
}
